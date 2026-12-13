package space

// feature.go：空间域登记成可插拔件（需要空间语义的应用才 import）。

import (
	"github.com/TechFunWay/fungo/core/feature"
)

func init() {
	feature.Register(feature.Feature{
		ID:   "space",
		Name: "组织与成员",
		// 旧数据可能一个空间里有多个管理员；启动迁移后统一成「每组织唯一管理员」。
		AfterMigrate: func(ctx *feature.Context) error {
			return NormalizeOrgAdmins(ctx.DB)
		},
		Mount: func(ctx *feature.Context) {
			// 建空间/组织、成员管理，以及"当前空间"三件套。
			// 顺序有讲究：/spaces/current 是静态段、/spaces/:spaceId/... 是参数段，
			// 必须两组都注册；gin 1.7+ 支持同层混合。
			RegisterRoutes(ctx.Auth, ctx.DB)
			RegisterCurrentSpaceRoutes(ctx.Auth, ctx.DB)
			// 组织模式的管理面（部门、岗位、成员授权、多组织开关）。
			RegisterOrgRoutes(ctx.Auth, ctx.Admin, ctx.DB)
		},
	})
}
