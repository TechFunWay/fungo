package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TechFunWay/appforge/core/apps"
	"github.com/TechFunWay/appforge/core/config"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// 飞牛双入口拆分（2026-12-07 全应用默认架构）：直连 TCP 只提供 /api/* 与直连前端，
// 网关只提供 <前缀>/api/* 与网关前端，两侧路径与鉴权边界不得重叠。

func writeWebDir(t *testing.T, dir, mark string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html>"+mark+"</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "fnos-entry.html"), []byte("PORT=__APP_PORT__"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func setupDualEntryRouters(t *testing.T) (direct, gateway *gin.Engine, db *gorm.DB, cfg config.Config) {
	t.Helper()
	_, db, dir := setupTestRouter(t)
	cfg = config.Config{
		CORSOrigin: "*", RateLimit: 0, Port: 8914,
		FnOSApp: true, GatewayPrefix: "/app/techfunway-demo", GatewaySocket: filepath.Join(dir, "app.sock"),
		WebDir:        writeWebDir(t, filepath.Join(dir, "www"), "DIRECT"),
		GatewayWebDir: writeWebDir(t, filepath.Join(dir, "ui"), "GATEWAY"),
	}
	direct, gateway, dual := entryRouters(cfg, db, "secret")
	if !dual {
		t.Fatal("给了两套前端目录却未启用双入口")
	}
	return direct, gateway, db, cfg
}

func TestEntryConfigsKeepsLegacySingleEntry(t *testing.T) {
	cfg := config.Config{FnOSApp: true, GatewayPrefix: "/app/techfunway-demo", WebDir: "ui"}
	direct, gateway, dual := entryConfigs(cfg)
	if dual || direct.FnOSApp != true || gateway.WebDir != "ui" {
		t.Fatalf("只有一版前端时必须保持旧单入口行为：%+v %+v %v", direct, gateway, dual)
	}
	_, db, _ := setupTestRouter(t)
	single, shared, dual := entryRouters(config.Config{FnOSApp: true, GatewayPrefix: "/app/techfunway-demo", WebDir: "ui"}, db, "secret")
	if dual || single != shared {
		t.Fatalf("单入口时两个监听器必须共用一套路由：dual=%v", dual)
	}
	// 单入口（FnOSApp=true）时网关命名空间仍挂在同一个路由上：旧包不受影响。
	if w := doJSON(single, http.MethodGet, "/app/techfunway-demo/api/version", "", nil); w.Code != http.StatusOK {
		t.Fatalf("单入口路由应保持网关前缀接口可用：%d %s", w.Code, w.Body.String())
	}
}

func TestDualEntryAPIPathsDoNotOverlap(t *testing.T) {
	direct, gateway, _, cfg := setupDualEntryRouters(t)

	if w := doJSON(direct, http.MethodGet, "/api/health", "", nil); w.Code != http.StatusOK {
		t.Fatalf("直连端口应提供 /api/health：%d %s", w.Code, w.Body.String())
	}
	if w := doJSON(direct, http.MethodGet, cfg.GatewayPrefix+"/api/health", "", nil); w.Code != http.StatusNotFound {
		t.Fatalf("直连端口不得挂网关前缀命名空间：%d", w.Code)
	}
	if w := doJSON(gateway, http.MethodGet, cfg.GatewayPrefix+"/api/health", "", nil); w.Code != http.StatusOK {
		t.Fatalf("网关应提供 <前缀>/api/health：%d %s", w.Code, w.Body.String())
	}
	if w := doJSON(gateway, http.MethodGet, "/api/health", "", nil); w.Code != http.StatusNotFound {
		t.Fatalf("网关不得提供无前缀 /api：%d", w.Code)
	}
}

// 飞牛身份端点与登录跳板页只在网关侧存在：直连端口用应用自己的账号。
func TestDualEntryKeepsFnOSEndpointsOnGatewayOnly(t *testing.T) {
	direct, gateway, _, cfg := setupDualEntryRouters(t)

	if w := doJSON(direct, http.MethodGet, "/api/auth/fnos/identity", "", nil); w.Code != http.StatusNotFound {
		t.Fatalf("直连端口不得注册 /api/auth/fnos/*：%d %s", w.Code, w.Body.String())
	}
	if w := doJSON(gateway, http.MethodGet, cfg.GatewayPrefix+"/api/auth/fnos/identity", "", nil); w.Code == http.StatusNotFound {
		t.Fatalf("网关侧飞牛身份端点缺失：%d", w.Code)
	}
	if w := doJSON(direct, http.MethodGet, "/fnos-entry.html", "", nil); w.Code != http.StatusNotFound {
		t.Fatalf("直连端口不得暴露飞牛登录跳板页：%d %s", w.Code, w.Body.String())
	}
	if w := doJSON(gateway, http.MethodGet, cfg.GatewayPrefix+"/fnos-entry.html", "", nil); w.Code != http.StatusOK {
		t.Fatalf("网关侧跳板页应可用：%d", w.Code)
	}
}

// 两套前端各读各的目录，互不串台。
func TestDualEntryServesOwnFrontend(t *testing.T) {
	direct, gateway, _, cfg := setupDualEntryRouters(t)

	if w := doJSON(direct, http.MethodGet, "/some/spa/route", "", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "DIRECT") {
		t.Fatalf("直连应回直连版 SPA：%d %s", w.Code, w.Body.String())
	}
	if w := doJSON(gateway, http.MethodGet, cfg.GatewayPrefix+"/some/spa/route", "", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "GATEWAY") {
		t.Fatalf("网关应回网关版 SPA：%d %s", w.Code, w.Body.String())
	}
}

// 未知接口一律 404，绝不把 SPA 壳回给 fetch 请求（两个入口同一口径）。
func TestDualEntryUnknownAPIDoesNotFallBackToSPA(t *testing.T) {
	direct, gateway, _, cfg := setupDualEntryRouters(t)

	for _, tc := range []struct {
		router http.Handler
		path   string
	}{
		{direct, "/api/definitely-not-here"},
		{gateway, cfg.GatewayPrefix + "/api/definitely-not-here"},
	} {
		w := doJSON(tc.router, http.MethodGet, tc.path, "", nil)
		if w.Code != http.StatusNotFound {
			t.Fatalf("%s 应 404，实际 %d：%s", tc.path, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "<html") {
			t.Fatalf("%s 不得回落 SPA：%s", tc.path, w.Body.String())
		}
	}
}

// 直连端口主动剥离网关注入的身份头：客户端伪造 X-Trim-* 进不了解析，
// 也不能把直连会话冒充成飞牛身份。其他请求头必须原样保留。
func TestStripGatewayHeadersOnDirectListener(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	req.Header.Set("X-Trim-Userid", "1")
	req.Header.Set("X-Trim-Isadmin", "true")
	req.Header.Set("X-Trace-Id", "keep-me")
	stripGatewayHeaders(req)
	if req.Header.Get("X-Trim-Userid") != "" || req.Header.Get("X-Trim-Isadmin") != "" {
		t.Fatalf("伪造的网关身份头没被剥离：%v", req.Header)
	}
	if req.Header.Get("X-Trace-Id") != "keep-me" {
		t.Fatalf("剥离不应影响其他请求头：%q", req.Header.Get("X-Trace-Id"))
	}
}

// 双入口时直连监听器整体不接受网关命名空间：即便请求带着 X-Trim-* 也只能
// 命中直连侧路由，绝不会被当成飞牛身份。
func TestDualDirectHandlerStripsBeforeRouting(t *testing.T) {
	var seen string
	handler := newDualDirectHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get("X-Trim-Userid")
		w.WriteHeader(http.StatusOK)
	}), config.Config{FnOSApp: true, GatewayPrefix: "/app/techfunway-demo"})
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	req.Header.Set("X-Trim-Userid", "1")
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK || seen != "" {
		t.Fatalf("直连处理器应在路由前剥离身份头：code=%d seen=%q", w.Code, seen)
	}
}

// 双入口下直连监听器仍可被 apps.RootFallback 接管（dsh-nas 那类反代应用）。
func TestDualDirectHandlerHonoursRootFallback(t *testing.T) {
	previous := apps.RootFallback
	t.Cleanup(func() { apps.RootFallback = previous })
	apps.RootFallback = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/proxy" {
			w.WriteHeader(http.StatusTeapot)
			return true
		}
		return false
	}
	handler := newDualDirectHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), config.Config{FnOSApp: true, GatewayPrefix: "/app/techfunway-demo"})

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/proxy", nil))
	if w.Code != http.StatusTeapot {
		t.Fatalf("RootFallback 未接管直连路径：%d", w.Code)
	}

	w = httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/login", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("其余直连路径应交给应用路由：%d", w.Code)
	}
}
