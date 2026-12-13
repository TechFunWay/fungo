package space

import "github.com/TechFunWay/fungo/core/model"

// 本件全部库表的元数据声明（core/model 注册表，2026-12-12 收口）。
// 固定表名在 init 登记：件被导入即出现在迁移计划与 /api/tables，
// 未导入的应用连声明都不存在——与按需装配同一原则。档位一律提示：
// 老备份包缺失只 WARN 不拦恢复。

func init() {
	model.Register(model.Spec{Table: "spaces", Owner: "space", Bundle: model.BundleAdvisory, Comment: "空间/组织"})
	model.Register(model.Spec{Table: "space_members", Owner: "space", Bundle: model.BundleAdvisory, Comment: "空间/组织成员"})
	model.Register(model.Spec{Table: "space_departments", Owner: "space", Bundle: model.BundleAdvisory, Comment: "组织部门"})
	model.Register(model.Spec{Table: "space_positions", Owner: "space", Bundle: model.BundleAdvisory, Comment: "组织岗位"})
}
