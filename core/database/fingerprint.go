package database

// fingerprint.go：库结构指纹与表计数，转发给 core/dbdriver。
//
// 为什么要这两个能力：
// ① AutoMigrate 会按模型悄悄加列建索引，这类变化不进 upgrade_records，光看
//    "有没有待执行迁移"发现不了；备份守卫靠指纹对比才知道"这次启动会动结构"。
// ② 空库首装与有库升级要分开对待——前者没东西可保，不该在数据目录里留一个空备份。
//
// 具体 SQL 在各驱动实现里（SQLite 读 sqlite_master，MySQL/PG 读 information_schema），
// 本包不出现任何方言字面量——internal/corecheck 有门禁钉着。

import (
	"github.com/TechFunWay/appforge/core/dbdriver"

	"gorm.io/gorm"
)

// SchemaFingerprint 返回当前库结构的稳定指纹（表与索引定义归一化后 sha256）。
//
// 稳定性口径：同一结构在任意时刻取值一致；任何加列、改类型、加索引都会变。
//
// 失败语义：驱动不支持或句柄为空返回错误——调用方要么跳过判断并记日志，要么失败关闭，
// 绝不许把"读不到"当成"没变化"（那样守卫就永远不触发）。
func SchemaFingerprint(db *gorm.DB) (string, error) {
	return dbdriver.Fingerprint(db)
}

// CountUserTables 数用户表数量（排除内部对象）。错误必须与"0 张表"区分开：
// 把错误当 0 会跳过迁移前备份。
func CountUserTables(db *gorm.DB) (int, error) {
	return dbdriver.CountTables(db)
}
