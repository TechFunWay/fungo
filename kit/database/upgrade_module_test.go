package database

import (
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestModuleMigrationsCrossModuleSameVersionBothRun(t *testing.T) {
	db := freshDB(t)
	ran := map[string]int{}
	upgrades := []Upgrade{
		{Module: "app", Version: "0.0.1", Upgrade: func(*gorm.DB) error { ran["app.0.0.1"]++; return nil }},
		{Module: "chore", Version: "0.0.1", Upgrade: func(*gorm.DB) error { ran["chore.0.0.1"]++; return nil }},
		{Module: "lists", Version: "0.0.1", Upgrade: func(*gorm.DB) error { ran["lists.0.0.1"]++; return nil }},
	}
	if err := RunUpgrades(db, "0.2.0", upgrades); err != nil {
		t.Fatalf("cross-module same version must all run: %v", err)
	}
	for _, key := range []string{"app.0.0.1", "chore.0.0.1", "lists.0.0.1"} {
		if ran[key] != 1 {
			t.Fatalf("%s ran %d times, want 1", key, ran[key])
		}
	}
	// 重启幂等：三个都不再执行。
	if err := RunUpgrades(db, "0.2.0", upgrades); err != nil {
		t.Fatalf("restart: %v", err)
	}
	for _, key := range []string{"app.0.0.1", "chore.0.0.1", "lists.0.0.1"} {
		if ran[key] != 1 {
			t.Fatalf("%s ran %d times after restart, want still 1", key, ran[key])
		}
	}
}

func TestModuleMigrationsSameModuleDuplicateStillRejected(t *testing.T) {
	db := freshDB(t)
	ran := 0
	upgrades := []Upgrade{
		{Module: "chore", Version: "0.0.1", Upgrade: func(*gorm.DB) error { ran++; return nil }},
		{Module: "chore", Version: "v0.0.1", Upgrade: func(*gorm.DB) error { ran++; return nil }}, // 与 0.0.1 语义等价（v 前缀）
	}
	err := RunUpgrades(db, "1.0.0", upgrades)
	if err == nil || !strings.Contains(err.Error(), "duplicate upgrade version") {
		t.Fatalf("err = %v, want duplicate version error", err)
	}
	if ran != 0 {
		t.Fatalf("side effects before duplicate rejection: %d", ran)
	}
}

func TestLegacyDBBackfillThenUniqueIndex(t *testing.T) {
	// 造一个「0.0.6 之前的老库」：upgrade_records 只有旧四列、存量两行
	// module 为空串的记录（模拟旧版框架留下的状态）。不能走 freshDB——
	// 它会按新结构建表。
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.Exec(`CREATE TABLE upgrade_records (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		version TEXT NOT NULL,
		name TEXT,
		upgraded_at DATETIME
	)`).Error; err != nil {
		t.Fatalf("create legacy table: %v", err)
	}
	for _, v := range []string{"0.0.1", "0.0.2"} {
		if err := db.Exec("INSERT INTO upgrade_records (version, upgraded_at) VALUES (?, datetime('now'))", v).Error; err != nil {
			t.Fatalf("seed legacy rows: %v", err)
		}
	}
	// 生产顺序是 AutoMigrate（给老表补 module/status/last_error 列）→ RunUpgrades。
	if err := db.AutoMigrate(&UpgradeRecord{}); err != nil {
		t.Fatalf("automigrate legacy table: %v", err)
	}

	frameworkRan, choreRan := false, false
	upgrades := []Upgrade{
		BackfillModuleUpgrade,
		{Module: "app", Version: "0.0.2", Upgrade: func(*gorm.DB) error { frameworkRan = true; return nil }}, // 与存量 'app' 0.0.2 记录语义等价 → 跳过
		{Module: "chore", Version: "0.0.1", Upgrade: func(*gorm.DB) error { choreRan = true; return nil }},   // 新模块 → 执行
	}
	if err := RunUpgrades(db, "1.0.0", upgrades); err != nil {
		t.Fatalf("legacy db upgrade must succeed: %v", err)
	}
	// 存量记录被回填成 module='app' 后：框架同版本迁移被判定已应用，新模块照跑。
	if frameworkRan {
		t.Fatal("framework 0.0.2 must be recognized as applied after backfill")
	}
	if !choreRan {
		t.Fatal("new module migration must run")
	}
	var count int64
	db.Model(&UpgradeRecord{}).Where("module = 'app'").Count(&count)
	// 两条存量行（0.0.1、0.0.2）+ 回填迁移自身的记录（'app', '0.0.6'）。
	if count != 3 {
		t.Fatalf("backfilled app records = %d, want 3", count)
	}
	// 复合唯一索引存在且生效。
	if err := db.Exec("INSERT INTO upgrade_records (module, version, upgraded_at) VALUES ('app', '0.0.1', datetime('now'))").Error; err == nil {
		t.Fatal("unique (module, version) index must reject duplicates")
	}
	if err := db.Exec("INSERT INTO upgrade_records (module, version, upgraded_at) VALUES ('pets', '0.0.1', datetime('now'))").Error; err != nil {
		t.Fatalf("different module same version must be allowed: %v", err)
	}
}

func TestBackfillOrderBeforeModuleMigrations(t *testing.T) {
	db := freshDB(t)
	// 业务模块的迁移故意也用 0.0.6：排序约定里 'app' 必须先跑（否则该迁移
	// 写记录时模块标识约定还没建立）。
	order := []string{}
	upgrades := []Upgrade{
		{Module: "chore", Version: "0.0.6", Upgrade: func(*gorm.DB) error { order = append(order, "chore"); return nil }},
		BackfillModuleUpgrade,
	}
	if err := RunUpgrades(db, "1.0.0", upgrades); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(order) != 1 || order[0] != "chore" {
		t.Fatalf("chore must also run; order = %v", order)
	}
	// 用记录时间断言排序约定：回填先于同版本的业务模块迁移。
	var backfillRec, choreRec UpgradeRecord
	if err := db.Where("module = 'app' AND version = '0.0.6'").First(&backfillRec).Error; err != nil {
		t.Fatalf("backfill record missing: %v", err)
	}
	if err := db.Where("module = 'chore' AND version = '0.0.6'").First(&choreRec).Error; err != nil {
		t.Fatalf("chore record missing: %v", err)
	}
	if backfillRec.UpgradedAt.After(choreRec.UpgradedAt) {
		t.Fatal("backfill must be applied before module migration of the same version")
	}
}

func TestNoTxFailureRecordsFailedAndRefusesRestart(t *testing.T) {
	db := freshDB(t)
	boom := errors.New("boom")
	failUpgrade := Upgrade{Module: "chore", Version: "0.0.2", NoTx: true, Upgrade: func(*gorm.DB) error { return boom }}
	err := RunUpgrades(db, "1.0.0", []Upgrade{failUpgrade})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v, want boom", err)
	}
	var rec UpgradeRecord
	if err := db.Where("module = 'chore' AND version = '0.0.2'").First(&rec).Error; err != nil {
		t.Fatalf("failed record must persist: %v", err)
	}
	if rec.Status != RecordStatusFailed {
		t.Fatalf("status = %q, want failed", rec.Status)
	}
	// 下次启动：看到 failed 直接拒绝，且不执行任何回调。
	ran := false
	refuse := Upgrade{Module: "chore", Version: "0.0.2", NoTx: true, Upgrade: func(*gorm.DB) error { ran = true; return nil }}
	err = RunUpgrades(db, "1.0.0", []Upgrade{refuse})
	if err == nil || !strings.Contains(err.Error(), "上次执行失败") {
		t.Fatalf("restart err = %v, want refuse-on-failed", err)
	}
	if ran {
		t.Fatal("no callback may run when a failed record exists")
	}
}

func TestRunningRecordRefusesStart(t *testing.T) {
	db := freshDB(t)
	if err := db.Create(&UpgradeRecord{Module: "chore", Version: "0.0.3", Status: RecordStatusRunning, UpgradedAt: time.Now()}).Error; err != nil {
		t.Fatalf("seed running record: %v", err)
	}
	err := RunUpgrades(db, "1.0.0", []Upgrade{})
	if err == nil || !strings.Contains(err.Error(), "running") {
		t.Fatalf("err = %v, want refuse-on-running", err)
	}
}

func TestNormalizeModule(t *testing.T) {
	if normalizeModule("") != "app" || normalizeModule("  ") != "app" {
		t.Fatal("empty module must normalize to core")
	}
	if normalizeModule("chore") != "chore" {
		t.Fatal("explicit module preserved")
	}
}
