package main

import (
	"testing"

	"github.com/TechFunWay/fungo/core/businessconfig"
	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/feature"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// dbmigrate -prepare 依赖 feature.RunModels() 把可插拔件通过 Models 钩子登记的
// 模型（authz_templates、业务配置表）放进 database.AllModels；漏掉调用时这些表
// 不会在目标库建立，随后逐表拷贝会失败。
func TestRunModelsRegistersFeatureTables(t *testing.T) {
	feature.RunModels()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := database.AutoMigrate(db); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	for _, table := range []string{"authz_templates", businessconfig.TableName()} {
		if !db.Migrator().HasTable(table) {
			t.Fatalf("feature.RunModels 后目标库仍缺少表 %q", table)
		}
	}
}
