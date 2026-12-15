package apps

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/TechFunWay/fungo/core/database"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type modulesEnv struct {
	engine *gin.Engine
	db     *gorm.DB
}

// newModulesEnv 搭一个带假认证的最小路由：/api 下挂 modules 端点、守卫与
// 一个演示模块路由。每个用例独立库与独立内存快照。
func newModulesEnv(t *testing.T, loader func(*gorm.DB) (map[string]bool, error)) *modulesEnv {
	t.Helper()
	prevLoader := DisabledLoader
	t.Cleanup(func() { DisabledLoader = prevLoader; state.disabled = map[string]bool{} })
	if loader != nil {
		DisabledLoader = loader
	}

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

	gin.SetMode(gin.TestMode)
	g := gin.New()
	api := g.Group("/api")
	fakeAuth := func(c *gin.Context) {
		c.Set("userID", uint(1))
		c.Next()
	}
	auth := api.Group("", fakeAuth)
	admin := api.Group("", fakeAuth)

	RegisterRoutes(nil, auth, admin, db)
	auth.Use(DisableGuard())
	admin.Use(DisableGuard())
	auth.POST("/demo/ping", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"pong": true}) })

	return &modulesEnv{engine: g, db: db}
}

func (e *modulesEnv) do(t *testing.T, method, path string) (int, string) {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, nil)
	e.engine.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func TestModulesListAndToggle(t *testing.T) {
	Register(App{Name: "demo", DisplayName: "演示模块", Icon: "spark", RoutePrefix: "/demo", NavPosition: 10})
	env := newModulesEnv(t, nil)

	code, body := env.do(t, http.MethodGet, "/api/modules")
	if code != http.StatusOK {
		t.Fatalf("GET /modules = %d", code)
	}
	var resp struct {
		Code int `json:"code"`
		Data []ModuleView
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Data) != 1 || resp.Data[0].ID != "demo" || !resp.Data[0].Enabled {
		t.Fatalf("modules = %+v", resp.Data)
	}

	// 禁用 → 元数据 Enabled=false、模块路由 404+1004（守卫拦截，非路由消失）。
	code, body = env.do(t, http.MethodPost, "/api/modules/demo/disable")
	if code != http.StatusOK {
		t.Fatalf("disable = %d: %s", code, body)
	}
	code, body = env.do(t, http.MethodPost, "/api/demo/ping")
	if code != http.StatusNotFound {
		t.Fatalf("disabled route = %d, want 404", code)
	}
	var errResp struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal([]byte(body), &errResp)
	if errResp.Code != CodeModuleDisabled {
		t.Fatalf("business code = %d, want %d", errResp.Code, CodeModuleDisabled)
	}
	if errResp.Message == "" {
		t.Fatal("disabled response must carry a message")
	}
	// 元数据同步更新。
	_, body = env.do(t, http.MethodGet, "/api/modules")
	_ = json.Unmarshal([]byte(body), &resp)
	if resp.Data[0].Enabled {
		t.Fatal("metadata must reflect disabled state")
	}
	// 禁用状态持久化到 sysconfig，重启可还原。
	raw, err := env.dbWhere(t)
	if err != nil || raw == "" {
		t.Fatalf("modules.disabled not persisted: %q %v", raw, err)
	}

	// 重新启用 → 路由恢复。
	if code, _ = env.do(t, http.MethodPost, "/api/modules/demo/enable"); code != http.StatusOK {
		t.Fatalf("enable = %d", code)
	}
	if code, _ = env.do(t, http.MethodPost, "/api/demo/ping"); code != http.StatusOK {
		t.Fatalf("re-enabled route = %d", code)
	}
}

func (e *modulesEnv) dbWhere(t *testing.T) (string, error) {
	t.Helper()
	var row database.SystemConfig
	err := e.db.Where("user_id = 0 AND key = ?", sysconfigDisabledKey).First(&row).Error
	if err != nil {
		return "", err
	}
	return row.Value, nil
}

func TestDisableUnknownModule404(t *testing.T) {
	Register(App{Name: "demo", DisplayName: "演示模块", RoutePrefix: "/demo"})
	env := newModulesEnv(t, nil)
	code, _ := env.do(t, http.MethodPost, "/api/modules/ghost/disable")
	if code != http.StatusNotFound {
		t.Fatalf("unknown module = %d, want 404", code)
	}
}

func TestGuardPassesFrameworkPaths(t *testing.T) {
	Register(App{Name: "demo", DisplayName: "演示模块", RoutePrefix: "/demo"})
	newModulesEnv(t, func(*gorm.DB) (map[string]bool, error) {
		return map[string]bool{"demo": true}, nil
	})
	// 守卫只拦模块前缀；框架端点路径（demo 已禁用但 configs 是框架段）
	// 必须正常 200，不带 CodeModuleDisabled——验证守卫不误伤框架路由。
	code, body := envGuardOnlyCheck(t, "/api/configs/public")
	if code != http.StatusOK {
		t.Fatalf("framework path = %d %s", code, body)
	}
	if containsCode1004(body) {
		t.Fatal("framework path must not carry CodeModuleDisabled")
	}
}

// 启停端点豁免必须只认实际路由模式：业务路径里带 /modules/:id/disable 不能逃脱禁用守卫。
func TestDisableGuardExemptsOnlyRealToggleRoutes(t *testing.T) {
	Register(App{Name: "guarddemo", DisplayName: "守卫演示", RoutePrefix: "/guarddemo"})
	newModulesEnv(t, func(*gorm.DB) (map[string]bool, error) {
		return map[string]bool{"guarddemo": true}, nil
	})
	gin.SetMode(gin.TestMode)
	g := gin.New()
	api := g.Group("/api")
	api.Use(DisableGuard())
	api.POST("/guarddemo/modules/:id/disable", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })
	api.POST("/guarddemo/admin/modules/:id/disable", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })
	api.POST("/modules/:id/enable", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })

	do := func(path string) (int, string) {
		w := httptest.NewRecorder()
		g.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, nil))
		return w.Code, w.Body.String()
	}
	if code, body := do("/api/guarddemo/modules/x/disable"); code != http.StatusNotFound || !containsCode1004(body) {
		t.Fatalf("普通业务路径被误放行：%d %s", code, body)
	}
	if code, body := do("/api/modules/guarddemo/enable"); code != http.StatusOK {
		t.Fatalf("全局启停端点应放行：%d %s", code, body)
	}
	if code, body := do("/api/guarddemo/admin/modules/x/disable"); code != http.StatusOK {
		t.Fatalf("空间管理启停端点应放行：%d %s", code, body)
	}
}

func envGuardOnlyCheck(t *testing.T, path string) (int, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	g := gin.New()
	api := g.Group("/api")
	api.Use(DisableGuard())
	api.GET("/configs/public", func(c *gin.Context) { c.JSON(200, gin.H{"ok": true}) })
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	g.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func containsCode1004(body string) bool {
	return jsonContains(body, CodeModuleDisabled)
}

func jsonContains(body string, code int) bool {
	var m map[string]interface{}
	if json.Unmarshal([]byte(body), &m) != nil {
		return false
	}
	if v, ok := m["code"].(float64); ok {
		return int(v) == code
	}
	return false
}

func TestDecodeDisabledDirtyData(t *testing.T) {
	if len(decodeDisabled("")) != 0 {
		t.Fatal("empty must be empty set")
	}
	if len(decodeDisabled("not-json")) != 0 {
		t.Fatal("dirty data must degrade to empty set (never lock everything)")
	}
	got := decodeDisabled(`["a", " b ", ""]`)
	if !got["a"] || !got["b"] || len(got) != 2 {
		t.Fatalf("decode = %v", got)
	}
	if got := encodeDisabled(map[string]bool{"b": true, "a": true}); got != `["a","b"]` {
		t.Fatalf("encode = %s", got)
	}
}

func TestFirstAPISegment(t *testing.T) {
	cases := map[string]string{
		"/api/qrcode/generate":                 "qrcode",
		"/app/techfunway-x/api/kitdemo/ping":   "kitdemo",
		"/api/user":                            "user",
		"/api/":                                "",
		"/web/index.html":                      "",
		"/app/techfunway-x/api/nested/deep/er": "nested",
	}
	for path, want := range cases {
		if got := firstAPISegment(path); got != want {
			t.Fatalf("firstAPISegment(%q) = %q, want %q", path, got, want)
		}
	}
}

// 落库失败必须回滚内存快照并回 500。回滚路径早先在锁内又调 load() 拿同一把
// 写锁，会自死锁；用超时守住，避免回归时整包测试挂到全局超时。
func TestToggleWriteFailureRollsBackWithoutDeadlock(t *testing.T) {
	prev := registered
	registered = nil
	t.Cleanup(func() { registered = prev })
	Register(App{Name: "demo", DisplayName: "演示模块", RoutePrefix: "/demo"})
	env := newModulesEnv(t, nil)

	sqlDB, err := env.db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}

	done := make(chan int, 1)
	go func() {
		code, _ := env.do(t, http.MethodPost, "/api/modules/demo/disable")
		done <- code
	}()
	select {
	case code := <-done:
		if code != http.StatusInternalServerError {
			t.Fatalf("落库失败应回 500，实际 %d", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("启停落库失败后回滚路径死锁")
	}
	if IsDisabled("demo") {
		t.Fatal("落库失败必须回滚内存快照")
	}
}
