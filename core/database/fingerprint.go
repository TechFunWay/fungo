package database

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"gorm.io/gorm"
)

// SchemaFingerprint 返回当前库结构的稳定指纹（所有用户表的建表语句拼接后取 sha256）。
//
// 用途：底座启动时 AutoMigrate 会按模型悄悄改表（加列、建索引），这类变化不会登记到
// upgrade_records，光看"有没有待执行迁移"是发现不了的。备份守卫先用指纹判断
// "这次启动会不会动结构"，动就先拍快照（对应父仓库规范：升级前必须可回滚）。
//
// 稳定性口径：只取 type=table 且 name 非 sqlite_* 内部对象的 sql 列，排序后拼接；
// 不掺入行数、时间、AUTOINCREMENT 计数器，保证同一结构在任意时刻指纹一致。
//
// 失败语义：驱动不支持时返回明确错误（不是空指纹）——调用方要么跳过判断并记日志，
// 要么失败关闭，绝不许把"读不到"当成"没变化"。
func SchemaFingerprint(db *gorm.DB) (string, error) {
	if db == nil {
		return "", fmt.Errorf("database: 库句柄为空")
	}
	switch strings.ToLower(db.Dialector.Name()) {
	case "sqlite":
		return sqliteSchemaFingerprint(db)
	default:
		// MySQL / PostgreSQL 的元数据查询与 SQLite 完全不同，等 core/driver 落地后
		// 在这里加分支；现在宁可报"不支持"，也不要拿一个假指纹骗过备份守卫。
		return "", fmt.Errorf("database: 驱动 %q 暂不支持结构指纹", db.Dialector.Name())
	}
}

// sqliteSchemaQuery 取建表语句**与索引定义**。
//
// 为什么索引必须算进去：GORM AutoMigrate 最常见的改动就是给模型加个 index/uniqueIndex，
// 它不改表体、只多一条 type=index 的对象。只数表的话这类变化根本看不见，
// 迁移前快照就永远不会为它触发（本轮实测时发现的）。
// name NOT LIKE 'sqlite_%' 顺带排掉 sqlite_autoindex_*（它们跟着表定义走，不该单独算）。
const sqliteSchemaQuery = "SELECT name, COALESCE(sql, '') AS sql FROM sqlite_master " +
	"WHERE type IN ('table', 'index') AND name NOT LIKE 'sqlite_%' ORDER BY name"

func sqliteSchemaFingerprint(db *gorm.DB) (string, error) {
	var rows []struct {
		Name string
		SQL  string
	}
	// tbl_name 与 sql 一起取：建表语句里的名字可能与实际表名不同（RENAME 后常见），
	// 用 tbl_name 排序才能保证指纹稳定。
	if err := db.Raw(sqliteSchemaQuery).Scan(&rows).Error; err != nil {
		return "", err
	}
	parts := make([]string, 0, len(rows))
	for _, r := range rows {
		parts = append(parts, r.Name+" :: "+NormalizeDDL(r.SQL))
	}
	sort.Strings(parts)
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(sum[:]), nil
}

// normalizeDDL 把 DDL 里的空白折叠成单空格，避免同一条语句因为换行/缩进不同
// 产生两个指纹（GORM 与手写迁移语句的排版本来就不一致）。
func NormalizeDDL(sql string) string {
	return strings.Join(strings.Fields(sql), " ")
}

// CountUserTables 数一下库里有多少用户表（排除 sqlite_* 内部对象）。
//
// 用途：区分「全新库首次启动」与「有数据的库要改结构」——前者没东西可保，
// 不该在数据目录里留下一个空备份文件；后者才是备份守卫要出手的场合。
//
// 失败语义：db 为空或驱动不支持时返回错误，调用方必须当"不知道"处理，
// 不能把错误当成 0 张表跳过备份。
func CountUserTables(db *gorm.DB) (int, error) {
	if db == nil {
		return 0, fmt.Errorf("database: 库句柄为空")
	}
	if strings.ToLower(db.Dialector.Name()) != "sqlite" {
		return 0, fmt.Errorf("database: 驱动 %q 暂不支持表计数", db.Dialector.Name())
	}
	var count int
	if err := db.Raw("SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'").Scan(&count).Error; err != nil {
		return 0, err
	}
	return count, nil
}
