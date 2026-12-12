package businessconfig

// feature.go：把业务配置登记成可插拔件（空白 import 本包即装配）。
// 之前这些动作写死在 core/server 里，导致"只想用备份"的应用也被迫背上业务配置表。

import (
	"github.com/TechFunWay/appforge/core/feature"
	"github.com/TechFunWay/appforge/core/model"

	"gorm.io/gorm"
)

func init() {
	feature.Register(feature.Feature{
		ID:     "businessconfig",
		Name:   "业务配置",
		Models: RegisterModels,
		AfterMigrate: func(ctx *feature.Context) error {
			// 表名带应用前缀、身份 Configure 之后才定，所以声明放在迁移时机而不是 init。
			model.Register(model.Spec{Table: TableName(), Owner: "businessconfig", Bundle: model.BundleAdvisory,
				Comment: "业务配置键值"})
			return Migrate(ctx.DB)
		},
		Mount: func(ctx *feature.Context) {
			// GET 给登录用户读渲染元数据，PUT 只给管理员改值（键与类型不可改）。
			RegisterRoutes(ctx.Auth, ctx.Admin, ctx.DB)
		},
		// 本件表要进数据包的"运行时提示表"：缺了只 WARN、不拦恢复（老包没这张表很正常）。

	})
}

// 编译期确保 Migrate 的签名没漂移。
var _ = func() error { var db *gorm.DB; return Migrate(db) }
