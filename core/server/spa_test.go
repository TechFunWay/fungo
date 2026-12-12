package server

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/TechFunWay/appforge/core/config"
	"github.com/TechFunWay/appforge/core/sysconfig"
)

func TestMissingStaticAssetDoesNotReturnSPA(t *testing.T) {
	_, db, _ := setupTestRouter(t)
	secret, err := sysconfig.GetConfig(db, "jwt_secret", 0)
	if err != nil {
		t.Fatal(err)
	}
	webDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(webDir, "index.html"), []byte("<html><body>demo</body></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	router := NewRouter(config.Config{CORSOrigin: "*", WebDir: webDir}, db, secret)

	asset := doJSON(router, http.MethodGet, "/assets/missing.js", "", nil)
	if asset.Code != http.StatusNotFound {
		t.Fatalf("缺失 JS 应返回 404，实际 %d: %s", asset.Code, asset.Body.String())
	}
	route := doJSON(router, http.MethodGet, "/settings/profile", "", nil)
	if route.Code != http.StatusOK || route.Body.String() != "<html><body>demo</body></html>" {
		t.Fatalf("无扩展名前端路由应回 SPA: %d %s", route.Code, route.Body.String())
	}
}
