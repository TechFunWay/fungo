package database

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestRunUpgradesRejectsEquivalentVersionsBeforeSideEffects(t *testing.T) {
	tests := []struct {
		name string
		a, b string
	}{
		{name: "v prefix", a: "1.0.0", b: "v1.0.0"},
		{name: "omitted segments and upper prefix", a: "1", b: "V1.0.0"},
		{name: "build metadata", a: "1.0.0+build.1", b: "V1+build.2"},
		{name: "prerelease build metadata", a: "1.0.0-rc.1+build.1", b: "v1.0.0-rc.1+build.2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := freshDB(t)
			calls := 0
			upgrade := func(version string) Upgrade {
				return Upgrade{Version: version, Upgrade: func(db *gorm.DB) error {
					calls++
					return db.Exec("CREATE TABLE unexpected_side_effect (id INTEGER)").Error
				}}
			}
			upgrades := []Upgrade{upgrade("0.1.0"), upgrade(tt.a), upgrade(tt.b)}
			err := RunUpgrades(db, "2.0.0", upgrades)
			if err == nil || !strings.Contains(err.Error(), "duplicate upgrade version") {
				t.Fatalf("RunUpgrades error = %v, want duplicate version error", err)
			}
			if calls != 0 {
				t.Fatalf("upgrade callbacks ran %d times before duplicate rejection", calls)
			}
			assertUpgradeRecordCount(t, db, 0)
			var tables int64
			if err := db.Raw("SELECT count(*) FROM sqlite_master WHERE type='table' AND name='unexpected_side_effect'").Scan(&tables).Error; err != nil {
				t.Fatalf("check side-effect table: %v", err)
			}
			if tables != 0 {
				t.Fatal("migration side effect occurred before duplicate rejection")
			}
		})
	}
}

func TestRunUpgradesRejectsInvalidInputsBeforeSideEffects(t *testing.T) {
	tests := []struct {
		name            string
		appVersion      string
		recordedVersion string
		upgradeVersions []string
		wantError       string
	}{
		{
			name:            "app version",
			appVersion:      "dev",
			upgradeVersions: []string{"0.1.0"},
			wantError:       "invalid app version",
		},
		{
			name:            "upgrade version after valid declaration",
			appVersion:      "2.0.0",
			upgradeVersions: []string{"0.1.0", "1.0.0-01"},
			wantError:       "invalid upgrade version",
		},
		{
			name:            "stored record",
			appVersion:      "1.0.0",
			recordedVersion: "not-a-version",
			upgradeVersions: []string{"0.1.0"},
			wantError:       "invalid recorded version",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := freshDB(t)
			var initialRecords int64
			if tt.recordedVersion != "" {
				if err := db.Create(&UpgradeRecord{Version: tt.recordedVersion}).Error; err != nil {
					t.Fatalf("seed record: %v", err)
				}
				initialRecords = 1
			}
			calls := 0
			upgrades := make([]Upgrade, 0, len(tt.upgradeVersions))
			for _, value := range tt.upgradeVersions {
				upgrades = append(upgrades, Upgrade{Version: value, Upgrade: func(db *gorm.DB) error {
					calls++
					return db.Exec("CREATE TABLE unexpected_invalid_input_effect (id INTEGER)").Error
				}})
			}
			err := RunUpgrades(db, tt.appVersion, upgrades)
			if err == nil || !strings.Contains(err.Error(), tt.wantError) {
				t.Fatalf("RunUpgrades error = %v, want error containing %q", err, tt.wantError)
			}
			if calls != 0 {
				t.Fatalf("upgrade callbacks ran %d times after invalid input", calls)
			}
			assertUpgradeRecordCount(t, db, initialRecords)
		})
	}
}

func TestListUpgradeRecordsRejectsInvalidStoredVersion(t *testing.T) {
	db := freshDB(t)
	if err := db.Create(&UpgradeRecord{Version: "dev"}).Error; err != nil {
		t.Fatalf("seed invalid record: %v", err)
	}
	if _, err := ListUpgradeRecords(db); err == nil || !strings.Contains(err.Error(), "invalid recorded version") {
		t.Fatalf("ListUpgradeRecords error = %v, want invalid recorded version error", err)
	}
}

func TestRunUpgradesStableDBRejectsPrereleaseBinaryBeforeSideEffects(t *testing.T) {
	db := freshDB(t)
	if err := db.Create(&UpgradeRecord{Version: "1.0.0+build.7"}).Error; err != nil {
		t.Fatalf("seed stable record: %v", err)
	}
	calls := 0
	upgrades := []Upgrade{{Version: "0.9.0", Upgrade: func(db *gorm.DB) error {
		calls++
		return nil
	}}}
	err := RunUpgrades(db, "V1.0.0-rc.1", upgrades)
	if err == nil || !strings.Contains(err.Error(), "is newer than this binary") {
		t.Fatalf("RunUpgrades error = %v, want prerelease downgrade protection", err)
	}
	if calls != 0 {
		t.Fatalf("upgrade callbacks ran %d times during downgrade rejection", calls)
	}
	assertUpgradeRecordCount(t, db, 1)
}

func TestRunUpgradesSemverOrderAndRestartIdempotence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "semver-upgrades.db")
	db := openSemverTestDB(t, path)
	calls := make([]string, 0, 3)
	makeUpgrade := func(value, label string) Upgrade {
		return Upgrade{Version: value, Name: label, Upgrade: func(db *gorm.DB) error {
			calls = append(calls, label)
			if err := db.Exec("CREATE TABLE IF NOT EXISTS migration_order (id INTEGER PRIMARY KEY AUTOINCREMENT, label TEXT NOT NULL)").Error; err != nil {
				return err
			}
			return db.Exec("INSERT INTO migration_order (label) VALUES (?)", label).Error
		}}
	}

	// 故意乱序声明：必须按 alpha < rc < stable 执行，而不是按声明或字符串排序。
	initial := []Upgrade{
		makeUpgrade("1.0.0", "stable"),
		makeUpgrade("1.0.0-rc.1+build.1", "rc"),
		makeUpgrade("v1.0.0-alpha.2", "alpha"),
	}
	if err := RunUpgrades(db, "1.0.0", initial); err != nil {
		t.Fatalf("first RunUpgrades: %v", err)
	}
	wantCalls := []string{"alpha", "rc", "stable"}
	if !reflect.DeepEqual(calls, wantCalls) {
		t.Fatalf("migration callback order = %v, want %v", calls, wantCalls)
	}
	assertMigrationLabels(t, db, wantCalls)
	assertUpgradeRecordCount(t, db, 3)
	closeSemverTestDB(t, db)

	// 模拟进程重启：声明使用等价拼写，不应重复执行或新增迁移记录。
	db = openSemverTestDB(t, path)
	defer closeSemverTestDB(t, db)
	restarted := []Upgrade{
		makeUpgrade("V1+restart", "stable-again"),
		makeUpgrade("V1.0.0-rc.1+build.2", "rc-again"),
		makeUpgrade("v1.0.0-alpha.2+other", "alpha-again"),
	}
	if err := RunUpgrades(db, "1.0.0+restart", restarted); err != nil {
		t.Fatalf("restarted RunUpgrades: %v", err)
	}
	if !reflect.DeepEqual(calls, wantCalls) {
		t.Fatalf("callbacks after restart = %v, want unchanged %v", calls, wantCalls)
	}
	assertMigrationLabels(t, db, wantCalls)
	assertUpgradeRecordCount(t, db, 3)

	records, err := ListUpgradeRecords(db)
	if err != nil {
		t.Fatalf("ListUpgradeRecords: %v", err)
	}
	gotVersions := make([]string, len(records))
	for i, record := range records {
		gotVersions[i] = record.Version
	}
	wantVersions := []string{"1.0.0", "1.0.0-rc.1+build.1", "v1.0.0-alpha.2"}
	if !reflect.DeepEqual(gotVersions, wantVersions) {
		t.Fatalf("listed version order = %v, want %v", gotVersions, wantVersions)
	}
}

func openSemverTestDB(t *testing.T, path string) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		t.Fatalf("open SQLite %s: %v", path, err)
	}
	if err := db.AutoMigrate(&UpgradeRecord{}); err != nil {
		t.Fatalf("migrate upgrade records: %v", err)
	}
	return db
}

func closeSemverTestDB(t *testing.T, db *gorm.DB) {
	t.Helper()
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get SQL DB: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close SQLite: %v", err)
	}
}

func assertUpgradeRecordCount(t *testing.T, db *gorm.DB, want int64) {
	t.Helper()
	var got int64
	if err := db.Model(&UpgradeRecord{}).Count(&got).Error; err != nil {
		t.Fatalf("count upgrade records: %v", err)
	}
	if got != want {
		t.Fatalf("upgrade record count = %d, want %d", got, want)
	}
}

func assertMigrationLabels(t *testing.T, db *gorm.DB, want []string) {
	t.Helper()
	var got []string
	if err := db.Table("migration_order").Order("id").Pluck("label", &got).Error; err != nil {
		t.Fatalf("read migration order: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("stored migration order = %v, want %v", got, want)
	}
}
