package database

import (
	"fmt"
	"sort"
	"time"

	"github.com/TechFunWay/appforge/kit/version"
	"gorm.io/gorm"
)

type UpgradeFunc func(db *gorm.DB) error

// Upgrade describes a one-off data migration that runs after AutoMigrate.
// Each Upgrade runs at most once (tracked in upgrade_records by Version).
type Upgrade struct {
	Version string
	Name    string // optional human-readable label, stored on UpgradeRecord
	Upgrade UpgradeFunc
	NoTx    bool // run outside a transaction (rare: SQLite DDL that cannot run in one)
}

// Upgrades holds versioned, one-off data migrations that run after AutoMigrate.
// Each upgrade runs at most once (tracked in the upgrade_records table). Append
// to this slice from an init() in your own package, or edit it directly:
//
//	database.Upgrades = append(database.Upgrades, database.Upgrade{
//	    Version: "0.0.2",
//	    Upgrade: func(db *gorm.DB) error { return db.Exec("...").Error },
//	})
var Upgrades []Upgrade

// RunUpgrades applies every upgrade whose Version has not yet been recorded,
// in ascending SemVer order, each inside its own transaction (unless NoTx is
// set). Equivalent spellings such as 1, v1.0.0 and 1.0.0+build identify the
// same applied or declared version. Duplicate declarations and invalid input
// are rejected before any callback or write.
//
// It refuses to start if an already-applied DB version is higher than the
// supplied appVersion. In particular, a stable DB schema is newer than a
// prerelease binary with the same numeric core.
//
// It is safe to call on every startup and is idempotent.
func RunUpgrades(db *gorm.DB, appVersion string, upgrades []Upgrade) error {
	if err := validateVersion("app", appVersion); err != nil {
		return err
	}

	upgradeVersions := make([]string, len(upgrades))
	for i, u := range upgrades {
		if err := validateVersion("upgrade", u.Version); err != nil {
			return err
		}
		upgradeVersions[i] = u.Version
	}
	comparisons, err := compareVersionList(upgradeVersions)
	if err != nil {
		return fmt.Errorf("compare upgrade versions: %w", err)
	}
	for i, u := range upgrades {
		for j := 0; j < i; j++ {
			if comparisons[versionPair{a: u.Version, b: upgrades[j].Version}] == 0 {
				return fmt.Errorf("duplicate upgrade version %q (already declared as %q)", u.Version, upgrades[j].Version)
			}
		}
	}

	var records []UpgradeRecord
	if err := db.Find(&records).Error; err != nil {
		return err
	}
	for _, r := range records {
		if err := validateVersion("recorded", r.Version); err != nil {
			return err
		}
	}
	for _, r := range records {
		cmp, err := version.Compare(r.Version, appVersion)
		if err != nil {
			return fmt.Errorf("compare recorded version %q with app version %q: %w", r.Version, appVersion, err)
		}
		if cmp > 0 {
			return fmt.Errorf("database schema (%s) is newer than this binary (%s); refusing to start to avoid corruption", r.Version, appVersion)
		}
	}

	pending := make([]Upgrade, 0, len(upgrades))
	for _, u := range upgrades {
		applied := false
		for _, r := range records {
			cmp, err := version.Compare(u.Version, r.Version)
			if err != nil {
				return fmt.Errorf("compare upgrade version %q with recorded version %q: %w", u.Version, r.Version, err)
			}
			if cmp == 0 {
				applied = true
				break
			}
		}
		if applied {
			continue
		}
		cmp, err := version.Compare(u.Version, appVersion)
		if err != nil {
			return fmt.Errorf("compare upgrade version %q with app version %q: %w", u.Version, appVersion, err)
		}
		if cmp <= 0 {
			pending = append(pending, u)
		}
	}

	// 所有版本均已验证且比较结果已计算；sort 回调只查表，不会吞掉错误。
	sort.SliceStable(pending, func(i, j int) bool {
		return comparisons[versionPair{a: pending[i].Version, b: pending[j].Version}] < 0
	})

	for _, u := range pending {
		if err := applyUpgrade(db, u); err != nil {
			return fmt.Errorf("upgrade %s: %w", u.Version, err)
		}
	}
	return nil
}

func applyUpgrade(db *gorm.DB, u Upgrade) error {
	rec := UpgradeRecord{Version: u.Version, Name: u.Name, UpgradedAt: time.Now()}
	if u.NoTx {
		if err := u.Upgrade(db); err != nil {
			return err
		}
		return db.Create(&rec).Error
	}
	return db.Transaction(func(tx *gorm.DB) error {
		if err := u.Upgrade(tx); err != nil {
			return err
		}
		return tx.Create(&rec).Error
	})
}

// ListUpgradeRecords returns every applied upgrade record, newest version
// first, for the admin upgrade-history endpoint. Invalid stored versions are
// returned as errors instead of being silently converted to zero for sorting.
func ListUpgradeRecords(db *gorm.DB) ([]UpgradeRecord, error) {
	var records []UpgradeRecord
	if err := db.Order("upgraded_at DESC").Find(&records).Error; err != nil {
		return nil, err
	}
	versions := make([]string, len(records))
	for i, r := range records {
		if err := validateVersion("recorded", r.Version); err != nil {
			return nil, err
		}
		versions[i] = r.Version
	}
	comparisons, err := compareVersionList(versions)
	if err != nil {
		return nil, fmt.Errorf("compare recorded versions: %w", err)
	}
	sort.SliceStable(records, func(i, j int) bool {
		return comparisons[versionPair{a: records[i].Version, b: records[j].Version}] > 0
	})
	return records, nil
}

func validateVersion(kind, value string) error {
	if _, err := version.Compare(value, value); err != nil {
		return fmt.Errorf("invalid %s version %q: %w", kind, value, err)
	}
	return nil
}

type versionPair struct {
	a, b string
}

// compareVersionList 预先计算排序所需的全部结果，使 sort 回调无需处理 error。
func compareVersionList(versions []string) (map[versionPair]int, error) {
	comparisons := make(map[versionPair]int)
	for i, a := range versions {
		for j := 0; j <= i; j++ {
			b := versions[j]
			cmp, err := version.Compare(a, b)
			if err != nil {
				return nil, err
			}
			comparisons[versionPair{a: a, b: b}] = cmp
			comparisons[versionPair{a: b, b: a}] = -cmp
		}
	}
	return comparisons, nil
}
