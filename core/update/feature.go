package update

// feature.go：版本检查与应用自更新登记成可插拔件。
// 记录表、6 小时检查任务与两个配置项仍由包自己的 init() 注册（那是包级事实）；
// 这里只把"要不要挂管理面、要不要结算上次更新"变成可插拔的决定。

import (
	"github.com/TechFunWay/fungo/core/feature"
	"github.com/TechFunWay/fungo/core/logger"
)

func init() {
	feature.Register(feature.Feature{
		ID:   "update",
		Name: "版本检查与自更新",
		AfterMigrate: func(ctx *feature.Context) error {
			// 结算上一次自更新结果（有 pending 标记才动作）：版本一致记完成，否则记失败。
			SettlePendingUpdate(ctx.DB, ctx.DataDir)
			return nil
		},
		Mount: func(ctx *feature.Context) {
			RegisterRoutesWithLookup(ctx.Auth, configLookup(ctx.DB)) // 升级提示条（登录即可）
			RegisterAdminRoutes(ctx.Admin, ctx.DB, ctx.DataDir)      // 检查 / 预检 / 应用 / 记录
			logger.Info("自更新已装配：仅飞牛形态会定时自动应用（docker 用镜像更新）")
		},
	})
}
