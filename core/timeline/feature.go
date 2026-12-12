package timeline

// feature.go：家庭时间线登记成可插拔件。

import (
	"github.com/TechFunWay/appforge/core/eventbus"
	"github.com/TechFunWay/appforge/core/feature"
	"github.com/TechFunWay/appforge/core/model"
)

func init() {
	// 时间线表进注册表提示档：旧包缺失只 WARN（时间线是 M2+ 新增件）。
	model.Register(model.Spec{Table: "timeline_events", Owner: "timeline", Bundle: model.BundleAdvisory,
		Comment: "跨模块事件镜像"})
	feature.Register(feature.Feature{
		ID:    "timeline",
		Name:  "家庭时间线",
		Needs: []string{"space"},
		Mount: func(ctx *feature.Context) {
			RegisterRoutes(ctx.Auth, ctx.DB)
		},
		// Run：镜像底座默认事件总线 + 挂保留期清理。都必须在 scheduler.Start 之前
		// 注册完任务，所以由装配件在启动序里调用（而不是包 init() 里抢跑）。
		Run: func(ctx *feature.Context) {
			Install(ctx.DB, eventbus.Default)
			RegisterCleanup(ctx.DB)
		},
	})
}
