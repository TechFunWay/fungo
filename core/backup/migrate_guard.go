package backup

// migrate_guard.go：结构变更前的自动快照。
//
// 治的是什么：父仓库规范（.agents/memory/data-migration-safety.md，2026-12-09 定调）要求
// 「升级前先全盘备份」，但底座此前只在**恢复**时自动拍快照，**改表**之前什么都不做——
// 而真正容易把库改坏的是改表那一刻：AutoMigrate 会按模型悄悄加列建索引，
// 声明式迁移里一条写坏的 ALTER 就没有回头路（SQLite 的 ALTER 大多不可回滚）。
//
// 触发时机：core/server 在 AutoMigrate 与 RunUpgrades 之前调用件钩子 BeforeMigrate。
// 判断依据两条：① 有尚未执行的声明式迁移（database.PendingUpgrades）；
// ② 库结构指纹与上次记录不一致（覆盖 AutoMigrate 这种不进 upgrade_records 的变化）。
// 两条都不成立就什么都不做，绝不会每次启动都堆一个备份文件。

import (
	"errors"
	"strings"

	"github.com/TechFunWay/appforge/core/dbdriver"

	"github.com/TechFunWay/appforge/core/database"
	"github.com/TechFunWay/appforge/core/logger"
	"github.com/TechFunWay/appforge/core/sysconfig"
	"github.com/TechFunWay/appforge/core/version"

	"gorm.io/gorm"
)

const (
	// ConfigMigrateBackup 是"结构变更前先备份"的开关，默认开。
	ConfigMigrateBackup = "backup_before_migrate"
	// configSchemaFingerprint 存上次的库结构指纹。它是底座内部状态，
	// 所以注册成 internal：配置接口既不返回也不允许写（防止被误改导致误判）。
	configSchemaFingerprint = "schema_fingerprint"
)

// guardDecision 是要不要拍快照的纯判断，单独抽出来是为了能把边界情况全列成表测掉。
//
// 参数：enabled 开关；pending 有无待执行迁移；saved 上次指纹（可能为空）；
// current 本次指纹，haveCurrent 表示是否读成功（非 SQLite 驱动读不到）；
// fresh 表示库里一张表都没有（首次安装）。
func guardDecision(enabled, pending, canSnapshot bool, saved, current string, haveCurrent, fresh bool) (bool, string) {
	if !enabled || !canSnapshot {
		// canSnapshot=false 时不拍也**不拦**：服务型库没有库内快照这条语句，
		// 硬失败等于宣布 MySQL/PG 上永远不能升级。调用方对这种情况单独打 WARN。
		return false, ""
	}
	if fresh {
		// 全新库：AutoMigrate 建的是空结构，没有数据可保，
		// 拍一份空备份只会污染备份目录、让用户以为已经备过。
		return false, ""
	}
	if pending {
		return true, "有待执行的版本化迁移"
	}
	if !haveCurrent {
		// 读不到指纹又不是必须迁移：不拦启动，也不乱拍备份。
		return false, ""
	}
	if strings.TrimSpace(saved) == "" {
		return true, "首次纳入结构守卫，先建立基线快照"
	}
	if saved != current {
		return true, "库结构与上次启动记录不一致"
	}
	return false, ""
}

// snapshotBeforeMigrate 是件钩子 BeforeMigrate 的实现。
//
// 失败语义：**快照失败一律返回错误终止启动**（除非开关关掉）。
// 宁可服务不起来，也不要无回滚地改表——服务起不来用户可以马上发现并处理，
// 表改坏了多半是数据静默错位之后很久才发现。
func snapshotBeforeMigrate(db *gorm.DB, dataDir string) error {
	if db == nil {
		return nil
	}
	// 空库先短路：首装时连 system_configs / upgrade_records 都还没建，去查它们只会
	// 打出一条没有信息量的 WARN（实测每次首装都刷一行）。没数据就没必要保。
	if tables, err := database.CountUserTables(db); err == nil && tables == 0 {
		return nil
	}

	enabled := true
	if raw, err := sysconfig.GetConfig(db, ConfigMigrateBackup, 0); err == nil && raw != "" {
		enabled = raw == "true" || raw == "1"
	}
	pending, err := database.HasPendingUpgrades(db, version.Version, database.Upgrades)
	if err != nil {
		// 这里**不猜**：待执行清单读不出来（构建信息没版本号、库里有脏迁移记录、
		// 版本降档）时，RunUpgrades 紧接着就会给出权威错误并拒绝启动，此刻拍一份快照
		// 既救不了它，又会让 dev 构建每次启动都堆一个备份文件。所以只记一条日志，
		// 把判断交给结构指纹那一条腿继续守着。
		logger.Warn("无法确认是否有待执行迁移（%v），本次仅按库结构指纹判断是否备份", err)
	}
	current, fpErr := database.SchemaFingerprint(db)
	if fpErr != nil && !pending {
		logger.Warn("库结构指纹不可用（%v），本次跳过迁移前快照", fpErr)
		return nil
	}
	saved, _ := sysconfig.GetConfig(db, configSchemaFingerprint, 0)
	tables, countErr := database.CountUserTables(db)
	fresh := countErr == nil && tables == 0
	// 先问能力再谈备份：服务型库（MySQL/PG）没有"一条语句拍出库文件"的能力，
	// 迁移前自动快照在它上面**永远不可能成功**。这里选择放行 + 显式警告，
	// 而不是拒绝启动——否则换库承诺就变成"能跑但不能升级"。
	canSnapshot := dbdriver.Cap(db, func(c dbdriver.Caps) bool { return c.PhysicalSnapshot })
	if !canSnapshot && enabled && !fresh {
		logger.Warn("当前数据库不支持库内快照，改结构前不会自动备份；升级前请自行 pg_dump / mysqldump（cmd/dbmigrate 落地后自动接管）")
	}
	need, reason := guardDecision(enabled, pending, canSnapshot, saved, current, fpErr == nil, fresh)
	if !need {
		return nil
	}
	name, err := Create(db, dataDir)
	if err != nil {
		return errors.New("结构变更前备份失败，已拒绝继续迁移：" + err.Error())
	}
	if trimmed, pruneErr := Prune(dataDir, keepCount(db)); pruneErr != nil {
		logger.Warn("迁移前快照后的清理失败（不影响本次启动）：%v", pruneErr)
	} else if trimmed > 0 {
		logger.Info("迁移前快照已生成，并清理了 %d 个较旧的备份", trimmed)
	}
	logger.Warn("检测到%s，已先行备份：%s", reason, name)
	return nil
}

// recordSchemaFingerprint 是件钩子 AfterMigrate 的一部分：结构稳定之后把指纹写回去，
// 下次启动没有变化就不再拍快照。写失败只记日志——指纹只是判断依据，
// 多拍一次备份比启动失败好。
func recordSchemaFingerprint(db *gorm.DB) error {
	if db == nil {
		return nil
	}
	current, err := database.SchemaFingerprint(db)
	if err != nil {
		logger.Warn("记录库结构指纹失败（不影响使用）：%v", err)
		return nil
	}
	if saved, _ := sysconfig.GetConfig(db, configSchemaFingerprint, 0); saved == current {
		return nil
	}
	return sysconfig.UpdateConfig(db, configSchemaFingerprint, current, 0)
}
