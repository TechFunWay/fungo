package database

import (
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func freshDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&UpgradeRecord{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

func TestRunUpgradesRejectsDowngrade(t *testing.T) {
	db := freshDB(t)
	// Pretend a previous binary already migrated us to 1.0.0.
	db.Create(&UpgradeRecord{Version: "1.0.0"})

	err := RunUpgrades(db, "0.5.0", []Upgrade{})
	if err == nil {
		t.Fatalf("expected downgrade error, got nil")
	}
}

func TestRunUpgradesAppliesPendingAndSkipsApplied(t *testing.T) {
	db := freshDB(t)
	db.Create(&UpgradeRecord{Version: "0.1.0"})

	called := false
	upgrades := []Upgrade{
		{Version: "0.1.0", Upgrade: func(db *gorm.DB) error {
			called = true
			return nil
		}},
		{Version: "0.2.0", Name: "add_x", Upgrade: func(db *gorm.DB) error {
			return db.Exec("CREATE TABLE IF NOT EXISTS x (id INTEGER)").Error
		}},
	}
	if err := RunUpgrades(db, "0.2.0", upgrades); err != nil {
		t.Fatalf("RunUpgrades: %v", err)
	}
	if called {
		t.Fatalf("already-applied 0.1.0 ran again")
	}

	var rec UpgradeRecord
	if err := db.Where("version = ?", "0.2.0").First(&rec).Error; err != nil {
		t.Fatalf("0.2.0 not recorded: %v", err)
	}
	if rec.Name != "add_x" {
		t.Fatalf("name not persisted, got %q", rec.Name)
	}
}

func TestRunUpgradesNoTx(t *testing.T) {
	db := freshDB(t)
	upgrades := []Upgrade{
		{
			Version: "0.0.1",
			Name:    "no_tx_test",
			NoTx:    true,
			Upgrade: func(db *gorm.DB) error {
				return db.Exec("CREATE TABLE IF NOT EXISTS no_tx_marker (id INTEGER)").Error
			},
		},
	}
	if err := RunUpgrades(db, "0.1.0", upgrades); err != nil {
		t.Fatalf("RunUpgrades NoTx: %v", err)
	}

	var rec UpgradeRecord
	if err := db.Where("version = ?", "0.0.1").First(&rec).Error; err != nil {
		t.Fatalf("NoTx upgrade not recorded: %v", err)
	}
	if rec.Name != "no_tx_test" {
		t.Fatalf("Name not persisted for NoTx upgrade: got %q", rec.Name)
	}

	// The upgrade side effect must actually have happened outside the txn.
	var count int64
	db.Raw("SELECT count(*) FROM sqlite_master WHERE type='table' AND name='no_tx_marker'").Scan(&count)
	if count != 1 {
		t.Fatalf("NoTx upgrade did not create table (count=%d)", count)
	}
}
