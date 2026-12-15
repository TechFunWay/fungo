package maintenance

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/sysconfig"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func newMaintenanceEnv(t *testing.T) (*gorm.DB, *gin.Engine) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&database.SystemConfig{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := sysconfig.InitDefaultConfigs(db); err != nil {
		t.Fatalf("seed configs: %v", err)
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	api := r.Group("/api")
	api.Use(func(c *gin.Context) {
		if role := c.GetHeader("X-Role"); role != "" {
			c.Set("role", role)
		}
		c.Next()
	})
	api.Use(Middleware(db, Options{}))
	api.GET("/bills", func(c *gin.Context) { c.String(http.StatusOK, "ok") })
	api.GET("/health", func(c *gin.Context) { c.String(http.StatusOK, "healthy") })
	api.GET("/auth/login", func(c *gin.Context) { c.String(http.StatusOK, "login") })
	api.GET("/authz/templates", func(c *gin.Context) { c.String(http.StatusOK, "templates") })
	return db, r
}

func do(r *gin.Engine, method, path, role string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(""))
	if role != "" {
		req.Header.Set("X-Role", role)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestGateBlocksAndAllows(t *testing.T) {
	db, r := newMaintenanceEnv(t)
	if w := do(r, http.MethodGet, "/api/bills", ""); w.Code != http.StatusOK {
		t.Fatalf("before enable = %d", w.Code)
	}
	if err := Enable(db, "数据恢复中，预计 5 分钟"); err != nil {
		t.Fatalf("Enable: %v", err)
	}
	if w := do(r, http.MethodGet, "/api/bills", ""); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("non-admin = %d, want 503", w.Code)
	}
	if w := do(r, http.MethodGet, "/api/bills", "admin"); w.Code != http.StatusOK {
		t.Fatalf("admin = %d, want 200", w.Code)
	}
	if w := do(r, http.MethodGet, "/api/health", ""); w.Code != http.StatusOK || w.Body.String() != "healthy" {
		t.Fatalf("health allowlist = %d %q", w.Code, w.Body.String())
	}
	// 放行前缀按路径段匹配：/api/auth 放行 /api/auth/login，不能放行 /api/authz/...。
	if w := do(r, http.MethodGet, "/api/auth/login", ""); w.Code != http.StatusOK {
		t.Fatalf("auth allowlist = %d %q", w.Code, w.Body.String())
	}
	if w := do(r, http.MethodGet, "/api/authz/templates", ""); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("/api/authz/templates 不得被 /api/auth 前缀放行：%d %q", w.Code, w.Body.String())
	}
	if w := do(r, http.MethodGet, "/api/bills", ""); w.Header().Get("Retry-After") != "60" {
		t.Fatalf("missing Retry-After: %v", w.Header())
	}
	if err := Disable(db); err != nil {
		t.Fatal(err)
	}
	if w := do(r, http.MethodGet, "/api/bills", ""); w.Code != http.StatusOK {
		t.Fatalf("after disable = %d", w.Code)
	}
}

func TestStatusAndAdminRoutes(t *testing.T) {
	db, _ := newMaintenanceEnv(t)
	if err := Enable(db, "升级数据库"); err != nil {
		t.Fatal(err)
	}
	enabled, message, err := Status(db)
	if err != nil || !enabled || message != "升级数据库" {
		t.Fatalf("status = %v %q %v", enabled, message, err)
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	admin := r.Group("/api")
	RegisterAdminRoutes(admin, db)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/maintenance", nil))
	var out struct {
		Data struct {
			Enabled bool   `json:"enabled"`
			Message string `json:"message"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || !out.Data.Enabled || out.Data.Message != "升级数据库" {
		t.Fatalf("admin status = %s", w.Body.String())
	}

	w = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/maintenance", strings.NewReader(`{"enabled":false}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("disable via admin = %d %s", w.Code, w.Body.String())
	}
	if enabled, _, _ := Status(db); enabled {
		t.Fatal("status still enabled after PUT")
	}
}

func TestPathAllowedUsesSegmentBoundary(t *testing.T) {
	allowed := []string{"/api/auth", "/api/configs/public", "/api/health/"}
	cases := []struct {
		path string
		want bool
	}{
		{"/api/auth", true},
		{"/api/auth/login", true},
		{"/api/authz/templates", false},
		{"/api/authx", false},
		{"/api/configs/public", true},
		{"/api/configs/public-extra", false},
		{"/api/health", true},
		{"/api/health/live", true},
		{"/api/healthz", false},
	}
	for _, tc := range cases {
		if got := pathAllowed(tc.path, allowed); got != tc.want {
			t.Fatalf("pathAllowed(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}
