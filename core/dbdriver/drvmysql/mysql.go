// Package drvmysql 是 MySQL / MariaDB 驱动实现（按需空白导入才参与链接）。
//
// 用法：
//
//	import _ "github.com/TechFunWay/appforge/core/dbdriver/drvmysql"
//	<应用> -db-driver mysql -db-dsn "app:pass@tcp(127.0.0.1:3306)/app?charset=utf8mb4&parseTime=True&loc=Local"
//
// 与 SQLite 的三处实质差别（改代码前先看这里）：
//  1. 没有"库文件"：整目录数据包与单库文件恢复不适用（core/backup 的 DatabaseFile 闸会挡）。
//  2. **字符串比较默认大小写不敏感**（utf8mb4_0900_ai_ci / *_general_ci）：
//     "Alice" 与 "alice" 在 MySQL 里算同一个用户名，在 SQLite/PG 里不算。
//     这条差异会让注册、登录、按 key 查重在三家行为不同，所以账号件必须显式规范化输入
//     （底座写入口径见 core/codes 与记忆 data-migration-safety.md）。
//  3. 中文全文检索要 ngram 解析器（默认 2 个字符一个词，且要 min 2），不装就是英文分词，
//     中文搜不到——所以 FulltextCJK 这里报 false，core/search 会退回 LIKE 打分。
package drvmysql

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/TechFunWay/appforge/core/dbdriver"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

// DriverName 与 -db-driver 的取值一致。
const DriverName = "mysql"

type driver struct{}

func init() { dbdriver.Register(driver{}) }

func (driver) Name() string { return DriverName }

func (driver) Caps() dbdriver.Caps {
	return dbdriver.Caps{
		PhysicalSnapshot:     false,
		DatabaseFile:         false,
		CheckpointBeforeSwap: false,
		SchemaFingerprint:    true,
		CountTables:          true,
		FulltextCJK:          false,
		AdvisoryLock:         true,
		MultiWriter:          true,
		StringEquality:       "ci",
	}
}

// Open 连 MySQL。DSN 必须显式给出；另外提醒一句 charset 与 parseTime：
// 没有 charset=utf8mb4 中文会变问号，没有 parseTime=True 时间列会读成 []byte。
// 这两项由应用侧 DSN 负责，本驱动不偷偷改写（改了会让人以为 DSN 就是实际生效的那份）。
func (driver) Open(o dbdriver.Options) (*gorm.DB, error) {
	if strings.TrimSpace(o.DSN) == "" {
		return nil, fmt.Errorf("mysql: 必须用 -db-dsn 给出连接串（user:pass@tcp(host:port)/db?charset=utf8mb4&parseTime=True）")
	}
	if !strings.Contains(strings.ToLower(o.DSN), "charset=utf8mb4") {
		return nil, fmt.Errorf("mysql: DSN 缺少 charset=utf8mb4，中文与 emoji 会写坏；请补上再启动")
	}
	db, err := gorm.Open(mysql.Open(o.DSN), dbdriver.GormConfig())
	if err != nil {
		return nil, err
	}
	maxOpen := o.MaxOpen
	if maxOpen <= 0 {
		maxOpen = 10
	}
	return db, dbdriver.SetPool(db, maxOpen, maxOpen)
}

func (driver) Snapshot(*gorm.DB, string) error {
	return fmt.Errorf("%w：MySQL 请用逻辑导出（mysqldump / cmd/dbmigrate）", dbdriver.ErrUnsupported)
}

func (driver) Checkpoint(*gorm.DB) error {
	return fmt.Errorf("%w：MySQL 无需检查点（库不是文件）", dbdriver.ErrUnsupported)
}

// fingerprintColumns 取表/列/类型/可空/默认值。
//
// MySQL 的 SHOW CREATE TABLE 是**每张表一条**、且包含大量会随版本漂移的装饰文本
// （ROW_FORMAT、AUTO_INCREMENT=42 这类运行期数字），拿来算指纹每次启动都不一样。
// information_schema 的列描述才是稳定可比的，所以这里按列拼。
const fingerprintColumns = "SELECT TABLE_NAME AS tname, ORDINAL_POSITION AS pos, COLUMN_NAME AS cname, DATA_TYPE AS dtype, IS_NULLABLE AS nullable, COALESCE(COLUMN_DEFAULT, '') AS cdefault FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() ORDER BY TABLE_NAME, ORDINAL_POSITION"

const fingerprintIndexes = "SELECT TABLE_NAME AS tname, INDEX_NAME AS iname, SEQ_IN_INDEX AS seq, COLUMN_NAME AS cname, NON_UNIQUE AS unq FROM information_schema.STATISTICS WHERE TABLE_SCHEMA = DATABASE() ORDER BY TABLE_NAME, INDEX_NAME, SEQ_IN_INDEX"

func (driver) Fingerprint(db *gorm.DB) (string, error) {
	if db == nil {
		return "", fmt.Errorf("mysql: 库句柄为空")
	}
	var parts []string
	var cols []struct {
		Tname    string
		Pos      int
		Cname    string
		Dtype    string
		Nullable string
		Cdefault string
	}
	if err := db.Raw(fingerprintColumns).Scan(&cols).Error; err != nil {
		return "", err
	}
	for _, r := range cols {
		parts = append(parts, fmt.Sprintf("C %s.%d %s %s null=%s default=%s", r.Tname, r.Pos, r.Cname, r.Dtype, r.Nullable, r.Cdefault))
	}
	var idx []struct {
		Tname string
		Iname string
		Seq   int
		Cname string
		Unq   string
	}
	if err := db.Raw(fingerprintIndexes).Scan(&idx).Error; err != nil {
		return "", err
	}
	for _, r := range idx {
		parts = append(parts, fmt.Sprintf("I %s %s %d %s unq=%s", r.Tname, r.Iname, r.Seq, r.Cname, r.Unq))
	}
	sort.Strings(parts)
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(sum[:]), nil
}

func (driver) CountTables(db *gorm.DB) (int, error) {
	if db == nil {
		return 0, fmt.Errorf("mysql: 库句柄为空")
	}
	var count int
	err := db.Raw("SELECT count(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE() AND TABLE_TYPE = 'BASE TABLE'").Scan(&count).Error
	return count, err
}

// Columns 用 information_schema 取列并映射逻辑类型。
//
// extra 里的 auto_increment 标成 serial，与 pg 驱动同一逻辑类型词，
// 迁移引擎据此在拷完后把计数器顶到 max+1。
func (driver) Columns(sqlDB *sql.DB, table string) ([]dbdriver.Column, error) {
	rows, err := sqlDB.Query("SELECT COLUMN_NAME, DATA_TYPE, IS_NULLABLE, COALESCE(EXTRA, '') FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ? ORDER BY ORDINAL_POSITION", table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []dbdriver.Column
	for rows.Next() {
		var name, dtype, nullable, extra string
		if err := rows.Scan(&name, &dtype, &nullable, &extra); err != nil {
			return nil, err
		}
		logical := mysqlLogicalType(dtype)
		if strings.Contains(strings.ToLower(extra), "auto_increment") {
			logical = "serial"
		}
		out = append(out, dbdriver.Column{Name: name, Type: logical, Nullable: strings.EqualFold(nullable, "YES")})
	}
	return out, rows.Err()
}

func mysqlLogicalType(dtype string) string {
	switch strings.ToLower(dtype) {
	case "tinyint", "smallint", "mediumint", "int", "bigint":
		return "integer"
	case "decimal":
		return "numeric"
	case "float", "double":
		return "real"
	case "char", "varchar":
		return "text"
	case "enum", "set":
		return "text"
	case "binary", "varbinary", "tinyblob", "blob", "mediumblob", "longblob":
		return "bytes"
	case "tinytext", "text", "mediumtext", "longtext":
		return "text"
	case "date":
		return "date"
	case "datetime", "timestamp":
		return "datetime"
	case "json":
		return "json"
	default:
		return "other"
	}
}

// bool 在 MySQL 是 tinyint(1)：按 DATA_TYPE=tinyint 归 integer，
// 值转换层会结合目标列再判（见 core/migrate 的 convert 逻辑）。

func (driver) AllTables(sqlDB *sql.DB) ([]string, error) {
	rows, err := sqlDB.Query("SELECT TABLE_NAME FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE() AND TABLE_TYPE = 'BASE TABLE' ORDER BY TABLE_NAME")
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
