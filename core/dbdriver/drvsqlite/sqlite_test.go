package drvsqlite

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/TechFunWay/fungo/core/dbdriver"

	"gorm.io/gorm"
)

// impl 取一次实例便于在 if 条件里调用（`impl.Snapshot(...)` 这种复合字面量
// 直接放条件表达式里 Go 会解析失败，要额外加括号，读起来也别扭）。
var impl = driver{}

func openTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := impl.Open(dbdriver.Options{Path: filepath.Join(t.TempDir(), "d", "t.db")})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("CREATE TABLE t_items (id INTEGER PRIMARY KEY, name TEXT)").Error; err != nil {
		t.Fatal(err)
	}
	return db
}

// 快照与检查点是备份链路的地基，必须能跑通（收进驱动层之后一旦接错，
// 表现是"备份成功但文件是空的"，那种问题要到恢复那天才暴露）。
// Open 写入 DSN 的 PRAGMA 必须真的在每条连接上生效。
// 这里钉住历史上踩过的坑：_pragma=... 是别的 sqlite 驱动的语法，mattn/go-sqlite3
// 会静默忽略，导致 WAL 没开、foreign_keys 没开还查不出来。
func TestOpenAppliesConnectionPRAGMAs(t *testing.T) {
	db := openTestDB(t)

	var journalMode string
	if err := db.Raw("PRAGMA journal_mode").Scan(&journalMode).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(journalMode, "wal") {
		t.Fatalf("journal_mode = %q, want wal", journalMode)
	}

	var foreignKeys int
	if err := db.Raw("PRAGMA foreign_keys").Scan(&foreignKeys).Error; err != nil {
		t.Fatal(err)
	}
	if foreignKeys != 1 {
		t.Fatalf("foreign_keys = %d, want 1", foreignKeys)
	}

	var busyTimeout int
	if err := db.Raw("PRAGMA busy_timeout").Scan(&busyTimeout).Error; err != nil {
		t.Fatal(err)
	}
	if busyTimeout != 5000 {
		t.Fatalf("busy_timeout = %d, want 5000", busyTimeout)
	}

	var synchronous int
	if err := db.Raw("PRAGMA synchronous").Scan(&synchronous).Error; err != nil {
		t.Fatal(err)
	}
	if synchronous != 1 { // NORMAL
		t.Fatalf("synchronous = %d, want 1 (NORMAL)", synchronous)
	}

	if err := db.Exec("CREATE TABLE fk_parent (id INTEGER PRIMARY KEY)").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("CREATE TABLE fk_child (id INTEGER PRIMARY KEY, parent_id INTEGER REFERENCES fk_parent(id))").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO fk_child (id, parent_id) VALUES (1, 999)").Error; err == nil {
		t.Fatal("foreign_keys 已开启时，引用不存在父行的插入必须被拒绝")
	}
}

func TestSnapshotAndCheckpoint(t *testing.T) {
	db := openTestDB(t)
	if err := db.Exec("INSERT INTO t_items (name) VALUES (?)", "甲").Error; err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "snap.db")
	if err := impl.Snapshot(db, dest); err != nil {
		t.Fatal(err)
	}
	if err := impl.Checkpoint(db); err != nil {
		t.Fatal(err)
	}
	snap, err := impl.Open(dbdriver.Options{Path: dest})
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := snap.Raw("SELECT count(*) FROM t_items").Scan(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("快照里应有一条数据，得到 %d", n)
	}
}

func TestSnapshotRejectsEmptyArgs(t *testing.T) {
	if err := impl.Snapshot(nil, "x"); err == nil {
		t.Fatal("空句柄要报错")
	}
	if err := impl.Snapshot(openTestDB(t), ""); err == nil {
		t.Fatal("空目标路径要报错")
	}
}

// 指纹要稳定，且对表与索引的变化都敏感。
func TestFingerprintSensitiveToTablesAndIndexes(t *testing.T) {
	db := openTestDB(t)
	first, err := impl.Fingerprint(db)
	if err != nil || len(first) != 64 {
		t.Fatalf("指纹异常：%q %v", first, err)
	}
	again, _ := impl.Fingerprint(db)
	if again != first {
		t.Fatal("同一结构指纹必须一致")
	}
	if err := db.Exec("CREATE INDEX idx_t_items_name ON t_items (name)").Error; err != nil {
		t.Fatal(err)
	}
	withIndex, err := impl.Fingerprint(db)
	if err != nil {
		t.Fatal(err)
	}
	if withIndex == first {
		t.Fatal("只加索引也必须改变指纹：GORM AutoMigrate 最常见的改动就是这个")
	}
}

func TestCountTablesIgnoresInternalObjects(t *testing.T) {
	db := openTestDB(t)
	n, err := impl.CountTables(db)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("应当只数到 t_items，得到 %d", n)
	}
}

func TestIntrospectionHelpers(t *testing.T) {
	db := openTestDB(t)
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	it, err := dbdriver.Introspect(DriverName)
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := it.TableExists(sqlDB, "t_items"); !ok {
		t.Error("t_items 应当存在")
	}
	if ok, _ := it.TableExists(sqlDB, "nope"); ok {
		t.Error("不存在的表不得报存在")
	}
	if count, _ := it.TableCount(sqlDB); count != 1 {
		t.Errorf("表数 = %d", count)
	}
	if ok, _ := it.ColumnExists(sqlDB, "t_items", "NAME"); !ok {
		t.Error("列名大小写不同也应命中（SQLite 列名不敏感）")
	}
	if ok, _ := it.ColumnExists(sqlDB, "t_items", "secret"); ok {
		t.Error("不存在的列不得报存在")
	}
	// 表名要进 PRAGMA 的引号里，非法名字必须挡掉而不是拼进 SQL。
	if _, err := it.ColumnExists(sqlDB, `t"_items`, "x"); err == nil {
		t.Error("非法表名必须被拒绝")
	}
	if msg, err := it.IntegrityCheck(sqlDB); err != nil || !strings.Contains(strings.ToLower(msg), "ok") {
		t.Errorf("完整性检查结果 = %q %v", msg, err)
	}
}
