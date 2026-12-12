// Package dbswitch 是「换库能力」的一行开关：空白导入它就为本应用装配
// 跨库迁移引擎（core/migrate 管理端点）并链接 MySQL / PostgreSQL 驱动。
//
//	import _ "github.com/TechFunWay/appforge/preset/dbswitch"
//
// 与 preset/standard 的关系：standard 管「装哪些件」，dbswitch 管「能不能换库」，
// 两者正交。不想让产物背上两个服务型驱动的应用不要导本包——迁移目标驱动
// 没链接时，管理端点会明确报「本构建未包含该驱动」（ErrNotRegistered），不会静默。
package dbswitch

import (
	// 迁移件：Mount 后 admin 组出现 /api/admin/migrate/{drivers,plan,run}。
	_ "github.com/TechFunWay/appforge/core/migrate"

	// 服务型驱动：界面/命令行迁移的目标端至少是其中之一。
	_ "github.com/TechFunWay/appforge/core/dbdriver/drvmysql"
	_ "github.com/TechFunWay/appforge/core/dbdriver/drvpostgres"
)
