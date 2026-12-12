package sysconfig

import (
	"fmt"
	"testing"

	"github.com/TechFunWay/appforge/core/database"
)

func TestUpdateConfigConcurrentFirstWrite(t *testing.T) {
	db := setupTestDB(t)
	const writers = 16
	start := make(chan struct{})
	errs := make(chan error, writers)
	for i := 0; i < writers; i++ {
		go func(i int) {
			<-start
			errs <- UpdateConfig(db, "concurrent_first_write", fmt.Sprintf("value-%d", i), 42)
		}(i)
	}
	close(start)
	for i := 0; i < writers; i++ {
		if err := <-errs; err != nil {
			t.Errorf("concurrent UpdateConfig %d: %v", i, err)
		}
	}
	if t.Failed() {
		return
	}

	var rows []database.SystemConfig
	if err := db.Where("user_id = ? AND key = ?", 42, "concurrent_first_write").Find(&rows).Error; err != nil {
		t.Fatalf("read concurrent config: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("config rows = %d, want exactly one", len(rows))
	}
}

func TestUpdateConfigPreservesExistingColumns(t *testing.T) {
	db := setupTestDB(t)
	row := database.SystemConfig{UserID: 7, Key: "preserved_columns", Value: "before", Public: true}
	if err := db.Create(&row).Error; err != nil {
		t.Fatalf("create config: %v", err)
	}
	var before database.SystemConfig
	if err := db.Where("user_id = ? AND key = ?", 7, "preserved_columns").First(&before).Error; err != nil {
		t.Fatalf("read config before update: %v", err)
	}

	if err := UpdateConfig(db, "preserved_columns", "after", 7); err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}
	var after database.SystemConfig
	if err := db.Where("user_id = ? AND key = ?", 7, "preserved_columns").First(&after).Error; err != nil {
		t.Fatalf("read config after update: %v", err)
	}
	if after.Value != "after" {
		t.Fatalf("value = %q, want after", after.Value)
	}
	if after.ID != before.ID || !after.Public || !after.CreatedAt.Equal(before.CreatedAt) {
		t.Fatalf("upsert changed existing columns: before=%+v after=%+v", before, after)
	}
}

func TestInitDefaultConfigsConcurrent(t *testing.T) {
	db := setupTestDB(t)
	start := make(chan struct{})
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			errs <- InitDefaultConfigs(db)
		}()
	}
	close(start)
	for i := 0; i < 2; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent InitDefaultConfigs: %v", err)
		}
	}
	var count int64
	if err := db.Model(&database.SystemConfig{}).Where("user_id = 0").Count(&count).Error; err != nil {
		t.Fatalf("count default configs: %v", err)
	}
	if count != int64(len(ListConfigs(ScopeSystem))) {
		t.Fatalf("default config rows = %d, want %d", count, len(ListConfigs(ScopeSystem)))
	}
}
