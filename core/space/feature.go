package space

// feature.go：空间域登记成可插拔件（需要空间语义的应用才 import）。

import (
	"github.com/TechFunWay/appforge/core/feature"
)

func init() {
	feature.Register(feature.Feature{
		ID:   "space",
		Name: "空间与成员",
		Mount: func(ctx *feature.Context) {
			// 建空间、成员管理，以及"当前空间"三件套。
			// 顺序有讲究：/spaces/current 是静态段、/spaces/:spaceId/... 是参数段，
			// 必须两组都注册；gin 1.7+ 支持同层混合。
			RegisterRoutes(ctx.Auth, ctx.DB)
			RegisterCurrentSpaceRoutes(ctx.Auth, ctx.DB)
		},
	})
}
