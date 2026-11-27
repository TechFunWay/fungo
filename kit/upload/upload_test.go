package upload

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
)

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
