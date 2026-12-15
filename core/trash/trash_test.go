package trash

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/sysconfig"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type noteModel struct {
	ID        uint           `gorm:"primarykey"`
	UserID    uint           `gorm:"index"`
	Title     string         `gorm:"size:120"`
	DeletedAt gorm.DeletedAt `gorm:"index"`
}

func (noteModel) TableName() string { return "trash_test_notes" }

var purgedIDs []uint

func init() {
	Register(Kind{
		Name:       "test_note",
		Label:      "测试便签",
		Model:      func() interface{} { return &noteModel{} },
		Title:      func(v interface{}) string { return v.(*noteModel).Title },
		OwnerField: "UserID",
		AfterPurge: func(db *gorm.DB, id uint) error {
			purgedIDs = append(purgedIDs, id)
			return nil
		},
	})
}

func newTrashEnv(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&noteModel{}, &database.SystemConfig{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := sysconfig.InitDefaultConfigs(db); err != nil {
		t.Fatalf("seed configs: %v", err)
	}
	return db
}

func createNote(t *testing.T, db *gorm.DB, userID uint, title string) noteModel {
	t.Helper()
	row := noteModel{UserID: userID, Title: title}
	if err := db.Create(&row).Error; err != nil {
		t.Fatalf("create note: %v", err)
	}
	return row
}

func TestSoftDeleteListAndRestore(t *testing.T) {
	db := newTrashEnv(t)
	row := createNote(t, db, 7, "房租合同")
	if err := Delete(db, "test_note", row.ID, uint(7)); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := db.First(&noteModel{}, row.ID).Error; !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("soft deleted row still visible: %v", err)
	}
	if _, err := FindNote(db, row.ID); err != nil {
		t.Fatalf("row should still exist unscoped: %v", err)
	}

	rows, total, err := List(db, "test_note", Filter{Page: 1, PageSize: 10})
	if err != nil || total != 1 || len(rows) != 1 {
		t.Fatalf("List = %v %d %v", rows, total, err)
	}
	if rows[0].Title != "房租合同" || rows[0].Owner != "7" || rows[0].KindLabel != "测试便签" || rows[0].DeletedAt.IsZero() {
		t.Fatalf("entry = %+v", rows[0])
	}

	if err := Restore(db, "test_note", row.ID); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if _, err := FindNote(db, row.ID); err != nil {
		t.Fatalf("restored row: %v", err)
	}
	if _, total, _ := List(db, "test_note", Filter{}); total != 0 {
		t.Fatalf("trash total after restore = %d", total)
	}
	if err := Restore(db, "test_note", row.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("restore twice = %v", err)
	}
}

func TestOwnerFilterAndOwnershipCheck(t *testing.T) {
	db := newTrashEnv(t)
	a := createNote(t, db, 1, "甲的便签")
	b := createNote(t, db, 2, "乙的便签")
	if err := Delete(db, "test_note", a.ID, uint(1)); err != nil {
		t.Fatalf("delete a: %v", err)
	}
	if err := Delete(db, "test_note", b.ID, uint(1)); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("delete other owner = %v, want record not found", err)
	}
	if err := Delete(db, "test_note", b.ID, uint(2)); err != nil {
		t.Fatalf("delete b: %v", err)
	}

	rows, total, err := List(db, "test_note", Filter{Owner: uint(1)})
	if err != nil || total != 1 || len(rows) != 1 || rows[0].Owner != "1" {
		t.Fatalf("owner 1 list = %+v %d %v", rows, total, err)
	}
	if count, err := Count(db, "test_note", uint(2)); err != nil || count != 1 {
		t.Fatalf("owner 2 count = %d %v", count, err)
	}
	if count, err := Count(db, "test_note", nil); err != nil || count != 2 {
		t.Fatalf("all count = %d %v", count, err)
	}

	if _, total, _ := List(db, "test_note", Filter{Owner: uint(1), Page: 1, PageSize: 1}); total != 1 {
		t.Fatalf("paged total = %d", total)
	}
}

func TestPurgeAndEmpty(t *testing.T) {
	db := newTrashEnv(t)
	purgedIDs = nil
	one := createNote(t, db, 1, "待彻底删除")
	two := createNote(t, db, 1, "待清空")
	three := createNote(t, db, 2, "另一用户")
	for _, row := range []noteModel{one, two, three} {
		if err := Delete(db, "test_note", row.ID, nil); err != nil {
			t.Fatalf("delete %d: %v", row.ID, err)
		}
	}

	if err := Purge(db, "test_note", one.ID); err != nil {
		t.Fatalf("Purge: %v", err)
	}
	if _, err := FindNote(db, one.ID); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("purged row still exists: %v", err)
	}
	if len(purgedIDs) != 1 || purgedIDs[0] != one.ID {
		t.Fatalf("AfterPurge = %v", purgedIDs)
	}
	if err := Purge(db, "test_note", one.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("purge twice = %v", err)
	}

	// 按归属清空：只清 user 1，user 2 的还在。
	count, err := Empty(db, "test_note", uint(1))
	if err != nil || count != 1 {
		t.Fatalf("Empty owner 1 = %d %v", count, err)
	}
	if left, total, _ := List(db, "test_note", Filter{}); total != 1 || len(left) != 1 || left[0].ID != three.ID {
		t.Fatalf("remaining = %+v total=%d", left, total)
	}
	if count, err := Empty(db, "test_note", nil); err != nil || count != 1 {
		t.Fatalf("Empty all = %d %v", count, err)
	}
	if _, total, _ := List(db, "test_note", Filter{}); total != 0 {
		t.Fatalf("trash not empty: %d", total)
	}
}

func TestCleanupExpiredHonorsRetention(t *testing.T) {
	db := newTrashEnv(t)
	if days := RetentionDays(db); days != defaultRetentionDays {
		t.Fatalf("default retention = %d", days)
	}
	old := createNote(t, db, 1, "十天前删除")
	if err := Delete(db, "test_note", old.ID, nil); err != nil {
		t.Fatal(err)
	}
	if err := db.Unscoped().Model(&noteModel{}).Where("id = ?", old.ID).
		Update("deleted_at", time.Now().AddDate(0, 0, -10)).Error; err != nil {
		t.Fatal(err)
	}
	if err := sysconfig.UpdateConfig(db, RetentionKey, "1", 0); err != nil {
		t.Fatal(err)
	}
	if got := CleanupExpired(db); got != 1 {
		t.Fatalf("cleanup = %d, want 1", got)
	}
	if _, err := FindNote(db, old.ID); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("expired row survived cleanup: %v", err)
	}

	keep := createNote(t, db, 1, "不自动清理")
	if err := Delete(db, "test_note", keep.ID, nil); err != nil {
		t.Fatal(err)
	}
	if err := sysconfig.UpdateConfig(db, RetentionKey, "0", 0); err != nil {
		t.Fatal(err)
	}
	if got := CleanupExpired(db); got != 0 {
		t.Fatalf("cleanup with retention 0 = %d", got)
	}
	if _, err := FindNote(db, keep.ID); err != nil {
		t.Fatalf("retention 0 should keep row: %v", err)
	}
}

func TestEmptyIsBatchedAndRunsHookForDeletedRows(t *testing.T) {
	db := newTrashEnv(t)
	purgedIDs = nil
	n := cleanupBatch + 7
	rows := make([]noteModel, n)
	for i := range rows {
		rows[i] = noteModel{UserID: 1, Title: "n" + strconv.Itoa(i)}
	}
	if err := db.CreateInBatches(&rows, 100).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Where("id > 0").Delete(&noteModel{}).Error; err != nil {
		t.Fatal(err)
	}
	count, err := Empty(db, "test_note", nil)
	if err != nil {
		t.Fatalf("Empty: %v", err)
	}
	if count != int64(n) {
		t.Fatalf("Empty count = %d, want %d", count, n)
	}
	if len(purgedIDs) != n {
		t.Fatalf("AfterPurge calls = %d, want %d", len(purgedIDs), n)
	}
	if _, total, _ := List(db, "test_note", Filter{}); total != 0 {
		t.Fatalf("trash total after Empty = %d", total)
	}
}

func TestCleanupAndEmptySkipHookWhenNoRowsDeleted(t *testing.T) {
	db := newTrashEnv(t)
	purgedIDs = nil
	row := createNote(t, db, 1, "并发恢复")
	if err := Delete(db, "test_note", row.ID, uint(1)); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("UPDATE trash_test_notes SET deleted_at = ? WHERE id = ?",
		time.Now().AddDate(0, 0, -10), row.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := sysconfig.UpdateConfig(db, RetentionKey, "1", 0); err != nil {
		t.Fatal(err)
	}
	// 用 SQLite 触发器模拟删除时记录已被恢复：Delete 命中 0 行。
	if err := db.Exec("CREATE TRIGGER block_delete_trash_test_notes BEFORE DELETE ON trash_test_notes BEGIN SELECT RAISE(IGNORE); END").Error; err != nil {
		t.Fatal(err)
	}
	if got := CleanupExpired(db); got != 0 {
		t.Fatalf("CleanupExpired deleted = %d, want 0", got)
	}
	if len(purgedIDs) != 0 {
		t.Fatalf("CleanupExpired ran hook despite 0 rows affected: %v", purgedIDs)
	}
	count, err := Empty(db, "test_note", nil)
	if err != nil {
		t.Fatalf("Empty: %v", err)
	}
	if count != 0 || len(purgedIDs) != 0 {
		t.Fatalf("Empty = %d hooks=%v, want 0 and no hooks", count, purgedIDs)
	}
}

func TestHTTPRoutes(t *testing.T) {
	db := newTrashEnv(t)
	row := createNote(t, db, 3, "接口测试")
	if err := Delete(db, "test_note", row.ID, nil); err != nil {
		t.Fatal(err)
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	RegisterAdminRoutes(r.Group("/api"), db)

	kinds := doJSON(t, r, http.MethodGet, "/api/trash/kinds", "")
	if !strings.Contains(kinds, `"count":1`) || !strings.Contains(kinds, "测试便签") {
		t.Fatalf("kinds = %s", kinds)
	}
	list := doJSON(t, r, http.MethodGet, "/api/trash?kind=test_note", "")
	if !strings.Contains(list, "接口测试") || !strings.Contains(list, `"total":1`) {
		t.Fatalf("list = %s", list)
	}
	if w := doReq(r, http.MethodGet, "/api/trash", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("missing kind = %d", w.Code)
	}
	if w := doReq(r, http.MethodGet, "/api/trash?kind=nope", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown kind = %d", w.Code)
	}

	if w := doReq(r, http.MethodPost, "/api/trash/test_note/"+itoa(row.ID)+"/restore", ""); w.Code != http.StatusOK {
		t.Fatalf("restore = %d %s", w.Code, w.Body.String())
	}
	if _, err := FindNote(db, row.ID); err != nil {
		t.Fatalf("restored via HTTP: %v", err)
	}
	if w := doReq(r, http.MethodPost, "/api/trash/test_note/"+itoa(row.ID)+"/restore", ""); w.Code != http.StatusNotFound {
		t.Fatalf("restore twice = %d", w.Code)
	}
	if w := doReq(r, http.MethodPost, "/api/trash/test_note/abc/restore", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("bad id = %d", w.Code)
	}

	if err := Delete(db, "test_note", row.ID, nil); err != nil {
		t.Fatal(err)
	}
	if w := doReq(r, http.MethodDelete, "/api/trash/test_note/"+itoa(row.ID), ""); w.Code != http.StatusOK {
		t.Fatalf("purge = %d %s", w.Code, w.Body.String())
	}
	if _, err := FindNote(db, row.ID); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("HTTP purge kept row: %v", err)
	}

	second := createNote(t, db, 3, "批量清空")
	if err := Delete(db, "test_note", second.ID, nil); err != nil {
		t.Fatal(err)
	}
	body := doJSON(t, r, http.MethodDelete, "/api/trash/test_note", "")
	if !strings.Contains(body, `"count":1`) {
		t.Fatalf("empty = %s", body)
	}
}

func TestRegisterRejectsBadKinds(t *testing.T) {
	type noDeleted struct {
		ID uint `gorm:"primarykey"`
	}
	mustPanic(t, "缺少 DeletedAt", func() {
		Register(Kind{Name: "bad_nodelete", Label: "坏模型", Model: func() interface{} { return &noDeleted{} }})
	})
	mustPanic(t, "类型名不合法", func() {
		Register(Kind{Name: "Bad-Name", Label: "坏名字", Model: func() interface{} { return &noteModel{} }})
	})
	mustPanic(t, "重复登记", func() {
		Register(Kind{Name: "test_note", Label: "重复", Model: func() interface{} { return &noteModel{} }})
	})
	mustPanic(t, "归属字段不存在", func() {
		Register(Kind{Name: "bad_owner", Label: "坏归属", Model: func() interface{} { return &noteModel{} }, OwnerField: "Missing"})
	})
}

func mustPanic(t *testing.T, name string, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Fatalf("%s: 期望 panic", name)
		}
	}()
	fn()
}

// FindNote 用 Unscoped 查记录，确认软删除行仍在库里。
func FindNote(db *gorm.DB, id uint) (*noteModel, error) {
	var row noteModel
	if err := db.Unscoped().First(&row, id).Error; err != nil {
		return nil, err
	}
	return &row, nil
}

func doReq(r *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func doJSON(t *testing.T, r *gin.Engine, method, path, body string) string {
	t.Helper()
	w := doReq(r, method, path, body)
	if w.Code != http.StatusOK {
		t.Fatalf("%s %s = %d %s", method, path, w.Code, w.Body.String())
	}
	var out struct {
		Code int             `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s: %v", w.Body.String(), err)
	}
	return string(out.Data)
}

func itoa(id uint) string {
	return strconv.FormatUint(uint64(id), 10)
}
