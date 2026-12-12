// cleanup.go 按保留天数收敛时间线，写法照 core/audit 的 RegisterCleanup 模式。
package timeline

import (
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/TechFunWay/appforge/core/logger"
	"github.com/TechFunWay/appforge/core/scheduler"
	"github.com/TechFunWay/appforge/core/sysconfig"

	"gorm.io/gorm"
)

var cleanupOnce sync.Once

// RegisterCleanup 把「按保留天数删除过期时间线行」挂到底座调度器。
//
// 调用时机：应用装配处、scheduler.Start() 之前调一次（照 core/audit 在 core/server
// 里的挂法）。sync.Once 保证重复调用只注册一个任务。两种等价挂法：
//
//	// 方式 A（推荐，零侵入）：应用把自己的 apps.App.Migrate 里调一行——
//	//   timeline.RegisterCleanup(db)
//	// 方式 B：在 core/server 与 audit.RegisterCleanup(db) 并排处接一行。
//
// 失败语义：注册本身不会失败；任务执行时读不到配置或库故障只记日志，
// 不影响其他任务。timeline_retention_days=0 表示永久保留（与 log_retention_days
// 同口径）；配置值非法按注册默认（90 天）处理并记 WARN。
func RegisterCleanup(db *gorm.DB) {
	cleanupOnce.Do(func() {
		scheduler.Register(scheduler.Job{
			Name:       "timeline-cleanup",
			Daily:      "03:45", // 与 audit(03:15) / qrcode(03:35) 错开，削平夜间写峰
			RunAtStart: true,
			Run:        func() { cleanup(db) },
		})
	})
}

// cleanup 跑一轮保留期收敛。单独抽出来（且 RegisterCleanup 里不直接绑它）
// 是为了可测：sync.Once 全进程只生效一次，测试没法靠重复注册换库。
// 清理不看 timeline_enabled：开关关的是新留痕的产生，已有的历史行照样按保留期收——
// 「关了就永远不清」会让停用变成变相永久留存。
func cleanup(db *gorm.DB) {
	if db == nil {
		return
	}
	raw, err := sysconfig.GetConfig(db, ConfigRetentionDays, 0)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// 配置行还没落库（首次启动前）：按注册默认值收敛。
			raw = ""
		} else {
			logger.Error("timeline: 读保留天数失败: %v", err)
			return
		}
	}
	days, err := strconv.Atoi(raw)
	if err != nil || days < 0 {
		if raw != "" {
			logger.Warn("timeline: 保留天数配置 %q 不是合法天数，按 %d 处理", raw, DefaultRetentionDays)
		}
		days = DefaultRetentionDays
	}
	if days == 0 {
		return // 永久保留
	}
	// cutoff 用 UTC：occurred_at 列里存的是 UTC RFC3339 文本，同偏移量下
	// 字典序才等于时间序（同写入侧口径，见 TimelineEvent.OccurredAt 注释）。
	cutoff := time.Now().UTC().AddDate(0, 0, -days)
	res := db.Where("occurred_at < ?", cutoff).Delete(&TimelineEvent{})
	if res.Error != nil {
		logger.Error("timeline: 清理过期条目失败: %v", res.Error)
		return
	}
	if res.RowsAffected > 0 {
		logger.Info("timeline: 已删除 %d 行超过 %d 天的时间线", res.RowsAffected, days)
	}
}
