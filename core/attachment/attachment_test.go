package attachment

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/gin-gonic/gin"

	"github.com/TechFunWay/fungo/core/upload"
)

func newAttachmentEnv(t *testing.T) (*gorm.DB, string) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&Attachment{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db, t.TempDir()
}

func fileHeader(t *testing.T, filename string, content []byte) *multipart.FileHeader {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, filename))
	part, err := writer.CreatePart(header)
	if err != nil {
		t.Fatalf("create part: %v", err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatalf("write part: %v", err)
	}
	writer.Close()
	reader := multipart.NewReader(bytes.NewReader(buf.Bytes()), writer.Boundary())
	form, err := reader.ReadForm(1 << 20)
	if err != nil {
		t.Fatalf("read form: %v", err)
	}
	return form.File["file"][0]
}

func TestSaveListDelete(t *testing.T) {
	db, dir := newAttachmentEnv(t)
	opts := Options{UploadDir: dir}
	row, err := Save(db, opts, 7, "bill", 42, fileHeader(t, "小票.txt", []byte("hello")))
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if !strings.HasPrefix(row.Path, "/uploads/") || row.Name != "小票.txt" || row.Size != 5 || row.UserID != 7 {
		t.Fatalf("row = %+v", row)
	}
	full, err := diskPath(dir, row.Path)
	if err != nil {
		t.Fatalf("diskPath: %v", err)
	}
	if content, err := os.ReadFile(full); err != nil || string(content) != "hello" {
		t.Fatalf("saved file = %q %v", content, err)
	}

	rows, err := List(db, "bill", 42)
	if err != nil || len(rows) != 1 || rows[0].ID != row.ID {
		t.Fatalf("List = %+v %v", rows, err)
	}
	if _, err := List(db, "", 42); err != ErrInvalidOwner {
		t.Fatalf("invalid owner = %v", err)
	}

	removed, err := Delete(db, row.ID)
	if err != nil || removed != row.Path {
		t.Fatalf("Delete = %q %v", removed, err)
	}
	if _, err := Get(db, row.ID); err != ErrAttachmentNotFound {
		t.Fatalf("Get after delete = %v", err)
	}
	// 文件还在：删除记录只返回路径，实际删除交给 filegc。
	if _, err := os.Stat(full); err != nil {
		t.Fatalf("file should survive record deletion: %v", err)
	}
}

func TestReplaceAndLimits(t *testing.T) {
	db, dir := newAttachmentEnv(t)
	opts := Options{UploadDir: dir, MaxPerOwner: 2}
	first, err := Save(db, opts, 1, "contract", 9, fileHeader(t, "a.txt", []byte("a")))
	if err != nil {
		t.Fatal(err)
	}
	second, err := Save(db, opts, 1, "contract", 9, fileHeader(t, "b.txt", []byte("b")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Save(db, opts, 1, "contract", 9, fileHeader(t, "c.txt", []byte("c"))); err != ErrTooMany {
		t.Fatalf("max per owner = %v", err)
	}

	removed, err := Replace(db, opts, 1, "contract", 9, []Input{{Path: first.Path, Name: "a.txt"}})
	if err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if len(removed) != 1 || removed[0] != second.Path {
		t.Fatalf("removed = %v", removed)
	}
	rows, _ := List(db, "contract", 9)
	if len(rows) != 1 || rows[0].Path != first.Path || rows[0].Size != first.Size || rows[0].Mime != first.Mime {
		t.Fatalf("rows after replace = %+v", rows)
	}

	if _, err := Replace(db, opts, 1, "contract", 9, []Input{{Path: "../etc/passwd"}}); err != ErrInvalidPath {
		t.Fatalf("traversal = %v", err)
	}
	if _, err := Replace(db, opts, 1, "contract", 9, []Input{{Path: "/uploads/a"}, {Path: "b"}, {Path: "c"}}); err != ErrTooMany {
		t.Fatalf("replace too many = %v", err)
	}

	paths, err := DeleteByOwner(db, "contract", 9)
	if err != nil || len(paths) != 1 || paths[0] != first.Path {
		t.Fatalf("DeleteByOwner = %v %v", paths, err)
	}
	if rows, _ := List(db, "contract", 9); len(rows) != 0 {
		t.Fatalf("rows left = %+v", rows)
	}
}

// Replace 必须校验路径对应的真实文件：不存在、是目录、超大都要拒绝；
// 新加入的文件要带上真实大小与嗅探 MIME。
func TestReplaceValidatesFilesAndSniffsMIME(t *testing.T) {
	db, dir := newAttachmentEnv(t)
	opts := Options{UploadDir: dir, MaxSize: 16}
	base, err := Save(db, opts, 1, "contract", 5, fileHeader(t, "a.txt", []byte("abc")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Replace(db, opts, 1, "contract", 5, []Input{{Path: "/uploads/missing.txt"}}); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("不存在的文件应拒绝: %v", err)
	}
	if rows, _ := List(db, "contract", 5); len(rows) != 1 || rows[0].Path != base.Path {
		t.Fatalf("校验失败时应回滚保留原记录: %+v", rows)
	}
	if err := os.WriteFile(filepath.Join(dir, "other.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	removed, err := Replace(db, opts, 1, "contract", 5, []Input{{Path: "/uploads/other.txt", Name: "other.txt"}})
	if err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if len(removed) != 1 || removed[0] != base.Path {
		t.Fatalf("removed = %v", removed)
	}
	rows, _ := List(db, "contract", 5)
	if len(rows) != 1 || rows[0].Path != "/uploads/other.txt" || rows[0].Size != 5 || !strings.HasPrefix(rows[0].Mime, "text/plain") {
		t.Fatalf("新行的大小/MIME 不对: %+v", rows)
	}
	if err := os.Mkdir(filepath.Join(dir, "adir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Replace(db, opts, 1, "contract", 5, []Input{{Path: "/uploads/adir"}}); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("目录应拒绝: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "big.txt"), bytes.Repeat([]byte("x"), 32), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Replace(db, opts, 1, "contract", 5, []Input{{Path: "/uploads/big.txt"}}); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("超过 MaxSize 的文件应拒绝: %v", err)
	}
}

// 附件落私有子目录：静态 /uploads 匿名访问 404，鉴权下载路由照常可用。
func TestPrivateAttachmentNotServedByStaticUploads(t *testing.T) {
	db, dir := newAttachmentEnv(t)
	opts := Options{UploadDir: dir}
	row, err := Save(db, opts, 7, "bill", 42, fileHeader(t, "小票.txt", []byte("hello")))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(row.Path, "/uploads/"+upload.PrivateDir+"/") {
		t.Fatalf("附件路径应在私有子目录下: %s", row.Path)
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/uploads/*filepath", upload.ServeUpload(dir))
	api := r.Group("/api")
	api.Use(func(c *gin.Context) {
		if raw := c.GetHeader("X-User-ID"); raw != "" {
			id, _ := strconv.ParseUint(raw, 10, 32)
			c.Set("userID", uint(id))
		}
		c.Next()
	})
	RegisterRoutes(api, db, opts)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, row.Path, nil))
	if w.Code != http.StatusNotFound || w.Body.String() != "" {
		t.Fatalf("匿名静态访问私有附件应 404: status=%d body=%q", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/attachments/"+strconv.FormatUint(uint64(row.ID), 10)+"/file", nil)
	req.Header.Set("X-User-ID", "7")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || w.Body.String() != "hello" {
		t.Fatalf("鉴权下载应仍可用: status=%d body=%q", w.Code, w.Body.String())
	}
}

func TestServeFileAuthorization(t *testing.T) {
	db, dir := newAttachmentEnv(t)
	opts := Options{UploadDir: dir}
	row, err := Save(db, opts, 7, "bill", 42, fileHeader(t, "小票.txt", []byte("hello")))
	if err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	api := r.Group("/api")
	api.Use(func(c *gin.Context) {
		if raw := c.GetHeader("X-User-ID"); raw != "" {
			id, _ := strconv.ParseUint(raw, 10, 32)
			c.Set("userID", uint(id))
		}
		c.Next()
	})
	RegisterRoutes(api, db, opts)

	get := func(userID string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/attachments/"+strconv.FormatUint(uint64(row.ID), 10)+"/file", nil)
		req.Header.Set("X-User-ID", userID)
		r.ServeHTTP(w, req)
		return w
	}
	if w := get("7"); w.Code != http.StatusOK || w.Body.String() != "hello" {
		t.Fatalf("owner download = %d %q", w.Code, w.Body.String())
	}
	if w := get("8"); w.Code != http.StatusForbidden {
		t.Fatalf("other download = %d", w.Code)
	}
	if got := get("7").Header().Get("Content-Disposition"); !strings.Contains(got, "attachment") {
		t.Fatalf("disposition = %q", got)
	}

	// 文件被移走后是 404，不暴露路径。
	if err := os.Remove(mustDiskPath(t, dir, row.Path)); err != nil {
		t.Fatal(err)
	}
	if w := get("7"); w.Code != http.StatusNotFound {
		t.Fatalf("missing file = %d", w.Code)
	}

	// 删除：非上传者 403，上传者 200。
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, "/api/attachments/"+strconv.FormatUint(uint64(row.ID), 10), nil)
	req.Header.Set("X-User-ID", "8")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("other delete = %d", w.Code)
	}
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/api/attachments/"+strconv.FormatUint(uint64(row.ID), 10), nil)
	req.Header.Set("X-User-ID", "7")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), row.Path) {
		t.Fatalf("owner delete = %d %s", w.Code, w.Body.String())
	}
}

func TestUploadRoute(t *testing.T) {
	db, dir := newAttachmentEnv(t)
	opts := Options{UploadDir: dir, MaxPerOwner: 1}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	api := r.Group("/api")
	api.Use(func(c *gin.Context) {
		if raw := c.GetHeader("X-User-ID"); raw != "" {
			id, _ := strconv.ParseUint(raw, 10, 32)
			c.Set("userID", uint(id))
		}
		c.Next()
	})
	RegisterRoutes(api, db, opts)

	upload := func(ownerType, ownerID, filename string, content []byte) *httptest.ResponseRecorder {
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		writer.WriteField("owner_type", ownerType)
		writer.WriteField("owner_id", ownerID)
		part, _ := writer.CreateFormFile("file", filename)
		part.Write(content)
		writer.Close()
		req := httptest.NewRequest(http.MethodPost, "/api/attachments", &body)
		req.Header.Set("Content-Type", writer.FormDataContentType())
		req.Header.Set("X-User-ID", "3")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	w := upload("bill", "5", "a.txt", []byte("hello"))
	if w.Code != http.StatusOK {
		t.Fatalf("upload = %d %s", w.Code, w.Body.String())
	}
	var out struct {
		Data struct {
			Path string `json:"path"`
			Name string `json:"name"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || !strings.HasPrefix(out.Data.Path, "/uploads/") || out.Data.Name != "a.txt" {
		t.Fatalf("upload body = %s", w.Body.String())
	}
	if w := upload("bill", "5", "b.txt", []byte("x")); w.Code != http.StatusConflict {
		t.Fatalf("second upload = %d", w.Code)
	}
	if w := upload("", "5", "c.txt", []byte("x")); w.Code != http.StatusBadRequest {
		t.Fatalf("bad owner = %d", w.Code)
	}
	if w := upload("bill", "6", "run.exe", []byte("MZ")); w.Code != http.StatusBadRequest {
		t.Fatalf("bad file = %d", w.Code)
	}

	list := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/attachments?owner_type=bill&owner_id=5", nil)
	req.Header.Set("X-User-ID", "3")
	r.ServeHTTP(list, req)
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), "a.txt") {
		t.Fatalf("list = %d %s", list.Code, list.Body.String())
	}
	// 默认个人附件语义：别人看不到。
	list = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/attachments?owner_type=bill&owner_id=5", nil)
	req.Header.Set("X-User-ID", "4")
	r.ServeHTTP(list, req)
	if list.Code != http.StatusOK || strings.Contains(list.Body.String(), "a.txt") {
		t.Fatalf("other list = %d %s", list.Code, list.Body.String())
	}
}

// 附件上传必须在解析表单前就限制请求体：否则超大 multipart 会被框架先落临时盘，
// 等 SaveFile 再判大小已经晚了。
func TestUploadRejectsOversizeBody(t *testing.T) {
	db, dir := newAttachmentEnv(t)
	opts := Options{UploadDir: dir, MaxSize: 1 << 10}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	api := r.Group("/api")
	api.Use(func(c *gin.Context) {
		c.Set("userID", uint(1))
		c.Next()
	})
	RegisterRoutes(api, db, opts)

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	writer.WriteField("owner_type", "bill")
	writer.WriteField("owner_id", "1")
	part, _ := writer.CreateFormFile("file", "big.bin")
	part.Write(bytes.Repeat([]byte("x"), 2<<20)) // 2 MiB，超过 1 KiB 上限 + 1 MiB 余量
	writer.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/attachments", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("超大请求体应回 400，实际 %d %s", w.Code, w.Body.String())
	}
	var count int64
	db.Model(&Attachment{}).Count(&count)
	if count != 0 {
		t.Fatalf("被拒的上传不应落库，实际 %d 行", count)
	}
}

func TestPathHelpers(t *testing.T) {
	cases := []string{"/uploads/2026/12/13/a.txt", "2026/12/13/a.txt", "/2026/12/13/a.txt"}
	for _, raw := range cases {
		got, err := canonicalPath(raw)
		if err != nil || got != "/uploads/2026/12/13/a.txt" {
			t.Fatalf("canonicalPath(%q) = %q %v", raw, got, err)
		}
	}
	for _, bad := range []string{"", "../x", "/uploads/../../x", "C:/x", "a\\..\\..\\b"} {
		if _, err := canonicalPath(bad); err == nil {
			t.Fatalf("canonicalPath(%q) should fail", bad)
		}
	}
	dir := t.TempDir()
	if _, err := diskPath(dir, "/uploads/../x"); err == nil {
		t.Fatal("diskPath should reject traversal")
	}
	full, err := diskPath(dir, "/uploads/a/b.txt")
	if err != nil || !strings.HasPrefix(full, dir) {
		t.Fatalf("diskPath = %q %v", full, err)
	}
}

func mustDiskPath(t *testing.T, dir, public string) string {
	t.Helper()
	full, err := diskPath(dir, public)
	if err != nil {
		t.Fatalf("diskPath: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(full)); err != nil {
		t.Fatalf("parent dir: %v", err)
	}
	return full
}
