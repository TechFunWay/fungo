package backup

// feature.go：数据库备份与整目录数据包登记成可插拔件。
//
// 顺带接上此前一直是"集成点"的一句话：上次进程在换库换目录途中被强杀留下的现场，
// 必须在启动早期归位（回滚或收尾），否则应用会在半替换状态下继续写。

import (
	"fmt"
	"strings"

	"github.com/TechFunWay/fungo/core/feature"
	"github.com/TechFunWay/fungo/core/logger"
)

func init() {
	feature.Register(feature.Feature{
		ID:   "backup",
		Name: "备份与数据包",
		// BeforeDatabase：开库前先把上次被强杀留下的换库现场归位（回滚或收尾）。
		// 必须早于 database.Open——否则空库会先建在目标路径上，连接随后指向
		// 被 rename 换掉的 inode，迁移与业务写入会写进已删除的文件。
		// 收尾失败按致命处理（宁可不起服务）。
		BeforeDatabase: func(ctx *feature.Context) error {
			if strings.TrimSpace(ctx.DataDir) == "" {
				return nil
			}
			recoveredSingle, err := RecoverInterruptedSingleRestore(ctx.DataDir)
			if err != nil {
				return fmt.Errorf("上一次单库恢复的现场收尾失败: %w", err)
			}
			recoveredBundle, err := RecoverInterruptedBundleRestore(ctx.DataDir)
			if err != nil {
				return fmt.Errorf("上一次数据包恢复的现场收尾失败: %w", err)
			}
			if recoveredSingle || recoveredBundle {
				logger.Warn("检测到上次恢复被中断，现场已自动归位（回滚到恢复前状态或清理已提交残留）")
			}
			return nil
		},
		// BeforeMigrate：结构要变之前先抢一份快照（判断与失败语义见 migrate_guard.go）。
		BeforeMigrate: func(ctx *feature.Context) error {
			// 迁移前快照也要落到用户选的备份目录。这里先把运行时依赖接上，
			// 否则本次快照会读不到 backup_dir 而落入默认目录（应用挂路由要等迁移之后）。
			dbRef, dataRef = ctx.DB, ctx.DataDir
			return snapshotBeforeMigrate(ctx.DB, ctx.DataDir)
		},
		AfterMigrate: func(ctx *feature.Context) error {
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
	})
}
