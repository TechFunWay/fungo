package middleware

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/TechFunWay/fungo/core/auth"
	"github.com/TechFunWay/fungo/core/database"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// authChannelTestDB 起一个只装 users 的临时库，塞一个启用账号与一个停用账号。
func authChannelTestDB(t *testing.T) (*gorm.DB, uint) {
	t.Helper()
	db, err := database.InitDB(filepath.Join(t.TempDir(), "auth.db"))
	if err != nil {
		t.Fatalf("init db: %v", err)
	}
	if err := database.AutoMigrate(db); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	u := database.User{Username: "gateway-user", Password: "x", Role: "user", Status: 1, AuthVersion: 1}
	if err := db.Create(&u).Error; err != nil {
		t.Fatalf("create user: %v", err)
	}
	// Status 带 gorm default:1，直接给零值 0 会被 GORM 换成默认值 1，
	// 造停用账号必须建完再显式改（否则「停用」根本没落库，用例会假通过）。
	off := database.User{Username: "disabled-user", Password: "x", Role: "user", AuthVersion: 1}
	if err := db.Create(&off).Error; err != nil {
		t.Fatalf("create disabled user: %v", err)
	}
	if err := db.Model(&off).Update("status", 0).Error; err != nil {
		t.Fatalf("disable user: %v", err)
	}
	return db, u.ID
}

// TestAuthenticateTokenChannelOrder 钉住三条通道：Authorization → X-App-Token → token Cookie。
// 中间那条是飞牛网关域唯一可用的自带凭证通道（网关会把 Authorization 当成它自己的会话
// 凭证吃掉），顺序也必须是显式头优先，不能让残留 Cookie 顶掉刚登录拿到的新令牌。
func TestAuthenticateTokenChannelOrder(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, uid := authChannelTestDB(t)
	const secret = "test-secret-for-token-channels"
	token, err := auth.GenerateTokenWithTTL(uid, "gateway-user", "user", 1, secret, time.Hour)
	if err != nil {
		t.Fatalf("generate token: %v", err)
	}
	badToken := token[:len(token)-3] + "aaa"

	run := func(mutate func(*http.Request)) int {
		router := gin.New()
		router.Use(RequireAuth(secret, db))
		router.GET("/p", func(c *gin.Context) { c.String(http.StatusOK, "ok") })
		req := httptest.NewRequest(http.MethodGet, "/p", nil)
		mutate(req)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w.Code
	}

	cases := []struct {
		name   string
		code   int
		mutate func(*http.Request)
	}{
		{"Authorization 直连主通道", http.StatusOK, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }},
		{"X-App-Token 网关域通道", http.StatusOK, func(r *http.Request) { r.Header.Set("X-App-Token", token) }},
		{"token Cookie 会话通道", http.StatusOK, func(r *http.Request) { r.AddCookie(&http.Cookie{Name: "token", Value: token}) }},
		{"三条都没有则 401", http.StatusUnauthorized, func(r *http.Request) {}},
		{"X-App-Token 坏令牌快速 401", http.StatusUnauthorized, func(r *http.Request) { r.Header.Set("X-App-Token", badToken) }},
		// 停用账号就算带在最高优先级的头里也不能通过（AuthVersion 与 status 一起校验）。
		{"停用账号仍 401", http.StatusUnauthorized, func(r *http.Request) {
			tok, err := auth.GenerateTokenWithTTL(2, "disabled-user", "user", 1, secret, time.Hour)
			if err != nil {
				t.Fatalf("token: %v", err)
			}
			r.Header.Set("X-App-Token", tok)
		}},
		{"Authorization 压过 X-App-Token", http.StatusUnauthorized, func(r *http.Request) {
			r.Header.Set("Authorization", "Bearer "+badToken)
			r.Header.Set("X-App-Token", token)
		}},
	}
	for _, tc := range cases {
		if got := run(tc.mutate); got != tc.code {
			t.Errorf("%s: status=%d, want %d", tc.name, got, tc.code)
		}
	}
}

// TestAuthenticateAPIKeyStillFirst X-API-Key 的优先级不能被新通道插队。
func TestAuthenticateAPIKeyStillFirst(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, uid := authChannelTestDB(t)
	const secret = "test-secret-for-token-channels"
	key := "sg_test_api_key_channel"
	if err := db.Model(&database.User{ID: uid}).Update("api_key", key).Error; err != nil {
		t.Fatalf("set api key: %v", err)
	}
	router := gin.New()
	router.Use(RequireAuth(secret, db))
	router.GET("/p", func(c *gin.Context) { c.String(http.StatusOK, "ok") })
	req := httptest.NewRequest(http.MethodGet, "/p", nil)
	req.Header.Set("X-API-Key", key)
	req.Header.Set("X-App-Token", "garbage")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("api key 应先于 X-App-Token 生效，status=%d", w.Code)
	}
}
