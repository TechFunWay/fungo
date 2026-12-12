package backup

// feature.go：数据库备份与整目录数据包登记成可插拔件。
//
// 顺带接上此前一直是"集成点"的一句话：上次进程在换库换目录途中被强杀留下的现场，
// 必须在启动早期归位（回滚或收尾），否则应用会在半替换状态下继续写。

import (
	"github.com/TechFunWay/appforge/core/feature"
	"github.com/TechFunWay/appforge/core/logger"
)

func init() {
	feature.Register(feature.Feature{
		ID:   "backup",
		Name: "备份与数据包",
		AfterMigrate: func(ctx *feature.Context) error {
			// 各件声明的库表登记为"运行时提示表"：缺失只 WARN，不拦恢复。
			// 这里是唯一的接合点——件不 import core/backup（同层不互相依赖），
			// 只往 feature 注册表里报表名，由本件统一落地。
			for _, table := range feature.BundleTables() {
				RegisterBundleAdvisoryTable(table)
			}
			if recovered, err := RecoverInterruptedBundleRestore(ctx.DataDir); err != nil {
				logger.Error("上一次数据包恢复的现场收尾失败：%v", err)
			} else if recovered {
				logger.Warn("检测到上次数据包恢复被中断，已自动回滚到恢复前的状态")
			}
			return nil
		},
		Mount: func(ctx *feature.Context) {
			RegisterRoutes(ctx.Admin, ctx.DB, ctx.DataDir)
		},
		BundleTables: func() []string { return []string{"upgrade_records"} },
	})
}
