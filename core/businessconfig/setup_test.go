// setup_test.go：测试内部工具——重置注册中心、拿临时库、共用样本定义。
// 与生产代码无关，只在 _test.go 里可见。
package businessconfig

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/TechFunWay/appforge/core/database"
	"github.com/TechFunWay/appforge/core/version"
	"gorm.io/gorm"
)

// jsonRawTrue 是 JSONField.Default 常用字面量。
var jsonRawTrue = json.RawMessage(`true`)

// resetRegistryForTest 清空 defs 并在测试结束时恢复，避免用例之间互相影响。
func resetRegistryForTest(t *testing.T) {
	t.Helper()
	registryMu.Lock()
	old := defs
	defs = map[string]Def{}
	registryMu.Unlock()
	t.Cleanup(func() {
		registryMu.Lock()
		defs = old
		registryMu.Unlock()
	})
}

// setIdentityForTest 用给定短名替换应用身份，测试结束自动还原。
// 用来验 TableName 的运行时派生与回退。
func setIdentityForTest(t *testing.T, name string) {
	t.Helper()
	orig := version.Ident
	origAppName := version.AppName
	version.Ident = version.Identity{Name: name}
	version.AppName = name
	t.Cleanup(func() {
		version.Ident = orig
		version.AppName = origAppName
	})
}

// newTestDB 打开一个临时 SQLite 库并把业务配置表建好。
// 每次测试一个独立文件，跑完自动清；只测本件，不依赖 core/database 里其他表。
func newTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bc.db")
	db, err := database.InitDB(path)
	if err != nil {
		t.Fatalf("init db: %v", err)
	}
	// Entity + AuditLog：audit.Log 在 handler 事务里写审计，测试里也要有表。
	if err := db.AutoMigrate(&Entity{}, &database.AuditLog{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB(db) })
	return db
}
