package upload

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestServeUploadAttachmentDisposition(t *testing.T) {
	gin.SetMode(gin.TestMode)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "report.pdf"), []byte("%PDF-1.4"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "photo.png"), []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.GET("/uploads/*filepath", ServeUpload(root))
	for _, tc := range []struct {
		path   string
		attach bool
	}{
		{path: "/uploads/report.pdf", attach: true},
		{path: "/uploads/photo.png", attach: false},
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status=%d", tc.path, w.Code)
		}
		got := w.Header().Get("Content-Disposition")
		if tc.attach && !strings.Contains(got, "attachment") {
			t.Fatalf("%s: missing attachment disposition, got %q", tc.path, got)
		}
		if !tc.attach && strings.Contains(got, "attachment") {
			t.Fatalf("%s: image should stay inline, got %q", tc.path, got)
		}
	}
}

func TestDocumentProfileUploads(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	router := gin.New()
	router.POST("/upload", HandleFileUpload(dir, OptionsFor(string(ProfileDocument), 1)))

	cases := []struct {
		name    string
		content []byte
		want    int
	}{
		{"report.pdf", []byte("%PDF-1.4\nhello"), http.StatusOK},
		{"sheet.xlsx", []byte("PK\x03\x04fake-zip"), http.StatusOK},
		{"evil.html", []byte("<html><script>alert(1)</script>"), http.StatusBadRequest},
		{"evil.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`), http.StatusBadRequest},
		{"noext", []byte("plain"), http.StatusBadRequest},
	}
	for _, tc := range cases {
		body, contentType := multipartBody(t, tc.name, tc.content)
		req := httptest.NewRequest(http.MethodPost, "/upload", body)
		req.Header.Set("Content-Type", contentType)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Fatalf("%s: status=%d want %d body=%s", tc.name, w.Code, tc.want, w.Body.String())
		}
	}
}

func TestAllProfileBlocksScripts(t *testing.T) {
	if _, err := acceptFile(ProfileAll, "run.exe", "application/octet-stream"); err == nil {
		t.Fatal("exe must be rejected in all profile")
	}
	if _, err := acceptFile(ProfileAll, "page.html", "text/html"); err == nil {
		t.Fatal("html must be rejected in all profile")
	}
	if ext, err := acceptFile(ProfileAll, "archive.bin", "application/octet-stream"); err != nil || ext != ".bin" {
		t.Fatalf("bin should pass: ext=%q err=%v", ext, err)
	}
}

func multipartBody(t *testing.T, filename string, content []byte) (*bytes.Buffer, string) {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	fw, err := w.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return &b, w.FormDataContentType()
}

func TestServeUploadRejectsSymlinkEscape(t *testing.T) {
	gin.SetMode(gin.TestMode)
	temp := t.TempDir()
	root := filepath.Join(temp, "uploads")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(temp, "outside.txt")
	if err := os.WriteFile(outside, []byte("outside-secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "normal.txt"), []byte("public"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "leak.txt")); err != nil {
		t.Skipf("当前平台不能创建软链: %v", err)
	}
	if err := os.Symlink(temp, filepath.Join(root, "escape-dir")); err != nil {
		t.Fatal(err)
	}

	router := gin.New()
	router.GET("/uploads/*filepath", ServeUpload(root))
	for _, tc := range []struct {
		path string
		want int
		body string
	}{
		{path: "/uploads/normal.txt", want: http.StatusOK, body: "public"},
		{path: "/uploads/leak.txt", want: http.StatusNotFound},
		{path: "/uploads/escape-dir/outside.txt", want: http.StatusNotFound},
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if w.Code != tc.want {
			t.Fatalf("%s: status=%d, want %d; body=%s", tc.path, w.Code, tc.want, w.Body.String())
		}
		if tc.body != "" && w.Body.String() != tc.body {
			t.Fatalf("%s: body=%q, want %q", tc.path, w.Body.String(), tc.body)
		}
		if w.Body.String() == "outside-secret" {
			t.Fatalf("%s 泄露了根目录外文件", tc.path)
		}
	}
}
