package filegc

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func newFilegcEnv(t *testing.T) (*gorm.DB, string) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&Item{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	root := t.TempDir()
	return db, root
}

// enqueueDue 登记并把 NextAt 拨到过去，模拟「宽限期已到」。
func enqueueDue(t *testing.T, db *gorm.DB, paths ...string) {
	t.Helper()
	if err := Enqueue(db, paths...); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if err := db.Model(&Item{}).Where("1 = 1").Update("next_at", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatalf("backdate: %v", err)
	}
}

func writeFile(t *testing.T, root, rel string) string {
	t.Helper()
	full := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(full, []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	return full
}

func TestEnqueueAndProcess(t *testing.T) {
	db, root := newFilegcEnv(t)
	full := writeFile(t, root, "attachments/2026/12/a.pdf")
	enqueueDue(t, db, "attachments/2026/12/a.pdf")

	deleted, failed := Process(db, Options{Root: root})
	if deleted != 1 || failed != 0 {
		t.Fatalf("Process = %d/%d", deleted, failed)
	}
	if _, err := os.Stat(full); !os.IsNotExist(err) {
		t.Fatalf("file still exists: %v", err)
	}
	if pending, _ := Pending(db); pending != 0 {
		t.Fatalf("pending = %d", pending)
	}
}

func TestGracePeriodDelaysDeletion(t *testing.T) {
	db, root := newFilegcEnv(t)
	full := writeFile(t, root, "a.txt")
	if err := Enqueue(db, "a.txt"); err != nil {
		t.Fatal(err)
	}
	if deleted, _ := Process(db, Options{Root: root}); deleted != 0 {
		t.Fatalf("grace not honored: deleted %d", deleted)
	}
	if _, err := os.Stat(full); err != nil {
		t.Fatalf("file removed inside grace: %v", err)
	}
	if pending, _ := Pending(db); pending != 1 {
		t.Fatalf("pending = %d", pending)
	}
	if err := db.Model(&Item{}).Where("1 = 1").Update("next_at", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	if deleted, _ := Process(db, Options{Root: root}); deleted != 1 {
		t.Fatalf("after grace deleted = %d", deleted)
	}
}

func TestRejectsTraversalAndAbsolutePaths(t *testing.T) {
	db, root := newFilegcEnv(t)
	outside := filepath.Join(filepath.Dir(root), "outside.txt")
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	enqueueDue(t, db, "../outside.txt", outside)
	deleted, failed := Process(db, Options{Root: root})
	if deleted != 0 || failed != 2 {
		t.Fatalf("Process = %d/%d", deleted, failed)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("outside file must survive: %v", err)
	}
	if pending, _ := Pending(db); pending != 0 {
		t.Fatalf("bad rows should be dropped, pending = %d", pending)
	}
}

func TestMissingFileCountsAsDone(t *testing.T) {
	db, root := newFilegcEnv(t)
	enqueueDue(t, db, "not-there.txt")
	if deleted, failed := Process(db, Options{Root: root}); deleted != 1 || failed != 0 {
		t.Fatalf("Process = %d/%d", deleted, failed)
	}
}

func TestFailureRetriesThenDrops(t *testing.T) {
	db, root := newFilegcEnv(t)
	// 非空目录在三大平台上都删不掉，用它模拟「文件被占用」。
	writeFile(t, root, "busy/child.txt")
	enqueueDue(t, db, "busy")

	deleted, failed := Process(db, Options{Root: root, MaxAttempts: 3})
	if deleted != 0 || failed != 1 {
		t.Fatalf("first run = %d/%d", deleted, failed)
	}
	var row Item
	if err := db.First(&row).Error; err != nil {
		t.Fatalf("row should stay for retry: %v", err)
	}
	if row.Attempts != 1 || row.LastError == "" || !row.NextAt.After(time.Now()) {
		t.Fatalf("retry row = %+v", row)
	}
	// 未到点的记录不会被再次处理。
	if _, failed := Process(db, Options{Root: root, MaxAttempts: 3}); failed != 0 {
		t.Fatalf("not-due row processed again: %d", failed)
	}
	// 拨回到期并调低上限，触发丢弃。
	if err := db.Model(&Item{}).Where("1 = 1").Update("next_at", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	if _, failed := Process(db, Options{Root: root, MaxAttempts: 1}); failed != 1 {
		t.Fatalf("max attempts run failed = %d", failed)
	}
	if pending, _ := Pending(db); pending != 0 {
		t.Fatalf("row not dropped: %d", pending)
	}
}

func TestEnqueueDedupesAndSkipsEmpty(t *testing.T) {
	db, _ := newFilegcEnv(t)
	if err := Enqueue(db, " ", "a.txt", "a.txt"); err != nil {
		t.Fatal(err)
	}
	if pending, _ := Pending(db); pending != 1 {
		t.Fatalf("pending = %d, want 1", pending)
	}
}

func TestSafeJoin(t *testing.T) {
	root := t.TempDir()
	ok, err := safeJoin(root, "a/b.txt")
	if err != nil || ok != filepath.Join(root, "a", "b.txt") {
		t.Fatalf("safeJoin ok = %q %v", ok, err)
	}
	for _, bad := range []string{"", ".", "..", "../x", "/etc/passwd", "a/../../x"} {
		if _, err := safeJoin(root, bad); err == nil {
			t.Fatalf("safeJoin(%q) should fail", bad)
		}
	}
}
