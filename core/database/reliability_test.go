package database

import (
	"strings"
	"testing"

	"gorm.io/gorm"
)

func TestRunUpgradesRejectsDuplicateVersionsBeforeSideEffects(t *testing.T) {
	db := freshDB(t)
	calls := 0
	upgrades := []Upgrade{
		{Version: "0.1.0", Upgrade: func(db *gorm.DB) error {
			calls++
			return nil
		}},
		{Version: "1.0.0", Upgrade: func(db *gorm.DB) error {
			calls++
			return nil
		}},
		{Version: "v1.0.0", Upgrade: func(db *gorm.DB) error {
			calls++
			return nil
		}},
	}

	err := RunUpgrades(db, "1.0.0", upgrades)
	if err == nil || !strings.Contains(err.Error(), "duplicate upgrade version") {
		t.Fatalf("RunUpgrades error = %v, want duplicate version error", err)
	}
	if calls != 0 {
		t.Fatalf("upgrade callbacks ran %d times before duplicate rejection", calls)
	}
	var count int64
	if err := db.Model(&UpgradeRecord{}).Count(&count).Error; err != nil {
		t.Fatalf("count upgrade records: %v", err)
	}
	if count != 0 {
		t.Fatalf("upgrade records = %d, want zero side effects", count)
	}
}
