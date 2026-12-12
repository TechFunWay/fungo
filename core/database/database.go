package database

import (
	"sync"

	"github.com/TechFunWay/appforge/core/dbdriver"
	// 默认驱动必须常驻：core/database 空白导入它，用 InitDB 与测试的既有代码一行都不用改。
	// MySQL / PostgreSQL 反过来——不导入就不链接（见 core/dbdriver 包注释）。
	_ "github.com/TechFunWay/appforge/core/dbdriver/drvsqlite"

	"gorm.io/gorm"
)

// coreModels are the framework's own tables, always migrated on startup.
var coreModels = []interface{}{
	&User{},
	&SystemConfig{},
	&UpgradeRecord{},
	&SecurityQuestion{},
	&AuditLog{},
}

// appModels holds models contributed by registered apps via RegisterModels.
// Apps add to this slice from init(); AutoMigrate iterates both coreModels
// and appModels together so an app's schema lands on the same startup pass
// as the framework's own tables.
var appModels []interface{}

// RegisterModels adds GORM-managed models to the migration roster. Call
// from an app's init(); it is safe to call multiple times across packages.
//
//	func init() {
//	    database.RegisterModels(&Note{}, &Tag{})
//	}
func RegisterModels(models ...interface{}) {
	appModels = append(appModels, models...)
}

// AllModels 返回框架自带 + 各件/应用注册的全部模型（迁移工具据此在目标库 AutoMigrate 建表）。
//
// 返回副本：调用方不能改动注册表本体。
func AllModels() []interface{} {
	// 无锁：注册全部发生在包 init 阶段（先于 main），运行期只读。
	return append(append([]interface{}(nil), coreModels...), appModels...)
}

// UserDeleteGuard lets an app keep the framework from deleting users that its
// own records still reference (referential integrity the schema cannot
// express, e.g. business data keyed by username). Guards run inside the user
// deletion transaction; a guard returns true when the user must be retained.
type UserDeleteGuard func(db *gorm.DB, userID uint) (bool, error)

// UserDeleteCleanup lets an app remove automatically-created per-user metadata
// (settings rows, bindings) after every guard has confirmed that deleting the
// user is safe. Cleanups run inside the same transaction as the user deletion.
type UserDeleteCleanup func(db *gorm.DB, userID uint) error

var (
	userDeleteGuardsMu sync.RWMutex
	userDeleteGuards   []UserDeleteGuard
	userDeleteCleanups []UserDeleteCleanup
)

// RegisterUserDeleteGuard registers an app-level user deletion guard. Call
// from an app's init().
func RegisterUserDeleteGuard(guard UserDeleteGuard) {
	if guard == nil {
		return
	}
	userDeleteGuardsMu.Lock()
	defer userDeleteGuardsMu.Unlock()
	userDeleteGuards = append(userDeleteGuards, guard)
}

// RegisterUserDeleteCleanup registers an app-level per-user cleanup hook. Call
// from an app's init().
func RegisterUserDeleteCleanup(cleanup UserDeleteCleanup) {
	if cleanup == nil {
		return
	}
	userDeleteGuardsMu.Lock()
	defer userDeleteGuardsMu.Unlock()
	userDeleteCleanups = append(userDeleteCleanups, cleanup)
}

// UserDeletionBlocked reports whether any registered app guard wants to keep
// the user. Framework user management calls it before deleting.
func UserDeletionBlocked(db *gorm.DB, userID uint) (bool, error) {
	userDeleteGuardsMu.RLock()
	guards := append([]UserDeleteGuard(nil), userDeleteGuards...)
	userDeleteGuardsMu.RUnlock()

	for _, guard := range guards {
		blocked, err := guard(db, userID)
		if err != nil {
			return false, err
		}
		if blocked {
			return true, nil
		}
	}
	return false, nil
}

// CleanupUserAppData runs every registered app cleanup for the user. Call
// inside the same transaction that deletes the user row.
func CleanupUserAppData(db *gorm.DB, userID uint) error {
	userDeleteGuardsMu.RLock()
	cleanups := append([]UserDeleteCleanup(nil), userDeleteCleanups...)
	userDeleteGuardsMu.RUnlock()
	for _, cleanup := range cleanups {
		if err := cleanup(db, userID); err != nil {
			return err
		}
	}
	return nil
}

// InitDB 打开（或创建）默认驱动（SQLite）的文件库。
//
// 保留这个签名是为了既有调用（各应用 main、测试）一行不改；
// 真正的连接细节、PRAGMA 与连接池策略都在 core/dbdriver 的驱动实现里。
func InitDB(dbPath string) (*gorm.DB, error) {
	return Open(dbdriver.DefaultName, dbdriver.Options{Path: dbPath})
}

// Open 按驱动名连接数据库。服务型库（MySQL / PostgreSQL）由 -db-dsn 给整串连接参数。
//
// 调用时机：core/server 启动早期，以及任何需要自己开库的工具命令。
//
// 失败语义：驱动没被空白导入时返回 dbdriver.ErrNotRegistered，
// **绝不退回默认驱动**——配置写错时静默退回 SQLite 会把数据写到另一个库里去，
// 那是最难查的一种事故。
func Open(driverName string, o dbdriver.Options) (*gorm.DB, error) {
	return dbdriver.Open(driverName, o)
}

// OpenWith 给装配件用的便捷入口：驱动名 + 文件路径 + 可选 DSN。
//
// 为什么要这层薄封装：core/server 只 import 本包，不直接碰 core/dbdriver，
// 这样"用哪个驱动"这件事始终只在一个地方决定。
func OpenWith(driverName, path, dsn string) (*gorm.DB, error) {
	return Open(driverName, dbdriver.Options{Path: path, DSN: dsn})
}

// Dialect 返回当前连接的能力表，供件按能力降级（见 core/dbdriver.Caps）。
func Dialect(db *gorm.DB) (dbdriver.Caps, error) {
	return dbdriver.Capabilities(db)
}

// Capable 报告当前连接是否具备某项能力；取不到驱动时返回 false（失败关闭）。
func Capable(db *gorm.DB, pick func(dbdriver.Caps) bool) bool {
	return dbdriver.Cap(db, pick)
}

// AutoMigrate runs GORM's AutoMigrate across all framework models and any
// additional models contributed by apps via RegisterModels.
func AutoMigrate(db *gorm.DB) error {
	models := make([]interface{}, 0, len(coreModels)+len(appModels))
	models = append(models, coreModels...)
	models = append(models, appModels...)
	return db.AutoMigrate(models...)
}

func CloseDB(db *gorm.DB) error {
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}
