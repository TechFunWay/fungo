// Package drvpostgres 是 PostgreSQL 驱动实现（按需空白导入才参与链接）。
//
// 用法：
//
//	import _ "github.com/TechFunWay/appforge/core/dbdriver/drvpostgres"
//	<应用> -db-driver postgres -db-dsn "host=127.0.0.1 port=5432 user=app password=... dbname=app sslmode=disable"
//
// 与 SQLite 的三处实质差别（改代码前先看这里）：
//  1. 没有"库文件"：整目录数据包与单库文件恢复不适用（core/backup 的 DatabaseFile 闸会挡）。
//  2. 字符串比较**大小写敏感**：用户名的唯一性与登录查重在 PG 上和 SQLite/MySQL 不同，
//     底座按 core/codes 之上的账号件统一在写入前规范化（见记忆 data-migration-safety）。
//  3. 中文全文检索需要扩展：fts5 是 SQLite 的东西，PG 要 zhparser / pg_trgm，
//     所以 FulltextCJK 这里报 false，core/search 会退回 LIKE 打分并在响应里标 degraded。
package drvpostgres

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/TechFunWay/appforge/core/dbdriver"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// DriverName 与 -db-driver 的取值一致。
const DriverName = "postgres"

type driver struct{}

func init() { dbdriver.Register(driver{}) }

func (driver) Name() string { return DriverName }

func (driver) Caps() dbdriver.Caps {
	return dbdriver.Caps{
		// pg 的快照要用 pg_dump 外部命令（cmd/dbmigrate 的事），库内一条语句拍不出来。
		PhysicalSnapshot:     false,
		DatabaseFile:         false,
		CheckpointBeforeSwap: false,
		SchemaFingerprint:    true,
		CountTables:          true,
		FulltextCJK:          false,
		AdvisoryLock:         true,
		MultiWriter:          true,
		StringEquality:       "binary",
	}
}

// Open 连 PG。DSN 必须显式给出：本驱动不接受"用文件路径拼一个连接串"这种猜法，
// 猜错等于连到别的库去写数据。
func (driver) Open(o dbdriver.Options) (*gorm.DB, error) {
	if strings.TrimSpace(o.DSN) == "" {
		return nil, fmt.Errorf("postgres: 必须用 -db-dsn 给出连接串（host=... user=... dbname=...）")
	}
	// pgx 默认把查询计划缓存到连接上；底座 AutoMigrate 的 DDL 一加列，
	// 同连接里旧的 prepared plan 就失效，下一次查询直接报
	// 「cached plan must not change result type」（本轮 19:22 真机实测复现）。
	// describe_exec（每次 DESCRIBE 再执行，不跨 DDL 缓存计划）是 pgx 对 DDL 混合负载
	// 的建议取值。用户显式给了该参数时尊重原值，不覆盖。
	if !strings.Contains(strings.ToLower(o.DSN), "default_query_exec_mode") {
		o.DSN += " default_query_exec_mode=describe_exec"
	}
	db, err := gorm.Open(postgres.Open(o.DSN), dbdriver.GormConfig())
	if err != nil {
		return nil, err
	}
	maxOpen := o.MaxOpen
	if maxOpen <= 0 {
		maxOpen = 10
	}
	return db, dbdriver.SetPool(db, maxOpen, maxOpen)
}

// Snapshot / Checkpoint：PG 没有"把库拍成一个文件"的库内语句，明确返回不支持，
// 让调用方去走逻辑导出，而不是产出一个看起来成功的空快照。
func (driver) Snapshot(*gorm.DB, string) error {
	return fmt.Errorf("%w：PostgreSQL 请用逻辑导出（pg_dump / cmd/dbmigrate）", dbdriver.ErrUnsupported)
}

func (driver) Checkpoint(*gorm.DB) error {
	return fmt.Errorf("%w：PostgreSQL 无需检查点（库不是文件）", dbdriver.ErrUnsupported)
}

// Fingerprint 取表与列的定义 + 索引定义。
//
// PG 的 information_schema 里没有原始 DDL，所以用"表名/列名/类型/可空/默认值"与
// pg_indexes.indexdef 拼一份等价的结构描述：加列、改类型、加索引都会变，排版不会。
const fingerprintColumns = "SELECT table_name AS tname, ordinal_position AS pos, column_name AS cname, data_type AS dtype, is_nullable AS nullable, COALESCE(column_default, '') AS cdefault FROM information_schema.columns WHERE table_schema = current_schema() ORDER BY table_name, ordinal_position"

const fingerprintIndexes = "SELECT indexname AS iname, COALESCE(indexdef, '') AS idef FROM pg_indexes WHERE schemaname = current_schema() ORDER BY indexname"

func (driver) Fingerprint(db *gorm.DB) (string, error) {
	if db == nil {
		return "", fmt.Errorf("postgres: 库句柄为空")
	}
	var parts []string
	var rows []struct {
		Tname    string
		Pos      int
		Cname    string
		Dtype    string
		Nullable string
		Cdefault string
	}
	if err := db.Raw(fingerprintColumns).Scan(&rows).Error; err != nil {
		return "", err
	}
	for _, r := range rows {
		parts = append(parts, fmt.Sprintf("C %s.%d %s %s null=%s default=%s", r.Tname, r.Pos, r.Cname, r.Dtype, r.Nullable, r.Cdefault))
	}
	var indexes []struct {
		Iname string
		Idef  string
	}
	if err := db.Raw(fingerprintIndexes).Scan(&indexes).Error; err != nil {
		return "", err
	}
	for _, r := range indexes {
		parts = append(parts, "I "+r.Iname+" :: "+strings.Join(strings.Fields(r.Idef), " "))
	}
	sort.Strings(parts)
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(sum[:]), nil
}

func (driver) CountTables(db *gorm.DB) (int, error) {
	if db == nil {
		return 0, fmt.Errorf("postgres: 库句柄为空")
	}
	var count int
	err := db.Raw("SELECT count(*) FROM information_schema.tables WHERE table_schema = current_schema() AND table_type = 'BASE TABLE'").Scan(&count).Error
	return count, err
}

// Columns 用 information_schema 取列并映射逻辑类型。
//
// serial 有两种形态：column_default 里的 nextval（bigserial），以及 identity 列
// 迁移后必须 setval 重置序列，dbmigrate 依赖这个标记。
func (driver) Columns(sqlDB *sql.DB, table string) ([]dbdriver.Column, error) {
	rows, err := sqlDB.Query("SELECT column_name, data_type, is_nullable, COALESCE(column_default, ''), is_identity FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = $1 ORDER BY ordinal_position", table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []dbdriver.Column
	for rows.Next() {
		var name, dtype, nullable, def, identity string
		if err := rows.Scan(&name, &dtype, &nullable, &def, &identity); err != nil {
			return nil, err
		}
		logical := pgLogicalType(dtype)
		// serial（默认值 nextval）与 identity（GENERATED ... AS IDENTITY）都要标成 serial：
		// GORM 新版在 PG 上建的是 identity 列，只认 nextval 会漏掉整个序列重置（真机撞号实测）。
		if logical == "integer" && (strings.Contains(def, "nextval(") || strings.EqualFold(identity, "YES")) {
			logical = "serial"
		}
		out = append(out, dbdriver.Column{Name: name, Type: logical, Nullable: nullable == "YES"})
	}
	return out, rows.Err()
}

func pgLogicalType(dtype string) string {
	switch strings.ToLower(dtype) {
	case "boolean":
		return "bool"
	case "smallint", "integer", "bigint":
		return "integer"
	case "real", "double precision":
		return "real"
	case "numeric":
		return "numeric"
	case "character varying", "character", "text", "name":
		return "text"
	case "timestamp without time zone", "timestamp with time zone", "date", "time without time zone":
		return "datetime"
	case "bytea":
		return "bytes"
	case "json", "jsonb":
		return "json"
	case "uuid":
		return "uuid"
	default:
		return "other"
	}
}

func (driver) AllTables(sqlDB *sql.DB) ([]string, error) {
	rows, err := sqlDB.Query("SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema() AND table_type = 'BASE TABLE' ORDER BY table_name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}
