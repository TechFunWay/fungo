package apps

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TechFunWay/fungo/core/database"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// newSubModuleEnv 搭一个声明了子模块的锁定外壳应用（模拟 family-system）：
// chore 可停用、home 为锁定核心子模块、外壳本身 Locked。
func newSubModuleEnv(t *testing.T) *gin.Engine {
	t.Helper()
	prevLoader := DisabledLoader
	t.Cleanup(func() { DisabledLoader = prevLoader; state.disabled = map[string]bool{} })

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&database.SystemConfig{}, &database.User{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	state.mu.Lock()
	state.db = db
	state.disabled = map[string]bool{}
	state.mu.Unlock()

	Register(App{
		Name: "subdemo", DisplayName: "子模块演示", RoutePrefix: "/subdemo", Locked: true,
		SubModules: []SubModule{
			{Key: "home", DisplayName: "今日", Locked: true},
			{Key: "chore", DisplayName: "家务"},
		},
	})

	gin.SetMode(gin.TestMode)
	g := gin.New()
	api := g.Group("/api")
	fakeAuth := func(c *gin.Context) { c.Set("userID", uint(1)); c.Next() }
	auth := api.Group("", fakeAuth)
	RegisterRoutes(nil, auth, auth, db)
	auth.Use(DisableGuard())
	auth.GET("/subdemo/home/today", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": "home"}) })
	auth.GET("/subdemo/chore/today", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": "chore"}) })
	return g
}

func doJSON(t *testing.T, g *gin.Engine, method, path string) (int, string) {
	t.Helper()
	w := httptest.NewRecorder()
	g.ServeHTTP(w, httptest.NewRequest(method, path, nil))
	return w.Code, w.Body.String()
}

func TestSubModulesListDisableGuardAndLocked(t *testing.T) {
	g := newSubModuleEnv(t)

	code, body := doJSON(t, g, http.MethodGet, "/api/modules")
	if code != http.StatusOK || !strings.Contains(body, `"id":"subdemo:chore"`) || !strings.Contains(body, `"key":"chore"`) {
		t.Fatalf("GET /api/modules 应列出子模块: %d %s", code, body)
	}
	if !strings.Contains(body, `"locked":true`) {
		t.Fatalf("锁定标记缺失: %s", body)
	}

	// 停用 chore 子模块：只拦 /api/subdemo/chore/*，home 与外壳其它路由不受影响；
	// 启用/停用端点自身必须仍然可用（否则停用后无法再启用）。
	if code, body = doJSON(t, g, http.MethodPost, "/api/modules/subdemo:chore/disable"); code != http.StatusOK {
		t.Fatalf("停用子模块 = %d %s", code, body)
	}
	if code, body = doJSON(t, g, http.MethodGet, "/api/subdemo/chore/today"); code != http.StatusNotFound || !strings.Contains(body, "1004") {
		t.Fatalf("停用后 chore 路由应 404+1004: %d %s", code, body)
	}
	if code, _ = doJSON(t, g, http.MethodGet, "/api/subdemo/home/today"); code != http.StatusOK {
		t.Fatalf("home 不应被 chore 停用连带: %d", code)
	}
	if !IsDisabled("subdemo:chore") {
		t.Fatalf("内存快照应记录 subdemo:chore 已停用")
	}
	if code, body = doJSON(t, g, http.MethodPost, "/api/modules/subdemo:chore/enable"); code != http.StatusOK {
		t.Fatalf("重新启用子模块 = %d %s", code, body)
	}
	if code, _ = doJSON(t, g, http.MethodGet, "/api/subdemo/chore/today"); code != http.StatusOK {
		t.Fatalf("启用后 chore 应恢复 200: %d", code)
	}

	// 核心模块与锁定外壳不可停用，且不动内存快照。
	if code, body = doJSON(t, g, http.MethodPost, "/api/modules/subdemo:home/disable"); code != http.StatusBadRequest || !strings.Contains(body, "核心模块") {
		t.Fatalf("锁定子模块应拒绝停用: %d %s", code, body)
	}
	if code, body = doJSON(t, g, http.MethodPost, "/api/modules/subdemo/disable"); code != http.StatusBadRequest || !strings.Contains(body, "核心模块") {
		t.Fatalf("锁定外壳应拒绝停用: %d %s", code, body)
	}
	if IsDisabled("subdemo") || IsDisabled("subdemo:home") {
		t.Fatalf("被拒绝的停用不应生效")
	}
}

func TestSecondAPISegment(t *testing.T) {
	cases := map[string]string{
		"/api/family-system/chore/today":                                 "chore",
		"/api/family-system/lists":                                       "lists",
		"/api/family-system/home/templates":                              "home",
		"/api/family-system":                                             "",
		"/api/modules/demo/disable":                                      "demo",
		"/app/techfunway-family-system/api/family-system/points/balance": "points",
		"/api/realtime":                                                  "",
		"/healthz":                                                       "",
	}
	for in, want := range cases {
		if got := secondAPISegment(in); got != want {
			t.Errorf("secondAPISegment(%q) = %q, want %q", in, got, want)
		}
	}
}
