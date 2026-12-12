package authz

// feature.go：权限模板落库登记成可插拔件。
//
// 只在应用 import 本包时才建 authz_templates 表——只 import authz 用判定守卫的
// 应用不会凭空多一张表（opt-in 口径）。模板路由需要应用自己的能力矩阵，
// 所以这里只负责建表与启动回灌，路由仍由应用在 admin 组上调 RegisterRoutes*。

import (
	"github.com/TechFunWay/appforge/core/feature"
	"github.com/TechFunWay/appforge/core/logger"
)

func init() {
	feature.Register(feature.Feature{
		ID:     "authz",
		Name:   "权限模板",
		Models: RegisterModels,
		// AfterMigrate 刻意不把读失败当致命错误：表刚建是空的、老库也可能读失败，
		// 模板只是管理页的便利件，读不到就只用代码里登记的那些，判定链路不受影响。
		AfterMigrate: func(ctx *feature.Context) error {
			loaded, err := LoadTemplates(ctx.DB)
			if err != nil {
				logger.Warn("读取已保存的权限模板失败，本轮只用代码里登记的模板：%v", err)
				return nil
			}
			if loaded > 0 {
				logger.Info("已装载 %d 份权限模板", loaded)
			}
			return nil
		},
		BundleTables: func() []string { return []string{"authz_templates"} },
	})
}
