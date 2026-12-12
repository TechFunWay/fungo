package stats

// feature.go：匿名使用统计与赞赏计数登记成可插拔件。
//
// 家族口径（AGENTS）：上报只含设备级字段、可关；本件被 import 才会起心跳。
// 关掉整个件比关掉上报更彻底——不需要统计的应用应当连包都不 import。

import (
	"github.com/TechFunWay/appforge/core/feature"
	"github.com/TechFunWay/appforge/core/version"
)

func init() {
	feature.Register(feature.Feature{
		ID:   "stats",
		Name: "匿名使用统计",
		Mount: func(ctx *feature.Context) {
			RegisterRoutes(ctx.Auth, ctx.DB)
		},
		Run: func(ctx *feature.Context) {
			// 启动级退出也要初始化身份，否则赞赏端点会空名上报。
			OptOut(ctx.DisableStats)
			Init(version.AppName, version.Version, ctx.DeviceType, ctx.DataDir)
			if !ctx.DisableStats {
				StartWithDB(version.AppName, version.Version, ctx.DeviceType, ctx.DataDir, ctx.DB)
			}
		},
		Shutdown: func(*feature.Context) { Stop() },
	})
}
