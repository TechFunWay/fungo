// Package standard 是「标准全家桶」的一行开关：空白导入它，就得到家族应用
// 默认的完整装配（空间域、业务配置、家庭时间线、全局搜索、通知、备份、
// 自更新、匿名统计、权限模板）。
//
// 用法：
//
//	import (
//		_ "github.com/TechFunWay/appforge/preset/standard"
//		_ "github.com/TechFunWay/appforge/preset/standard"  // 一行拿到默认全套
//	)
//
// 不要全家桶怎么办：删掉这一行，改成只空白导入用得上的件，例如
//
//	_ "github.com/TechFunWay/appforge/core/backup"
//	_ "github.com/TechFunWay/appforge/core/search"
//
// 那么其余件既不会建表、也不会挂路由，更不会进二进制（Go 的按需发生在
// import 图，与仓库数量无关）。
//
// 临时关掉某个已装件（不改 import）：feature.Disable("stats", "update")。
// 这里额外负责一处装配组合：把「尽力解析当前空间」的中间件注入给全局搜索——
// core/search 按纪律不 import core/space（同层不互相依赖），跨件接线只能放在这里。
package standard
