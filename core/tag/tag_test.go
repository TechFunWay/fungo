package tag

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/gin-gonic/gin"
)

func newTagEnv(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&Tag{}, &Link{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

func TestEnsureDedupesAndNormalizes(t *testing.T) {
	db := newTagEnv(t)
	tags, err := Ensure(db, 1, []string{" 餐饮 ", "餐饮", "Reimburse", "reimburse", ""})
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if len(tags) != 2 {
		t.Fatalf("tags = %+v", tags)
	}
	if tags[0].Name != "餐饮" || tags[1].Name != "Reimburse" || tags[1].Key != "reimburse" {
		t.Fatalf("tags = %+v", tags)
	}
	if _, err := Ensure(db, 1, []string{strings.Repeat("长", MaxNameRunes+1)}); !errors.Is(err, ErrInvalidName) {
		t.Fatalf("long name = %v", err)
	}
	many := make([]string, MaxPerOwner+1)
	for i := range many {
		many[i] = "t" + strconv.Itoa(i)
	}
	if _, err := Ensure(db, 1, many); !errors.Is(err, ErrTooManyTags) {
		t.Fatalf("too many = %v", err)
	}
}

func TestSetForOwnerReplaceAndQuery(t *testing.T) {
	db := newTagEnv(t)
	if _, err := SetForOwner(db, 1, "bill", 10, []string{"餐饮", "报销"}); err != nil {
		t.Fatalf("SetForOwner: %v", err)
	}
	rows, err := TagsForOwner(db, 1, "bill", 10)
	if err != nil || len(rows) != 2 {
		t.Fatalf("TagsForOwner = %+v %v", rows, err)
	}
	if _, err := SetForOwner(db, 1, "bill", 10, []string{"交通"}); err != nil {
		t.Fatal(err)
	}
	rows, _ = TagsForOwner(db, 1, "bill", 10)
	if len(rows) != 1 || rows[0].Name != "交通" {
		t.Fatalf("after replace = %+v", rows)
	}
	// 旧标签还在（只是不再挂这个对象），使用次数归零。
	counts, err := List(db, 1)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]int64{}
	for _, item := range counts {
		byName[item.Name] = item.Count
	}
	if byName["餐饮"] != 0 || byName["交通"] != 1 {
		t.Fatalf("counts = %+v", byName)
	}

	// 清空。
	if _, err := SetForOwner(db, 1, "bill", 10, nil); err != nil {
		t.Fatal(err)
	}
	if rows, _ := TagsForOwner(db, 1, "bill", 10); len(rows) != 0 {
		t.Fatalf("after clear = %+v", rows)
	}
}

func TestUserIsolationAndOwners(t *testing.T) {
	db := newTagEnv(t)
	first, err := SetForOwner(db, 1, "bill", 10, []string{"餐饮"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SetForOwner(db, 1, "bill", 11, []string{"餐饮"}); err != nil {
		t.Fatal(err)
	}
	if _, err := SetForOwner(db, 2, "bill", 10, []string{"别人的"}); err != nil {
		t.Fatal(err)
	}
	ids, err := OwnersByTag(db, 1, first[0].ID, "bill")
	if err != nil || len(ids) != 2 || ids[0] != 10 || ids[1] != 11 {
		t.Fatalf("owners = %v %v", ids, err)
	}
	if rows, err := TagsForOwner(db, 2, "bill", 10); err != nil || len(rows) != 1 || rows[0].Name != "别人的" {
		t.Fatalf("user 2 tags = %+v %v", rows, err)
	}
	if _, err := OwnersByTag(db, 2, first[0].ID, "bill"); !errors.Is(err, ErrTagNotFound) {
		t.Fatalf("cross user owners = %v", err)
	}
	if err := Delete(db, 2, first[0].ID); !errors.Is(err, ErrTagNotFound) {
		t.Fatalf("cross user delete = %v", err)
	}
	if _, err := TagsForOwner(db, 1, "", 10); !errors.Is(err, ErrInvalidOwner) {
		t.Fatalf("bad owner = %v", err)
	}
}

func TestColorAndDelete(t *testing.T) {
	db := newTagEnv(t)
	tags, err := SetForOwner(db, 1, "note", 5, []string{"灵感"})
	if err != nil {
		t.Fatal(err)
	}
	row, err := SetColor(db, 1, tags[0].ID, "#f59e0b")
	if err != nil || row.Color != "#f59e0b" {
		t.Fatalf("SetColor = %+v %v", row, err)
	}
	if _, err := SetColor(db, 1, tags[0].ID, strings.Repeat("色", 17)); !errors.Is(err, ErrInvalidName) {
		t.Fatalf("long color = %v", err)
	}
	if err := Delete(db, 1, tags[0].ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	var links int64
	db.Model(&Link{}).Where("tag_id = ?", tags[0].ID).Count(&links)
	if links != 0 {
		t.Fatalf("links left = %d", links)
	}
}

func TestHTTPRoutes(t *testing.T) {
	db := newTagEnv(t)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	api := r.Group("/api")
	api.Use(func(c *gin.Context) {
		id, _ := strconv.ParseUint(c.GetHeader("X-User-ID"), 10, 32)
		c.Set("userID", uint(id))
		c.Next()
	})
	RegisterRoutes(api, db)

	body := doJSON(t, r, http.MethodPut, "/api/tags/owner", `{"owner_type":"bill","owner_id":7,"tags":["餐饮","报销"]}`)
	if !strings.Contains(body, "餐饮") || !strings.Contains(body, "报销") {
		t.Fatalf("set owner = %s", body)
	}
	list := doJSON(t, r, http.MethodGet, "/api/tags/owner?owner_type=bill&owner_id=7", "")
	if !strings.Contains(list, "餐饮") {
		t.Fatalf("get owner = %s", list)
	}
	tagID := jsonNumber(t, doJSON(t, r, http.MethodGet, "/api/tags", ""), 0)
	owners := doJSON(t, r, http.MethodGet, "/api/tags/owners?tag_id="+itoa(tagID)+"&owner_type=bill", "")
	if !strings.Contains(owners, `7`) {
		t.Fatalf("owners = %s", owners)
	}
	if w := doReq(r, http.MethodPut, "/api/tags/owner", `{"owner_type":"","owner_id":0,"tags":[]}`); w.Code != http.StatusBadRequest {
		t.Fatalf("bad owner = %d", w.Code)
	}
	if w := doReq(r, http.MethodPut, "/api/tags/"+itoa(tagID)+"/color", `{"color":"#4f46e5"}`); w.Code != http.StatusOK {
		t.Fatalf("color = %d %s", w.Code, w.Body.String())
	}
	if w := doReq(r, http.MethodDelete, "/api/tags/"+itoa(tagID), ""); w.Code != http.StatusOK {
		t.Fatalf("delete = %d %s", w.Code, w.Body.String())
	}
	if w := doReq(r, http.MethodDelete, "/api/tags/"+itoa(tagID), ""); w.Code != http.StatusNotFound {
		t.Fatalf("delete twice = %d", w.Code)
	}
}

func doReq(r *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-User-ID", "1")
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
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s: %v", w.Body.String(), err)
	}
	return string(out.Data)
}

// jsonNumber 取 data.items[0].id；标签列表是 {items:[...]}。
func jsonNumber(t *testing.T, raw string, _ int) uint {
	t.Helper()
	var out struct {
		Items []struct {
			ID uint `json:"id"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil || len(out.Items) == 0 {
		t.Fatalf("items = %s (%v)", raw, err)
	}
	return out.Items[0].ID
}

func itoa(id uint) string {
	return strconv.FormatUint(uint64(id), 10)
}
