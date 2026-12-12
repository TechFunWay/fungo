package search

// feature.go：全局搜索登记成可插拔件。
//
// 空间上下文靠注入，不由本包 import core/space（同层不互相依赖，见 doc.go 与
// layering_test.go）：装配层（core/preset/standard）用 SetSpaceMiddleware 把
// "尽力解析当前空间"的中间件递进来；没注入时 SpaceID=0，带空间语义的源返回空，
// 是失败关闭而不是越权。

import (
	"github.com/TechFunWay/appforge/core/feature"
)

func init() {
	feature.Register(feature.Feature{
		ID:   "search",
		Name: "全局搜索",
		Mount: func(ctx *feature.Context) {
			RegisterRoutes(ctx.Auth, ctx.DB)
		},
	})
}
