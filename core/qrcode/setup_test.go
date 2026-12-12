package qrcode

import (
	"path/filepath"
	"testing"

	"github.com/TechFunWay/appforge/core/database"
	"github.com/TechFunWay/appforge/core/sysconfig"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// 测试里反复出现的敏感串：断言「库里/响应里没有它」时统一用它，
// 一旦哪天把原文写进库或吐进响应，这些断言会立刻红。
const secret = "https://example.com/login?token=SECRET-9f3a-do-not-leak"

// newQRDB 起一份真实 SQLite（和 core/audit 的测试同一套写法），
// 走底座自己的 AutoMigrate + InitDefaultConfigs，保证测的是应用实际启动路径。
func newQRDB(t *testing.T) *gorm.DB {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db, err := database.InitDB(filepath.Join(t.TempDir(), "qrcode.db"))
	if err != nil {
		t.Fatalf("init db: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB(db) })
	if err := database.AutoMigrate(db); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	if err := sysconfig.InitDefaultConfigs(db); err != nil {
		t.Fatalf("init configs: %v", err)
	}
	return db
}

// newQRDBWithoutConfigs 用来验证「配置行还没落库（首次启动前）」时的回落口径。
func newQRDBWithoutConfigs(t *testing.T) *gorm.DB {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db, err := database.InitDB(filepath.Join(t.TempDir(), "qrcode-noconfig.db"))
	if err != nil {
		t.Fatalf("init db: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB(db) })
	if err := database.AutoMigrate(db); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	return db
}

// newPublicRouter 复刻 core/server 的公开挂载方式（Setup 回调拿到 /api 组）。
func newPublicRouter(db *gorm.DB) *gin.Engine {
	r := gin.New()
	api := r.Group("/api")
	setupRoutes(api, db)
	return r
}

// newAdminRouter 复刻 core/server 的管理端挂载方式（SetupAdmin 回调拿到 admin 组）。
func newAdminRouter(db *gorm.DB) *gin.Engine {
	r := gin.New()
	admin := r.Group("/api")
	setupAdminRoutes(admin, db)
	return r
}

// stats 读回全部统计行（按 id 升序）。
func allStats(t *testing.T, db *gorm.DB) []QRCodeStat {
	t.Helper()
	var rows []QRCodeStat
	if err := db.Order("id").Find(&rows).Error; err != nil {
		t.Fatalf("read stats: %v", err)
	}
	return rows
}

// rawContent 直接从 SQL 读原文列，绕开 gorm 的任何映射，
// 确保断言看的是数据库里真实存了什么。
func rawContent(t *testing.T, db *gorm.DB, id uint) string {
	t.Helper()
	var content string
	if err := db.Raw("SELECT content FROM qr_code_stats WHERE id = ?", id).Scan(&content).Error; err != nil {
		t.Fatalf("read raw content: %v", err)
	}
	return content
}

func mustSetConfig(t *testing.T, db *gorm.DB, key, value string) {
	t.Helper()
	if err := sysconfig.UpdateConfig(db, key, value, 0); err != nil {
		t.Fatalf("set config %s: %v", key, err)
	}
}
