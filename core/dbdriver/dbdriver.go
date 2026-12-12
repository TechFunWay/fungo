// Package dbdriver 是数据库驱动能力层：底座里所有「只有某个库才做得到」的事都收到这里。
//
// 为什么要单独一层：底座原先把 SQLite 当唯一事实——连接串里塞 PRAGMA、备份用 VACUUM INTO、
// 换库前做 wal_checkpoint、结构指纹读 sqlite_master、搜索用 FTS5。这些散在 core/database、
// core/backup、core/search 三个件里，换库时只能整体重写。现在件只问能力，实现由被导入的驱动提供。
//
// 与按需装配同一口径：默认只带 SQLite。要连 MySQL / PostgreSQL，应用加一行空白导入：
//
//	_ "github.com/TechFunWay/appforge/core/dbdriver/drvmysql"
//	_ "github.com/TechFunWay/appforge/core/dbdriver/drvpostgres"
//
// 再用启动参数 -db-driver 与 -db-dsn 指定。没导入的驱动启动时明确报「未登记」，绝不悄悄
// 退回 SQLite——那会把数据写到别的地方，是最坏的一种「容错」。
package dbdriver

import (
	"database/sql"
	"errors"
	"fmt"
	stdlog "log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/TechFunWay/appforge/core/logger"

	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// DefaultName 是没有任何配置时使用的驱动。
const DefaultName = "sqlite"

var (
	// ErrUnsupported 表示该驱动没有这项能力。调用方必须明确降级或拒绝，不许忽略
	// ——忽略的后果是「以为已经备过了」。
	ErrUnsupported = errors.New("该数据库不支持此能力")
	// ErrNotRegistered 表示 -db-driver 指向的驱动没有被空白导入。
	ErrNotRegistered = errors.New("驱动未登记")
)

// Caps 是能力位。件里只许问这些，不许写 if driver == "mysql" 这种分支
// （分支会随驱动数量增长，而且没人记得改全）。
type Caps struct {
	// PhysicalSnapshot：能否用一条库内语句拍出一致性快照（SQLite 的 VACUUM INTO）。
	// 没有它就得走逻辑导出，备份语义完全不同。
	PhysicalSnapshot bool
	// DatabaseFile：库本体是否就是一个可整体替换的文件（SQLite 是，服务型库不是）。
	// 整目录数据包的「换库」步骤依赖它。
	DatabaseFile bool
	// CheckpointBeforeSwap：替换库文件之前是否需要且能够做 WAL 检查点。
	CheckpointBeforeSwap bool
	// SchemaFingerprint：能否算出库结构指纹（迁移前快照的判断依据之一）。
	SchemaFingerprint bool
	// CountTables：能否数用户表（区分首次安装与升级）。
	CountTables bool
	// FulltextCJK：中文全文检索是否可用（SQLite 要 FTS5 构建标签，MySQL 要 ngram parser，
	// PostgreSQL 要 zhparser/pg_trgm——三家实现完全不同，所以做成能力位而不是代码分支）。
	FulltextCJK bool
	// AdvisoryLock：是否有跨进程互斥锁（迁移锁、备份锁）。
	AdvisoryLock bool
	// MultiWriter：是否允许多写连接。SQLite 单写，连接池必须限 1。
	MultiWriter bool
	// StringEquality：字符串比较语义。"binary"=敏感（PG），"ci"=不敏感（MySQL 默认），
	// "ascii-ci"=仅 ASCII 不敏感（SQLite）。唯一性与查重在不同取值下含义不同，必须显式暴露。
	StringEquality string
}

// Options 是连接参数。Path 给文件型库（SQLite），DSN 给服务型库（MySQL/PG）；
// 两者都给时以 DSN 为准。MaxOpen 为 0 时由驱动按自己的写模型决定默认值。
type Options struct {
	Path    string
	DSN     string
	MaxOpen int
	MaxIdle int
}

// Driver 是一个数据库驱动的实现。
type Driver interface {
	Name() string
	Caps() Caps
	Open(Options) (*gorm.DB, error)
	// Snapshot 把当前库拍成 dest 文件；只有 PhysicalSnapshot 为真才有意义。
	Snapshot(db *gorm.DB, dest string) error
	// Checkpoint 在替换库文件之前把预写日志落盘。
	Checkpoint(db *gorm.DB) error
	// Fingerprint 返回结构指纹（表与索引，稳定排序后哈希）。
	Fingerprint(db *gorm.DB) (string, error)
	// CountTables 返回用户表数量。
	CountTables(db *gorm.DB) (int, error)
}

var (
	mu       sync.RWMutex
	registry = map[string]Driver{}
)

// Register 登记一个驱动，由各驱动包的 init() 调用。
//
// 同名重复登记直接 panic：两个驱动抢一个名字时，Open 选到谁取决于导入顺序，
// 这种不确定性必须当场炸出来（与 feature.Register、apps.Register 同一口径）。
func Register(d Driver) {
	if d == nil {
		panic("dbdriver.Register: 空驱动")
	}
	name := strings.ToLower(strings.TrimSpace(d.Name()))
	if name == "" {
		panic("dbdriver.Register: 驱动缺少名字")
	}
	mu.Lock()
	defer mu.Unlock()
	if old, exists := registry[name]; exists {
		panic(fmt.Sprintf("dbdriver: 驱动 %q 重复登记（旧 %T，新 %T）", name, old, d))
	}
	registry[name] = d
}

// Get 取驱动。空名字按 DefaultName；未知名字返回 ErrNotRegistered 并列出本次构建登记了什么。
func Get(name string) (Driver, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		name = DefaultName
	}
	mu.RLock()
	defer mu.RUnlock()
	if d, ok := registry[name]; ok {
		return d, nil
	}
	return nil, fmt.Errorf("%w：%s（本次构建登记的驱动：%s）", ErrNotRegistered, name, strings.Join(Names(), ", "))
}

// Names 返回已登记驱动名（升序）。
func Names() []string {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]string, 0, len(registry))
	for name := range registry {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// Open 按驱动名连接数据库。未知驱动返回 ErrNotRegistered（绝不退回默认驱动，
// 否则配置写错时数据会被写进另一个库里）。
func Open(name string, opt Options) (*gorm.DB, error) {
	d, err := Get(name)
	if err != nil {
		return nil, err
	}
	if opt.MaxOpen < 0 {
		return nil, fmt.Errorf("dbdriver: MaxOpen 不能为负：%d", opt.MaxOpen)
	}
	if opt.MaxOpen == 0 && !d.Caps().MultiWriter {
		// 单写库必须限 1：SQLite 并发写会撞 SQLITE_BUSY（家族应用实测）。
		// 多写库交给驱动自己给默认值，避免这里替服务型库瞎设。
		opt.MaxOpen = 1
	}
	if opt.MaxIdle == 0 {
		opt.MaxIdle = opt.MaxOpen
	}
	db, err := d.Open(opt)
	if err != nil {
		return nil, fmt.Errorf("连接数据库（驱动 %s）失败: %w", d.Name(), err)
	}
	return db, nil
}

// GormConfig 给各驱动复用：日志接到底座 logger，只报慢查询与错误。
//
// IgnoreRecordNotFoundError 必须开：底座大量用「查不到就建」的写法（sysconfig 初始化、
// upsert 前置查询），关掉会把正常的 not-found 打成一片 WARN 噪声。
func GormConfig() *gorm.Config {
	return &gorm.Config{Logger: gormlogger.New(stdlog.New(logger.Writer("WARN"), "", 0), gormlogger.Config{
		SlowThreshold:             time.Second,
		LogLevel:                  gormlogger.Warn,
		IgnoreRecordNotFoundError: true,
	})}
}

// SetPool 统一设置连接池参数（各驱动 Open 之后调它，避免每份实现各写一套）。
// 参数为 0 表示沿用驱动已经设好的值。
func SetPool(db *gorm.DB, maxOpen, maxIdle int) error {
	if db == nil {
		return errors.New("dbdriver: 库句柄为空")
	}
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	if maxOpen > 0 {
		sqlDB.SetMaxOpenConns(maxOpen)
	}
	if maxIdle > 0 {
		sqlDB.SetMaxIdleConns(maxIdle)
	}
	return nil
}

// For 取当前连接实际在用的驱动。件里通常只拿到 *gorm.DB，不需要知道驱动名。
func For(db *gorm.DB) (Driver, error) {
	if db == nil || db.Dialector == nil {
		return nil, errors.New("dbdriver: 库句柄为空")
	}
	return Get(db.Dialector.Name())
}

// Snapshot / Checkpoint / Fingerprint / CountTables 按连接实际驱动分派。
func Snapshot(db *gorm.DB, dest string) error {
	d, err := For(db)
	if err != nil {
		return err
	}
	return d.Snapshot(db, dest)
}

func Checkpoint(db *gorm.DB) error {
	d, err := For(db)
	if err != nil {
		return err
	}
	return d.Checkpoint(db)
}

func Fingerprint(db *gorm.DB) (string, error) {
	d, err := For(db)
	if err != nil {
		return "", err
	}
	return d.Fingerprint(db)
}

func CountTables(db *gorm.DB) (int, error) {
	d, err := For(db)
	if err != nil {
		return 0, err
	}
	return d.CountTables(db)
}

// Cap 报告当前连接是否具备某项能力。
//
// 失败语义：取不到驱动时返回 false——**失败关闭**。能力未知时假定支持，
// 后果是备份/恢复这类动作会静默走到一条根本不存在的实现上。
func Cap(db *gorm.DB, pick func(Caps) bool) bool {
	d, err := For(db)
	if err != nil {
		return false
	}
	return pick(d.Caps())
}

// Capabilities 返回当前连接的完整能力表（诊断接口与 dbmigrate 用）。
// 取不到驱动时返回零值与错误，绝不返回一份"看起来全都支持"的默认表。
func Capabilities(db *gorm.DB) (Caps, error) {
	d, err := For(db)
	if err != nil {
		return Caps{}, err
	}
	return d.Caps(), nil
}

// Introspector 是"检查一个已经打开的库文件"的能力（不是当前连接）。
//
// 为什么单独一层：上传校验与数据包校验拿到的是刚从磁盘打开的 *sql.DB（可能不是
// 当前服务在用的那个库），只能按驱动查元数据。这一段不收进驱动的话，PRAGMA 与
// sqlite_master 就会散在 core/backup 的三个文件里——本轮之前正是这样，
// 换库时逐个找容易找漏，找漏一次就是"校验通过但库是坏的"。
type Introspector interface {
	TableCount(sqlDB *sql.DB) (int, error)
	Columns(sqlDB *sql.DB, table string) ([]Column, error)
	// AllTables 返回库里全部用户表（升序，排除内部对象）——迁移以真实存在的表为准。
	AllTables(sqlDB *sql.DB) ([]string, error)
	TableExists(sqlDB *sql.DB, table string) (bool, error)
	ColumnExists(sqlDB *sql.DB, table, column string) (bool, error)
	// IntegrityCheck 返回库自检结论；第一个返回值是"ok"或问题摘要，调用方负责记日志。
	IntegrityCheck(sqlDB *sql.DB) (string, error)
}

// Introspect 按驱动名取内省实现。未登记或驱动没实现都返回错误（不返回"全都行"的默认值）。
func Introspect(name string) (Introspector, error) {
	d, err := Get(name)
	if err != nil {
		return nil, err
	}
	it, ok := d.(Introspector)
	if !ok {
		return nil, fmt.Errorf("%w：驱动 %s 未提供元数据内省", ErrUnsupported, name)
	}
	return it, nil
}

// Column 是跨方言的列描述（迁移/比对工具按列类型做值转换）。
//
// Type 统一为小写逻辑类型词（text/integer/real/numeric/bool/datetime/date/bytes/json/
// uuid/other），由各驱动把自家类型名映射进来——上层引擎只认这套词，
// 不许出现 if mysql 分支（与 Caps 同一原则）。认不出的归 other，迁移时原值透传。
type Column struct {
	Name     string
	Type     string
	Nullable bool
}

// SchemaIntrospector 是「结构内省」小接口：表清单与列类型。
//
// 为什么和 Introspector 分开：Introspector 含 integrity_check 这类文件库专属能力，
// 服务型库不该实现整套；但迁移与诊断只需要结构信息——三个驱动都必须提供这两样。
type SchemaIntrospector interface {
	AllTables(sqlDB *sql.DB) ([]string, error)
	Columns(sqlDB *sql.DB, table string) ([]Column, error)
}

// Columns 按当前连接驱动取某表的列清单。
func Columns(db *gorm.DB, table string) ([]Column, error) {
	if db == nil || db.Dialector == nil {
		return nil, errors.New("dbdriver: 库句柄为空")
	}
	d, err := Get(db.Dialector.Name())
	if err != nil {
		return nil, err
	}
	it, ok := d.(SchemaIntrospector)
	if !ok {
		return nil, fmt.Errorf("%w：驱动 %s 未提供列内省", ErrUnsupported, d.Name())
	}
	sqlDB, err := db.DB()
	if err != nil {
		return err2(sqlDB, err)
	}
	return it.Columns(sqlDB, table)
}

// err2 是类型小助手：让上面一行既能返回 sqlDB 又能透传错误。
func err2(_ *sql.DB, err error) ([]Column, error) {
	return nil, err
}

// AllTables 按当前连接驱动列出全部用户表。
func AllTables(db *gorm.DB) ([]string, error) {
	if db == nil || db.Dialector == nil {
		return nil, errors.New("dbdriver: 库句柄为空")
	}
	d, err := Get(db.Dialector.Name())
	if err != nil {
		return nil, err
	}
	it, ok := d.(SchemaIntrospector)
	if !ok {
		return nil, fmt.Errorf("%w：驱动 %s 未提供表清单内省", ErrUnsupported, d.Name())
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}
	return it.AllTables(sqlDB)
}
