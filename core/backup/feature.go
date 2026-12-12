package backup

// feature.go：数据库备份与整目录数据包登记成可插拔件。
//
// 顺带接上此前一直是"集成点"的一句话：上次进程在换库换目录途中被强杀留下的现场，
// 必须在启动早期归位（回滚或收尾），否则应用会在半替换状态下继续写。

import (
	"fmt"

	"github.com/TechFunWay/appforge/core/feature"
	"github.com/TechFunWay/appforge/core/logger"
)

func init() {
	feature.Register(feature.Feature{
		ID:   "backup",
		Name: "备份与数据包",
		// BeforeMigrate：结构要变之前先抢一份快照（判断与失败语义见 migrate_guard.go）。
		BeforeMigrate: func(ctx *feature.Context) error {
			// 先归位：上一次进程若在"换库换目录"途中被强杀，此刻库是半替换状态。
			// 必须回滚到已知好的状态之后再拍快照、再改表。本包文档一直要求这一步跑在
			// AutoMigrate 之前，此前只挂在 AfterMigrate 上是错的：半替换状态下会先跑一遍
			// 迁移，结构指纹也会被记成坏结构。收尾失败按致命处理（宁可不起服务）。
			recovered, err := RecoverInterruptedBundleRestore(ctx.DataDir)
			if err != nil {
				return fmt.Errorf("上一次数据包恢复的现场收尾失败: %w", err)
			}
			if recovered {
				logger.Warn("检测到上次数据包恢复被中断，已自动回滚到恢复前的状态")
			}
			return snapshotBeforeMigrate(ctx.DB, ctx.DataDir)
		},
		AfterMigrate: func(ctx *feature.Context) error {
			// 各件声明的库表登记为"运行时提示表"：缺失只 WARN，不拦恢复。
			// 这里是唯一的接合点——件不 import core/backup（同层不互相依赖），
			// 只往 feature 注册表里报表名，由本件统一落地。
			for _, table := range feature.BundleTables() {
				RegisterBundleAdvisoryTable(table)
			}
			// 结构已经落定，把库结构指纹写回去：下次启动没有变化时守卫就不再拍快照。
			// 这一行漏掉的话，守卫会因为"读不到上次指纹"每次启动都拍一份，把备份目录堆满。
			if err := recordSchemaFingerprint(ctx.DB); err != nil {
				logger.Warn("记录库结构指纹失败（不影响启动）：%v", err)
			}
			return nil
		},
		Mount: func(ctx *feature.Context) {
			RegisterRoutes(ctx.Admin, ctx.DB, ctx.DataDir)
		},
		BundleTables: func() []string { return []string{"upgrade_records"} },
	})
}
