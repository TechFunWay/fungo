// Package drvsqlite 是 SQLite 驱动实现（底座的默认驱动，永远被内置）。
//
// 这里集中了所有 SQLite 专有语句：PRAGMA、VACUUM INTO、wal_checkpoint、sqlite_master。
// internal/corecheck 有条门禁：这些字面量只许出现在 core/dbdriver/ 下——
// 散到业务件里就等于把库绑死（本轮之前正是这样）。
package drvsqlite

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/TechFunWay/fungo/core/dbdriver"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// DriverName 是登记名，与启动参数 -db-driver 的取值一致。
const DriverName = "sqlite"

type driver struct{}

func init() { dbdriver.Register(driver{}) }

func (driver) Name() string { return DriverName }

// Caps：SQLite 是文件库，能整文件替换、能一条语句拍一致性快照，但只有单写能力，
// 中文全文检索要带 FTS5 构建标签才成立（所以 FulltextCJK 这里报 false，
// 由 core/search 自己按构建标签判断——宁可让搜索侧少开一条路，也不要底座谎报能力）。
func (driver) Caps() dbdriver.Caps {
	return dbdriver.Caps{
		PhysicalSnapshot:     true,
		DatabaseFile:         true,
		CheckpointBeforeSwap: true,
		SchemaFingerprint:    true,
		CountTables:          true,
		FulltextCJK:          false,
		AdvisoryLock:         false,
		MultiWriter:          false,
		StringEquality:       "ascii-ci",
	}
}

// Open 打开（或创建）文件库。
//
// PRAGMA 必须写进 DSN 而不是连上之后再 Exec：gorm.io/driver/sqlite 底层是
// mattn/go-sqlite3，DSN 参数名是 _journal_mode / _busy_timeout / _synchronous /
// _foreign_keys（不是 _pragma=...），这些参数对**连接池里每条新建连接都生效**；
// 事后 Exec 只影响当时那条连接，池子一放大就会出现「有的连接没开 WAL」这种
// 只在并发下复现的坏状态（smallgo 时代踩过）。
func (driver) Open(o dbdriver.Options) (*gorm.DB, error) {
	path := strings.TrimSpace(o.DSN)
	if path == "" {
		path = o.Path
	}
	if path == "" {
		return nil, fmt.Errorf("sqlite: 既没有 -db-dsn 也没有数据库路径")
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("sqlite: 创建数据库目录失败: %w", err)
		}
	}
	dsn := path +
		"?_journal_mode=WAL" +
		"&_busy_timeout=5000" +
		"&_synchronous=NORMAL" +
		"&_foreign_keys=on"
	db, err := gorm.Open(sqlite.Open(dsn), dbdriver.GormConfig())
	if err != nil {
		return nil, err
	}
	maxOpen := o.MaxOpen
	if maxOpen <= 0 {
		maxOpen = 1
	}
	if err := dbdriver.SetPool(db, maxOpen, maxOpen); err != nil {
		return nil, err
	}
	return db, nil
}

// Snapshot 用 VACUUM INTO 拍一份一致性快照：不锁表、不需要关连接，产物是可直接打开的
// 独立库文件。目标已存在时 SQLite 会报错，这里先清掉同名残留（上一次失败留下的空文件）。
func (driver) Snapshot(db *gorm.DB, dest string) error {
	if db == nil {
		return fmt.Errorf("sqlite: 库句柄为空")
	}
	if dest == "" {
		return fmt.Errorf("sqlite: 快照目标路径为空")
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	if _, err := os.Stat(dest); err == nil {
		if rmErr := os.Remove(dest); rmErr != nil {
			return fmt.Errorf("sqlite: 快照目标已存在且无法移除: %w", rmErr)
		}
	}
	return db.Exec("VACUUM INTO ?", dest).Error
}

// Checkpoint 把 WAL 落盘并把 -wal 文件截断，供「换库文件」之前调用：
// 只换 .db 不换 -wal 的话，重启后 WAL 里的旧事务会重新回放，把刚换好的库又盖回去。
func (driver) Checkpoint(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("sqlite: 库句柄为空")
	}
	return db.Exec("PRAGMA wal_checkpoint(TRUNCATE)").Error
}

// schemaQuery 取建表语句与索引定义。
//
// 索引必须算进去：GORM AutoMigrate 最常见的改动就是加个 index/uniqueIndex，
// 它不改表体、只多一条 type=index 的对象。只数表就看不见这类变化，
// 迁移前快照永远不会为它触发（本轮实测发现的）。
// name NOT LIKE 'sqlite_%' 顺带排掉 sqlite_autoindex_*（跟着表定义走，不该单独算）。
const schemaQuery = "SELECT name, COALESCE(sql, '') AS sql FROM sqlite_master " +
	"WHERE type IN ('table', 'index') AND name NOT LIKE 'sqlite_%' ORDER BY name"

func (driver) Fingerprint(db *gorm.DB) (string, error) {
	if db == nil {
		return "", fmt.Errorf("sqlite: 库句柄为空")
	}
	var rows []struct {
		Name string
		SQL  string
	}
	if err := db.Raw(schemaQuery).Scan(&rows).Error; err != nil {
		return "", err
	}
	parts := make([]string, 0, len(rows))
	for _, r := range rows {
		// 建表语句里的名字可能与实际表名不同（RENAME 之后常见），一律以 name 为准参与排序。
		parts = append(parts, r.Name+" :: "+normalizeDDL(r.SQL))
	}
	sort.Strings(parts)
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(sum[:]), nil
}

func (driver) CountTables(db *gorm.DB) (int, error) {
	if db == nil {
		return 0, fmt.Errorf("sqlite: 库句柄为空")
	}
	var count int
	err := db.Raw("SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'").Scan(&count).Error
	return count, err
}

// normalizeDDL 折叠空白：同一条语句因为换行或缩进不同不该算成两个指纹
// （GORM 生成的与手写迁移语句排版本来就不一致）。
func normalizeDDL(sql string) string {
	return strings.Join(strings.Fields(sql), " ")
}

// 元数据内省（上传校验与数据包校验走的就是这一组，它们拿到的是刚从磁盘打开的库）。

func (driver) TableCount(sqlDB *sql.DB) (int, error) {
	var n int
	err := sqlDB.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table'").Scan(&n)
	return n, err
}

func (driver) TableExists(sqlDB *sql.DB, table string) (bool, error) {
	var n int
	if err := sqlDB.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&n); err != nil {
		// 探测本身出错按"不存在"返回 false，同时把错误带出去：调用方绝不许因为探测
		// 失败就认定恢复可用（那是把坏包当好包）。
		return false, err
	}
	return n > 0, nil
}

// ColumnExists 查列。表名走标识符白名单校验之后再拼：PRAGMA 不支持参数绑定，
// 直接 fmt.Sprintf 一个来路不明的表名就是 SQL 注入口（这里的表名都来自代码常量，
// 但门禁要在写法上把口子焊住）。
func (driver) ColumnExists(sqlDB *sql.DB, table, column string) (bool, error) {
	if !safeIdentifier(table) {
		return false, fmt.Errorf("sqlite: 非法表名 %q", table)
	}
	rows, err := sqlDB.Query(fmt.Sprintf(`PRAGMA table_info("%s")`, table))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dfltValue any
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dfltValue, &pk); err != nil {
			return false, err
		}
		if strings.EqualFold(name, column) {
			return true, nil
		}
	}
	return false, rows.Err()
}

func (driver) IntegrityCheck(sqlDB *sql.DB) (string, error) {
	rows, err := sqlDB.Query("PRAGMA integrity_check")
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var msgs []string
	for rows.Next() {
		var msg string
		if err := rows.Scan(&msg); err != nil {
			return "", err
		}
		msgs = append(msgs, msg)
	}
	return strings.Join(msgs, "；"), rows.Err()
}

// safeIdentifier 只放行字母数字下划线：表名要进 PRAGMA 的引号里，先挡一层。
func safeIdentifier(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if !(r == '_' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')) {
			return false
		}
	}
	return true
}

// Columns 读 PRAGMA table_info 并映射逻辑类型（未识别的归 other，迁移原值透传）。
func (driver) Columns(sqlDB *sql.DB, table string) ([]dbdriver.Column, error) {
	if !safeIdentifier(table) {
		return nil, fmt.Errorf("sqlite: 非法表名 %q", table)
	}
	rows, err := sqlDB.Query(fmt.Sprintf(`PRAGMA table_info("%s")`, table))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []dbdriver.Column
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt interface{}
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		out = append(out, dbdriver.Column{Name: name, Type: logicalType(ctype), Nullable: notnull == 0})
	}
	return out, rows.Err()
}

// logicalType 把声明类型文本归到逻辑类型词（affinity 口径，按包含判断）。
func logicalType(decl string) string {
	u := strings.ToUpper(decl)
	switch {
	case strings.Contains(u, "BOOL"):
		return "bool"
	case strings.Contains(u, "DATETIME"), strings.Contains(u, "TIMESTAMP"), strings.Contains(u, "TIME"):
		return "datetime"
	case strings.Contains(u, "DATE"):
		return "date"
	case strings.Contains(u, "CHAR"), strings.Contains(u, "TEXT"), strings.Contains(u, "CLOB"):
		return "text"
	case strings.Contains(u, "BLOB"):
		return "bytes"
	case strings.Contains(u, "JSON"):
		return "json"
	case strings.Contains(u, "UUID"):
		return "uuid"
	case strings.Contains(u, "INT"):
		return "integer"
	case strings.Contains(u, "DECIMAL"), strings.Contains(u, "NUMERIC"):
		return "numeric"
	case strings.Contains(u, "REAL"), strings.Contains(u, "FLOA"), strings.Contains(u, "DOUB"):
		return "real"
	default:
		return "other"
	}
}

func (driver) AllTables(sqlDB *sql.DB) ([]string, error) {
	rows, err := sqlDB.Query("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name")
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
