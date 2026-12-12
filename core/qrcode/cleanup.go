package qrcode

import (
	"sync"
	"time"

	"github.com/TechFunWay/appforge/core/apps"
	"github.com/TechFunWay/appforge/core/logger"
	"github.com/TechFunWay/appforge/core/scheduler"

	"gorm.io/gorm"
)

// scrubChunkSize 是收敛历史原文时的分批大小：一条 UPDATE 打全表会把写事务拖得很长
// （SQLite 只有一个写连接），按主键分批既能让出锁，也让中断只影响半批。
const scrubChunkSize = 500

var cleanupOnce sync.Once

// RegisterCleanup 把「按保留期收敛二维码统计」挂到底座调度器上，写法照 core/audit。
//
// 本包已经在 apps.App.Migrate 里自动接好了（core/server 在 scheduler.Start() 之前会调
// MigrateAll），所以应用只要空白导入 core/qrcode 就有保留期任务，不需要改任何别的包。
// 想在底座里显式接管（例如统一改调度时刻），在自己的装配代码里、
// scheduler.Start() 之前再调一次也可以：
//
//	qrcode.RegisterCleanup(db)
//
// 任务每天 03:35 跑一次、启动时补跑一次；sync.Once 保证重复调用只注册一个任务。
// 没有这个任务会怎样：写入侧仍然按开关收敛（默认不再新增原文），但升级前逐请求
// 留下的历史明文会一直躺在库里——保留期真正生效依赖这一行接线。
func RegisterCleanup(db *gorm.DB) {
	cleanupOnce.Do(func() {
		scheduler.Register(scheduler.Job{
			Name:       "qrcode-stat-cleanup",
			Daily:      "03:35",
			RunAtStart: true,
			Run:        func() { runCleanupJob(db) },
		})
	})
}

// runCleanupJob 是调度器真正执行的那一层：先查模块启停快照（设计 3.1——被停用的模块
// 不许在后台动数据），再跑一轮清理。单独抽出来是为了可测：RegisterCleanup 里的
// sync.Once 全进程只生效一次，测试没法靠重复注册换库。
func runCleanupJob(db *gorm.DB) {
	if apps.IsDisabled(moduleName) {
		return
	}
	Cleanup(db)
}

// Cleanup 跑一轮保留期收敛：先把不该再留的原文抹成空串，再删过期的统计行。
// 顺序有讲究：脱敏在前，万一后面的删行失败（锁超时、库只读），库里也已经没有
// 超期明文了；反过来就会留下「行还没删掉、原文继续躺着」的窗口。
// 导出给应用侧（管理页的「立即清理」按钮）与测试直接调用。
func Cleanup(db *gorm.DB) {
	if db == nil {
		return
	}
	policy := Policy(db)
	now := time.Now()

	if n, err := scrubPlaintext(db, policy, now); err != nil {
		logger.Error("qrcode: 收敛历史原文失败: %v", err)
	} else if n > 0 {
		logger.Info("qrcode: 已抹掉 %d 行二维码原文（统计行保留）", n)
	}

	if err := deleteExpired(db, policy, now); err != nil {
		logger.Error("qrcode: 删除过期统计失败: %v", err)
	}
}

// PurgePlaintext 无条件抹掉库里所有原文列（统计行本身保留），返回抹掉的行数。
//
// 与 Cleanup 的区别：Cleanup 按当前开关与保留期决定抹哪些；这个函数给
// 「合规要求立即清除」或「刚把开关关掉、不想等下一次每日任务」的场合显式调用。
// 它会改动存量数据，所以不在启动路径上自动跑，也不挂在任何接口上。
func PurgePlaintext(db *gorm.DB) (int64, error) {
	return scrubPlaintext(db, RetentionPolicy{RetainPlaintext: false}, time.Now())
}

// scrubPlaintext 按策略把不该再留的原文置空，返回抹掉的行数。包内实现；
// 外部要用的话走 Cleanup（按当前策略）或 PurgePlaintext（无条件抹干净）。
//
//   - 开关关闭（默认）：库里所有非空 content 一律抹掉。既收敛升级前逐请求写入的历史
//     明文，也兜住「管理员把开关从开切到关」之后剩下的那批——不留原文是默认口径。
//   - 开关开启：只抹掉超过 ContentRetentionDays 的行。原文必须有尽头，哪怕统计行本身
//     永久保留（StatRetentionDays = 0）。
//
// 只改 content 一列，指纹与字节数原样保留，统计不中断；日志只报条数，绝不打印内容。
func scrubPlaintext(db *gorm.DB, policy RetentionPolicy, now time.Time) (int64, error) {
	if db == nil {
		return 0, nil
	}
	var total int64
	var lastID uint
	for {
		q := db.Model(&QRCodeStat{}).Where("id > ? AND content <> ?", lastID, "")
		if policy.RetainPlaintext {
			q = q.Where("created_at < ?", now.AddDate(0, 0, -policy.ContentRetentionDays))
		}
		var ids []uint
		if err := q.Order("id").Limit(scrubChunkSize).Pluck("id", &ids).Error; err != nil {
			return total, err
		}
		if len(ids) == 0 {
			return total, nil
		}
		result := db.Model(&QRCodeStat{}).Where("id IN ?", ids).Update("content", "")
		if result.Error != nil {
			return total, result.Error
		}
		total += result.RowsAffected
		lastID = ids[len(ids)-1]
		if len(ids) < scrubChunkSize {
			return total, nil
		}
	}
}

// deleteExpired 按统计保留天数删除过期行。StatRetentionDays <= 0 表示永久保留统计行
// （与 log_retention_days 的 0 同口径）——此时上一步已经把原文抹干净，留下的只有
// 指纹 + 字节数 + 尺寸 + 时间，不再有敏感留存问题，原文列也不再膨胀。
func deleteExpired(db *gorm.DB, policy RetentionPolicy, now time.Time) error {
	if policy.StatRetentionDays <= 0 {
		return nil
	}
	cutoff := now.AddDate(0, 0, -policy.StatRetentionDays)
	result := db.Where("created_at < ?", cutoff).Delete(&QRCodeStat{})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected > 0 {
		logger.Info("qrcode: 已删除 %d 行超过 %d 天的二维码统计", result.RowsAffected, policy.StatRetentionDays)
	}
	return nil
}
