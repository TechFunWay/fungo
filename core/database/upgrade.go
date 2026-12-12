package database

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/TechFunWay/appforge/core/version"
	"gorm.io/gorm"
)

type UpgradeFunc func(db *gorm.DB) error

// 迁移记录状态：running 是执行中的占位（NoTx 迁移崩溃可能残留），
// failed 是 NoTx 迁移执行失败（启动直接报错停机，人工处理后清理），
// done 与空串（存量库回填前的历史记录）都视为已成功应用。
const (
	RecordStatusDone    = "done"
	RecordStatusRunning = "running"
	RecordStatusFailed  = "failed"
)

// coreModule 是框架级迁移的模块标识（空 Module 归一化成它）：
// 底座自己的回填迁移与历史记录（如 core/qrcode 的 0.0.1）都归到它名下。
const coreModule = "app"

// Upgrade describes a one-off data migration that runs after AutoMigrate.
// Each Upgrade runs at most once per module (tracked in upgrade_records by
// the (module, version) pair): modules may legitimately reuse version numbers
// (the framework's qrcode declares 0.0.1, so may any module).
type Upgrade struct {
	// Module 声明迁移归属的模块；空串归一化为框架级 coreModule。
	// 两个字段合起来是唯一键，应用启动时对同模块同版本重复声明报错。
	Module  string
	Version string
	Name    string // optional human-readable label, stored on UpgradeRecord
	Upgrade UpgradeFunc
	NoTx    bool // run outside a transaction (rare: SQLite DDL that cannot run in one)
}

// Upgrades holds versioned, one-off data migrations that run after AutoMigrate.
// Each upgrade runs at most once per module (tracked in the upgrade_records
// table). Append to this slice from an init() in your own package, or edit it
// directly:
//
//	database.Upgrades = append(database.Upgrades, database.Upgrade{
//	    Module:  "note",
//	    Version: "0.0.2",
//	    Upgrade: func(db *gorm.DB) error { return db.Exec("...").Error },
//	})
var Upgrades []Upgrade

// errClaimApplied 表示占位冲突后发现迁移已被另一实例成功应用——跳过它继续。
var errClaimApplied = errors.New("upgrade already applied by another instance")

// BackfillModuleUpgrade 是框架级回填迁移（设计 3.2 ①②③）：先把存量记录的
// module 统一回填成 'app'，再建 (module, version) 复合唯一索引。必须 NoTx
// （SQLite DDL 不宜包事务，同 rental 0.5.1 先例），且回填与建索引必须同一条
// 迁移（RunUpgrades 拒绝重复版本号声明）。Version 0.0.6 随 v0.0.6 引入且
// 实测空闲，必须排在一切带 Module 的迁移之前——SemVer 升序保证。
var BackfillModuleUpgrade = Upgrade{
	Module:  coreModule,
	Version: "0.0.6",
	Name:    "回填迁移记录模块标识并建立 (module, version) 复合唯一索引",
	NoTx:    true,
	Upgrade: func(db *gorm.DB) error {
		if err := db.Exec("UPDATE upgrade_records SET module = 'app' WHERE module = '' OR module IS NULL").Error; err != nil {
			return err
		}
		// 正常的老库不会出现同 (module, version) 重复（旧框架的迁移与记录同事务
		// 写入、重复声明启动即拒）；真出现了就是无法自动裁决的脏数据，
		// 给出人话报错让人工清理，绝不静默丢记录。
		var dupeGroups int64
		if err := db.Raw(
			"SELECT count(*) FROM (SELECT module, version FROM upgrade_records GROUP BY module, version HAVING count(*) > 1) AS dupes",
		).Scan(&dupeGroups).Error; err != nil {
			return err
		}
		if dupeGroups > 0 {
			return fmt.Errorf("存量 upgrade_records 有 %d 组同 (module, version) 重复记录，无法建立唯一索引；请人工核对清理后重启", dupeGroups)
		}
		// 建索引要先查存在性：`CREATE UNIQUE INDEX IF NOT EXISTS` 是 SQLite/PG 方言，
		// MySQL 8 直接语法错。db.Migrator().HasIndex 由 GORM 按方言翻译，三库通用。
		// （同库并发首启的窗口极小且索引本身幂等报错可忽略，这里不做额外锁。）
		if db.Migrator().HasIndex(&UpgradeRecord{}, "idx_upgrade_module_version") {
			return nil
		}
		return db.Exec("CREATE UNIQUE INDEX idx_upgrade_module_version ON upgrade_records (module, version)").Error
	},
}

func init() {
	Upgrades = append(Upgrades, BackfillModuleUpgrade)
}

// planUpgrades 只做校验与规划，不执行、不写库：把「这次启动要跑哪些声明式迁移」
// 算清楚。RunUpgrades 与 PendingUpgrades 共用它——否则"要不要先备份"和"实际会不会动结构"
// 迟早分叉成两套判断，那时备份守卫就会漏保或空转。
//
// 校验规则（与 RunUpgrades 一致）：
// recorded, in ascending SemVer order (ties: framework 'app' first, then by
// module name), each inside its own transaction (unless NoTx is set).
// Equivalent spellings such as 1, v1.0.0 and 1.0.0+build identify the same
// applied or declared version. Same-module duplicate declarations and invalid
// input are rejected before any callback or write.
//
// It refuses to start if any already-applied DB version is higher than the
// supplied appVersion, or if a previous NoTx run left a failed/running record
// behind. In particular, a stable DB schema is newer than a prerelease binary
// with the same numeric core.
//
// It is safe to call on every startup and is idempotent.
func planUpgrades(db *gorm.DB, appVersion string, upgrades []Upgrade) ([]Upgrade, error) {
	if err := validateVersion("app", appVersion); err != nil {
		return nil, err
	}

	normalized := make([]Upgrade, len(upgrades))
	for i, u := range upgrades {
		u.Module = normalizeModule(u.Module)
		if err := validateVersion("upgrade", u.Version); err != nil {
			return nil, err
		}
		normalized[i] = u
	}
	upgradeVersions := make([]string, len(normalized))
	for i, u := range normalized {
		upgradeVersions[i] = u.Version
	}
	comparisons, err := compareVersionList(upgradeVersions)
	if err != nil {
		return nil, fmt.Errorf("compare upgrade versions: %w", err)
	}
	// 同模块下语义等价的版本号（v1.0.0 与 1.0.0）视为重复声明；跨模块复用
	// 同一版本号合法（框架 qrcode 0.0.1 与业务模块 0.0.1 互不相干）。
	for i, u := range normalized {
		for j := 0; j < i; j++ {
			if u.Module == normalized[j].Module &&
				comparisons[versionPair{a: u.Version, b: normalized[j].Version}] == 0 {
				return nil, fmt.Errorf("duplicate upgrade version %q for module %q (already declared)", u.Version, u.Module)
			}
		}
	}

	var records []UpgradeRecord
	if err := db.Find(&records).Error; err != nil {
		return nil, err
	}
	for i := range records {
		// 存量库的记录（0.0.6 回填迁移之前）module 为空串，读取时归一化为
		// 框架级标识，保证与框架迁移的「已应用」判断在回填前后一致。
		records[i].Module = normalizeModule(records[i].Module)
	}
	for _, r := range records {
		if err := validateVersion("recorded", r.Version); err != nil {
			return nil, err
		}
		switch r.Status {
		case RecordStatusFailed:
			return nil, fmt.Errorf("迁移 %s(%s) 上次执行失败，人工处理并清理该记录后再启动", r.Module, r.Version)
		case RecordStatusRunning:
			return nil, fmt.Errorf("迁移 %s(%s) 状态 running：上次执行异常中断，确认后清理该记录再启动", r.Module, r.Version)
		}
	}
	for _, r := range records {
		cmp, err := version.Compare(r.Version, appVersion)
		if err != nil {
			return nil, fmt.Errorf("compare recorded version %q with app version %q: %w", r.Version, appVersion, err)
		}
		if cmp > 0 {
			return nil, fmt.Errorf("database schema (%s) is newer than this binary (%s); refusing to start to avoid corruption", r.Version, appVersion)
		}
	}

	pending := make([]Upgrade, 0, len(normalized))
	for _, u := range normalized {
		applied := false
		for _, r := range records {
			if r.Module != u.Module {
				continue
			}
			cmp, err := version.Compare(u.Version, r.Version)
			if err != nil {
				return nil, fmt.Errorf("compare upgrade version %q with recorded version %q: %w", u.Version, r.Version, err)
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
			return nil, fmt.Errorf("compare upgrade version %q with app version %q: %w", u.Version, appVersion, err)
		}
		if cmp <= 0 {
			pending = append(pending, u)
		}
	}

	// 所有版本均已验证且比较结果已计算；sort 回调只查表，不会吞掉错误。
	// 版本相同（不同模块合法复用版本号）时：框架级 'app' 最先，其余按模块名。
	sort.SliceStable(pending, func(i, j int) bool {
		if c := comparisons[versionPair{a: pending[i].Version, b: pending[j].Version}]; c != 0 {
			return c < 0
		}
		if (pending[i].Module == coreModule) != (pending[j].Module == coreModule) {
			return pending[i].Module == coreModule
		}
		return pending[i].Module < pending[j].Module
	})
	return pending, nil
}

// RunUpgrades 按 SemVer 升序执行尚未记录的迁移（同版本号时框架 app 优先，再按模块名），
// 每条各自包事务（NoTx 除外）。每次启动都可安全调用，幂等。
//
// 校验与规划见 planUpgrades：库中已应用版本高于本二进制、上次 NoTx 留下 failed/running 记录、
// 同模块重复声明版本号，一律拒绝启动。
func RunUpgrades(db *gorm.DB, appVersion string, upgrades []Upgrade) error {
	pending, err := planUpgrades(db, appVersion, upgrades)
	if err != nil {
		return err
	}

	for _, u := range pending {
		if err := applyUpgrade(db, u); err != nil {
			if errors.Is(err, errClaimApplied) {
				continue
			}
			return fmt.Errorf("upgrade %s(%s): %w", u.Module, u.Version, err)
		}
	}
	return nil
}

// PendingUpgrades 只读地列出本次启动将要执行的声明式迁移（含模块与版本）。
//
// 调用时机：备份守卫在 AutoMigrate / RunUpgrades 之前问一句"这次动不动结构"，
// 动就先拍快照。失败语义：与 RunUpgrades 相同的校验错误（脏记录、降档、重复声明）
// 原样返回——这些情况本来就会挡住启动，调用方不必二次判断。
func PendingUpgrades(db *gorm.DB, appVersion string, upgrades []Upgrade) ([]Upgrade, error) {
	return planUpgrades(db, appVersion, upgrades)
}

// HasPendingUpgrades 是 PendingUpgrades 的布尔版，给只要结论的调用方。
func HasPendingUpgrades(db *gorm.DB, appVersion string, upgrades []Upgrade) (bool, error) {
	pending, err := planUpgrades(db, appVersion, upgrades)
	return len(pending) > 0, err
}

func applyUpgrade(db *gorm.DB, u Upgrade) error {
	rec := UpgradeRecord{Module: u.Module, Version: u.Version, Name: u.Name, Status: RecordStatusRunning, UpgradedAt: time.Now()}
	if u.NoTx {
		// NoTx 没有事务可回滚：先落 running 占位占住唯一键（跨进程互斥），
		// 执行成功转 done、失败转 failed。绝不能「先占位后回滚」——中途失败会
		// 留下永久占位，下次启动静默跳过这条迁移（比不加互斥更糟）。
		if err := db.Create(&rec).Error; err != nil {
			return claimConflict(db, u, err)
		}
		if err := u.Upgrade(db); err != nil {
			if updErr := db.Model(&UpgradeRecord{}).
				Where("module = ? AND version = ?", u.Module, u.Version).
				Updates(map[string]interface{}{"status": RecordStatusFailed, "last_error": err.Error()}).Error; updErr != nil {
				return fmt.Errorf("upgrade failed and the failure record could not be written: %v; upgrade error: %w", updErr, err)
			}
			return fmt.Errorf("upgrade failed (recorded as failed): %w", err)
		}
		return db.Model(&UpgradeRecord{}).
			Where("module = ? AND version = ?", u.Module, u.Version).
			Update("status", RecordStatusDone).Error
	}
	return db.Transaction(func(tx *gorm.DB) error {
		// 普通迁移有事务：占位失败随整个事务回滚，不会留下任何痕迹。
		if err := tx.Create(&rec).Error; err != nil {
			return err
		}
		if err := u.Upgrade(tx); err != nil {
			return err
		}
		return tx.Model(&UpgradeRecord{}).
			Where("module = ? AND version = ?", u.Module, u.Version).
			Update("status", RecordStatusDone).Error
	})
}

// claimConflict 处理占位插入的 UNIQUE 冲突：重读记录定夺——另一实例已完成则
// 跳过（跳过前会记日志），失败/执行中则拒绝启动；读不到记录说明冲突方的事务
// 尚未提交，本次启动失败重试（静默跳过会在对方回滚时造成迁移丢失）。
func claimConflict(db *gorm.DB, u Upgrade, cause error) error {
	var r UpgradeRecord
	readErr := db.Where("module = ? AND version = ?", u.Module, u.Version).First(&r).Error
	switch {
	case errors.Is(readErr, gorm.ErrRecordNotFound):
		return fmt.Errorf("迁移 %s(%s) 占位冲突但未见已提交记录：另一实例可能正在执行，请重试启动", u.Module, u.Version)
	case readErr != nil:
		return fmt.Errorf("迁移 %s(%s) 占位冲突后重读失败: %v（原始冲突: %v）", u.Module, u.Version, readErr, cause)
	case r.Status == RecordStatusDone || r.Status == "":
		return fmt.Errorf("%w: %s(%s) 已由另一实例应用", errClaimApplied, u.Module, u.Version)
	case r.Status == RecordStatusFailed:
		return fmt.Errorf("迁移 %s(%s) 在另一实例执行失败，人工处理后清理该记录再启动", u.Module, u.Version)
	default:
		return fmt.Errorf("迁移 %s(%s) 正在被另一实例执行，请重试启动", u.Module, u.Version)
	}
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

func normalizeModule(m string) string {
	if strings.TrimSpace(m) == "" {
		return coreModule
	}
	return m
}
