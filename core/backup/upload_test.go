package backup

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/TechFunWay/appforge/core/database"
	"github.com/TechFunWay/appforge/core/sysconfig"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

func TestUploadBackup(t *testing.T) {
	r, db, dir := setup(t)
	if err := sysconfig.UpdateConfig(db, "site_title", "current-data", 0); err != nil {
		t.Fatalf("set current marker: %v", err)
	}
	source := makeUploadSQLite(t, filepath.Join(dir, "source.db"), true)
	const originalName = "browser-name.db"

	resp := serveUpload(t, r, originalName, source)
	if resp.Code != http.StatusOK {
		t.Fatalf("upload status = %d, body = %s", resp.Code, resp.Body.String())
	}
	var payload struct {
		Data struct {
			Name string `json:"name"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode upload response: %v", err)
	}
	name := payload.Data.Name
	if !namePattern.MatchString(name) {
		t.Fatalf("server generated name = %q, does not match backup pattern", name)
	}
	if name == originalName {
		t.Fatal("server reused the untrusted original filename")
	}

	stored, err := os.ReadFile(filepath.Join(Dir(dir), name))
	if err != nil {
		t.Fatalf("read uploaded backup: %v", err)
	}
	if !bytes.Equal(stored, source) {
		t.Fatal("stored backup differs from uploaded SQLite file")
	}
	items, err := List(dir)
	if err != nil || len(items) != 1 || items[0].Name != name {
		t.Fatalf("List() = %+v, %v; want only %s", items, err, name)
	}
	assertDirEntries(t, Dir(dir), []string{name})

	// 上传只保存备份，不应替换或关闭当前数据库。
	marker, err := sysconfig.GetConfig(db, "site_title", 0)
	if err != nil || marker != "current-data" {
		t.Fatalf("current database changed during upload: marker=%q, err=%v", marker, err)
	}
	var entry database.AuditLog
	if err := db.Where("action = ?", "backup_upload").First(&entry).Error; err != nil {
		t.Fatalf("read upload audit: %v", err)
	}
	if !strings.Contains(entry.Detail, originalName) || !strings.Contains(entry.Detail, name) {
		t.Fatalf("upload audit detail = %q, want generated and original names", entry.Detail)
	}
}

func TestUploadBackupConcurrentNamesDoNotOverwrite(t *testing.T) {
	r, _, dir := setup(t)
	source := makeUploadSQLite(t, filepath.Join(dir, "source.db"), true)
	const count = 8
	type result struct {
		status int
		name   string
	}
	results := make(chan result, count)
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp := serveUpload(t, r, "same-second.db", source)
			var payload struct {
				Data struct {
					Name string `json:"name"`
				} `json:"data"`
			}
			_ = json.Unmarshal(resp.Body.Bytes(), &payload)
			results <- result{status: resp.Code, name: payload.Data.Name}
		}()
	}
	wg.Wait()
	close(results)

	names := make(map[string]bool, count)
	for result := range results {
		if result.status != http.StatusOK || !namePattern.MatchString(result.name) {
			t.Fatalf("并发上传失败: %+v", result)
		}
		names[result.name] = true
	}
	if len(names) != count {
		t.Fatalf("并发上传发生同名覆盖: got %d unique names, want %d", len(names), count)
	}
	items, err := List(dir)
	if err != nil || len(items) != count {
		t.Fatalf("上传后文件数 = %d, err=%v; want %d", len(items), err, count)
	}
}

func TestVerifyBackupFileAcceptsRelativePaths(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	makeUploadSQLite(t, filepath.Join(dir, "data", "source.db"), true)
	previousWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(previousWD); err != nil {
			t.Errorf("恢复工作目录: %v", err)
		}
	})
	for _, path := range []string{"data/source.db", "./data/source.db"} {
		if err := verifyBackupFile(path); err != nil {
			t.Errorf("verifyBackupFile(%q): %v", path, err)
		}
	}
}

func TestUploadBackupRejectsInvalidFilesAndCleansTemp(t *testing.T) {
	tests := []struct {
		name     string
		filename string
		content  func(t *testing.T, dataDir string) []byte
	}{
		{
			name:     "garbage",
			filename: "garbage.db",
			content: func(t *testing.T, dataDir string) []byte {
				return []byte("not a SQLite database")
			},
		},
		{
			name:     "missing users table",
			filename: "no-users.db",
			content: func(t *testing.T, dataDir string) []byte {
				return makeUploadSQLite(t, filepath.Join(dataDir, "no-users-source.db"), false)
			},
		},
		{
			name:     "wrong extension",
			filename: "backup.sql",
			content: func(t *testing.T, dataDir string) []byte {
				return makeUploadSQLite(t, filepath.Join(dataDir, "valid-source.db"), true)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, _, dir := setup(t)
			resp := serveUpload(t, r, tt.filename, tt.content(t, dir))
			if resp.Code != http.StatusBadRequest {
				t.Fatalf("upload status = %d, body = %s; want 400", resp.Code, resp.Body.String())
			}
			assertDirEntries(t, Dir(dir), nil)
		})
	}
}

func TestUploadBackupRejectsOversizedRequestAndCleansTemp(t *testing.T) {
	r, _, dir := setup(t)
	oldLimit := maxUploadBytes
	maxUploadBytes = 512
	t.Cleanup(func() { maxUploadBytes = oldLimit })

	resp := serveUpload(t, r, "too-large.db", bytes.Repeat([]byte("x"), 2048))
	if resp.Code != http.StatusBadRequest {
		t.Fatalf("upload status = %d, body = %s; want 400", resp.Code, resp.Body.String())
	}
	if !strings.Contains(resp.Body.String(), "备份文件过大") {
		t.Fatalf("oversize response = %s, want explicit size error", resp.Body.String())
	}
	assertDirEntries(t, Dir(dir), nil)
}

func makeUploadSQLite(t *testing.T, path string, withUsers bool) []byte {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(path), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	if err != nil {
		t.Fatalf("create upload source: %v", err)
	}
	if withUsers {
		err = db.Exec("CREATE TABLE users (id INTEGER PRIMARY KEY, username TEXT)").Error
		if err == nil {
			err = db.Exec("INSERT INTO users (username) VALUES ('uploaded-user')").Error
		}
	} else {
		err = db.Exec("CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT)").Error
	}
	if err != nil {
		t.Fatalf("seed upload source: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get upload source connection: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close upload source: %v", err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read upload source: %v", err)
	}
	return content
}

func serveUpload(t *testing.T, handler http.Handler, filename string, content []byte) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("create multipart file: %v", err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatalf("write multipart file: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/backups/upload", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	resp := httptest.NewRecorder()
	handler.ServeHTTP(resp, req)
	return resp
}

func assertDirEntries(t *testing.T, dir string, want []string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read directory %s: %v", dir, err)
	}
	if len(entries) != len(want) {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("directory entries = %v, want %v", names, want)
	}
	for i, entry := range entries {
		if entry.Name() != want[i] {
			t.Fatalf("directory entry %d = %q, want %q", i, entry.Name(), want[i])
		}
	}
}
