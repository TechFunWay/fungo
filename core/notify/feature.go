package notify

// feature.go：通知中心登记成可插拔件。

import (
	"github.com/TechFunWay/appforge/core/feature"
)

func init() {
	feature.Register(feature.Feature{
		ID:   "notify",
		Name: "通知中心",
		Mount: func(ctx *feature.Context) {
			RegisterRoutes(ctx.Auth, ctx.Admin, ctx.DB)
		},
	})
}
