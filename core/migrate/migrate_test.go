package migrate

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TechFunWay/appforge/core/dbdriver"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// 引擎的方言无关性用「sqlite 文件 A -> sqlite 文件 B」验证；
// 真实跨库方向由 integration 标签的真库测试覆盖，这里只锁引擎逻辑。
type widget struct {
	ID      uint      `gorm:"primaryKey" json:"id"`
	Name    string    `gorm:"size:64" json:"name"`
	Active  bool      `json:"active"`
	Note    string    `gorm:"size:200" json:"note"`
	Raw     []byte    `json:"raw"`
	SeenAt  time.Time `json:"seen_at"`
	Pointer *string   `json:"pointer"`
}

func (widget) TableName() string { return "mig_widgets" }

func openTmp(t *testing.T, name string) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), name)), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	return db
}

func seedWidgets(t *testing.T, db *gorm.DB, n int) {
	t.Helper()
	if err := db.AutoMigrate(&widget{}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		ptr := "pointer-value-emoji"
		w := widget{
			Name:   fmt.Sprintf("widget-%d", i),
			Active: i%2 == 0,
			Note:   "note-with-quotes and emoji",
			Raw:    []byte{0x00, 0x01, 0xFF},
			SeenAt: time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC),
		}
		if i%3 == 0 {
			w.Pointer = &ptr
		}
		if err := db.Create(&w).Error; err != nil {
			t.Fatal(err)
		}
	}
}

func TestEngineCopiesAndVerifies(t *testing.T) {
	src := openTmp(t, "src.db")
	dst := openTmp(t, "dst.db")
	seedWidgets(t, src, 12)
	if err := dst.AutoMigrate(&widget{}); err != nil {
		t.Fatal(err)
	}
	plan, err := Run(src, dst, Options{})
	if err != nil {
		t.Fatalf("migrate failed: %v", err)
	}
	var done bool
	for _, tp := range plan.Tables {
		if tp.Table == "mig_widgets" && tp.Action == ActionDone && tp.Copied == 12 {
			done = true
		}
	}
	if !done {
		t.Fatalf("mig_widgets should copy 12 rows: %+v", plan.Tables)
	}
	var got widget
	if err := dst.First(&got, 2).Error; err != nil {
		t.Fatal(err)
	}
	if got.Active {
		t.Fatalf("bool broken: %+v", got)
	}
	if !strings.Contains(got.Note, "note-with-quotes") {
		t.Fatalf("text broken: %+v", got)
	}
	if len(got.Raw) != 3 || got.Raw[2] != 0xFF {
		t.Fatalf("bytes broken: %v", got.Raw)
	}
	// 种子设计：id=1(i=0)、id=4(i=3)…带指针；id=2(i=1) 是 NULL。两条都要验：
	// 值搬运与 NULL 语义各查一头，只查一头会漏掉「NULL 被写成空串」这类经典跨库损坏。
	if got.Pointer != nil {
		t.Fatalf("id=2 应为 NULL，得到 %v", *got.Pointer)
	}
	var withPtr widget
	if err := dst.First(&withPtr, 1).Error; err != nil {
		t.Fatal(err)
	}
	if withPtr.Pointer == nil || *withPtr.Pointer != "pointer-value-emoji" {
		t.Fatalf("id=1 指针列丢失: %+v", withPtr.Pointer)
	}
	if !withPtr.Active {
		t.Fatalf("id=1(i=0) bool 应为 true: %+v", withPtr)
	}
}

func TestEngineRefusesNonEmptyTarget(t *testing.T) {
	src := openTmp(t, "src.db")
	dst := openTmp(t, "dst.db")
	seedWidgets(t, src, 3)
	if err := dst.AutoMigrate(&widget{}); err != nil {
		t.Fatal(err)
	}
	if err := dst.Create(&widget{Name: "preexisting"}).Error; err != nil {
		t.Fatal(err)
	}
	plan, err := Run(src, dst, Options{})
	if err == nil {
		t.Fatal("non-empty target must be refused")
	}
	if !strings.Contains(err.Error(), "拒绝覆盖") && !strings.Contains(err.Error(), "blocked") && !strings.Contains(err.Error(), "挡下") {
		t.Fatalf("报错要说明原因: %v", err)
	}
	if plan == nil || plan.Blocked == 0 {
		t.Fatal("plan must list blocked tables")
	}
}

func TestDryRunWritesNothing(t *testing.T) {
	src := openTmp(t, "src.db")
	dst := openTmp(t, "dst.db")
	seedWidgets(t, src, 5)
	if err := dst.AutoMigrate(&widget{}); err != nil {
		t.Fatal(err)
	}
	plan, err := Run(src, dst, Options{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	var n int64
	if err := dst.Model(&widget{}).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("dry-run wrote %d rows", n)
	}
	var found bool
	for _, tp := range plan.Tables {
		if tp.Table == "mig_widgets" && tp.Action == ActionCopy {
			found = true
		}
	}
	if !found {
		t.Fatalf("dry-run plan should mark copy: %+v", plan.Tables)
	}
}

func TestPrepareOffBlocksMissingTable(t *testing.T) {
	src := openTmp(t, "src.db")
	dst := openTmp(t, "dst.db")
	seedWidgets(t, src, 4)
	plan, err := Run(src, dst, Options{})
	if err == nil {
		t.Fatal("missing target table without Prepare must block")
	}
	if plan == nil || plan.Blocked == 0 {
		t.Fatal("blocked must be visible in plan")
	}
}

func TestConvertValueTable(t *testing.T) {
	cases := []struct {
		col dbdriver.Column
		in  interface{}
		out interface{}
	}{
		{dbdriver.Column{Type: "bool"}, int64(0), false},
		{dbdriver.Column{Type: "bool"}, int64(1), true},
		{dbdriver.Column{Type: "bool"}, []byte("1"), true},
		{dbdriver.Column{Type: "bool"}, "true", true},
		{dbdriver.Column{Type: "bool"}, "FALSE", false},
		{dbdriver.Column{Type: "bool"}, true, true},
		{dbdriver.Column{Type: "text"}, []byte("abc"), "abc"},
		{dbdriver.Column{Type: "bytes"}, "abc", []byte("abc")},
		{dbdriver.Column{Type: "json"}, []byte("{}"), "{}"},
		{dbdriver.Column{Type: "datetime"}, []byte("2026-12-12"), "2026-12-12"},
		{dbdriver.Column{Type: "integer"}, nil, nil},
		{dbdriver.Column{Type: "other"}, int64(7), int64(7)},
	}
	for _, tc := range cases {
		if got := convertValue(tc.col, tc.in); !equalAny(got, tc.out) {
			t.Errorf("col %s value %v -> %v, want %v", tc.col.Type, tc.in, got, tc.out)
		}
	}
}

func equalAny(a, b interface{}) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if ab, ok := a.([]byte); ok {
		bb, ok2 := b.([]byte)
		return ok2 && string(ab) == string(bb)
	}
	return fmt.Sprintf("%v", a) == fmt.Sprintf("%v", b)
}
