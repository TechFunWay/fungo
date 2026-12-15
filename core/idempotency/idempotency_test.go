package idempotency

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type idemEnv struct {
	r     *gin.Engine
	db    *gorm.DB
	count *int32
}

func newIdemEnv(t *testing.T) *idemEnv {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&Record{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	gin.SetMode(gin.TestMode)
	g := gin.New()
	api := g.Group("/api")
	api.Use(func(c *gin.Context) {
		c.Set("userID", uint(7))
		c.Next()
	})
	api.Use(Middleware(db, Options{}))
	var count int32
	api.POST("/orders", func(c *gin.Context) {
		var in struct {
			Amount int `json:"amount"`
		}
		if err := c.ShouldBindJSON(&in); err != nil || in.Amount <= 0 {
			c.JSON(http.StatusBadRequest, gin.H{"code": 400, "message": "amount 必须大于 0"})
			return
		}
		n := atomic.AddInt32(&count, 1)
		c.JSON(http.StatusOK, gin.H{"code": 0, "id": n})
	})
	api.POST("/orders/:id", func(c *gin.Context) {
		n := atomic.AddInt32(&count, 1)
		c.JSON(http.StatusOK, gin.H{"code": 0, "id": n, "path_id": c.Param("id")})
	})
	return &idemEnv{r: g, db: db, count: &count}
}

func (e *idemEnv) do(t *testing.T, key, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/orders", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	e.r.ServeHTTP(w, req)
	return w
}

func TestReplaySameResponse(t *testing.T) {
	env := newIdemEnv(t)
	key := "order-key-0001"
	first := env.do(t, key, `{"amount":10}`)
	if first.Code != http.StatusOK {
		t.Fatalf("first: %d %s", first.Code, first.Body.String())
	}
	second := env.do(t, key, `{"amount":10}`)
	if second.Code != http.StatusOK {
		t.Fatalf("second: %d %s", second.Code, second.Body.String())
	}
	if first.Body.String() != second.Body.String() {
		t.Fatalf("replay body differs: %q vs %q", first.Body.String(), second.Body.String())
	}
	if second.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatal("replay should mark Idempotent-Replayed")
	}
	if got := atomic.LoadInt32(env.count); got != 1 {
		t.Fatalf("handler ran %d times, want 1", got)
	}
}

func TestDifferentBodySameKeyConflicts(t *testing.T) {
	env := newIdemEnv(t)
	key := "order-key-0002"
	if w := env.do(t, key, `{"amount":10}`); w.Code != http.StatusOK {
		t.Fatalf("first: %d", w.Code)
	}
	if w := env.do(t, key, `{"amount":20}`); w.Code != http.StatusConflict {
		t.Fatalf("different body = %d, want 409 (%s)", w.Code, w.Body.String())
	}
	if got := atomic.LoadInt32(env.count); got != 1 {
		t.Fatalf("handler ran %d times, want 1", got)
	}
}

func TestErrorResponseDoesNotCache(t *testing.T) {
	env := newIdemEnv(t)
	key := "order-key-0003"
	if w := env.do(t, key, `{"amount":0}`); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid first: %d", w.Code)
	}
	if w := env.do(t, key, `{"amount":5}`); w.Code != http.StatusOK {
		t.Fatalf("retry with fixed body = %d (%s)", w.Code, w.Body.String())
	}
	if got := atomic.LoadInt32(env.count); got != 1 {
		t.Fatalf("handler success ran %d times, want 1", got)
	}
}

func TestMissingKeyPassesThrough(t *testing.T) {
	env := newIdemEnv(t)
	env.do(t, "", `{"amount":1}`)
	env.do(t, "", `{"amount":1}`)
	if got := atomic.LoadInt32(env.count); got != 2 {
		t.Fatalf("handler ran %d times, want 2", got)
	}
}

func TestShortKeyRejected(t *testing.T) {
	env := newIdemEnv(t)
	if w := env.do(t, "short", `{"amount":1}`); w.Code != http.StatusBadRequest {
		t.Fatalf("short key = %d, want 400", w.Code)
	}
	if got := atomic.LoadInt32(env.count); got != 0 {
		t.Fatalf("handler should not run, got %d", got)
	}
}

func TestStaleProcessingIsRetried(t *testing.T) {
	env := newIdemEnv(t)
	key := "order-key-0004"
	body := []byte(`{"amount":7}`)
	row := Record{
		UserID: 7, Key: key, Method: http.MethodPost, Path: "/api/orders",
		RequestHash: requestHash(http.MethodPost, "/api/orders", "", body),
		Status:      recordProcessing, UpdatedAt: time.Now().Add(-10 * time.Minute),
		ExpiresAt: time.Now().Add(time.Hour),
	}
	if err := env.db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	if w := env.do(t, key, string(body)); w.Code != http.StatusOK {
		t.Fatalf("stale processing should be retried: %d %s", w.Code, w.Body.String())
	}
	if got := atomic.LoadInt32(env.count); got != 1 {
		t.Fatalf("handler ran %d times, want 1", got)
	}
}

func TestDifferentPathIDSameKeyConflicts(t *testing.T) {
	env := newIdemEnv(t)
	key := "order-key-0007"
	doPath := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"amount":10}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		env.r.ServeHTTP(w, req)
		return w
	}
	if w := doPath("/api/orders/1"); w.Code != http.StatusOK {
		t.Fatalf("first path id: %d %s", w.Code, w.Body.String())
	}
	if w := doPath("/api/orders/2"); w.Code != http.StatusConflict {
		t.Fatalf("different path id = %d, want 409 (%s)", w.Code, w.Body.String())
	}
	if got := atomic.LoadInt32(env.count); got != 1 {
		t.Fatalf("handler ran %d times, want 1", got)
	}
}

func TestDifferentQuerySameKeyConflicts(t *testing.T) {
	env := newIdemEnv(t)
	key := "order-key-0008"
	doQuery := func(query string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/orders"+query, strings.NewReader(`{"amount":10}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		env.r.ServeHTTP(w, req)
		return w
	}
	if w := doQuery("?dry_run=1"); w.Code != http.StatusOK {
		t.Fatalf("first query: %d %s", w.Code, w.Body.String())
	}
	if w := doQuery("?dry_run=2"); w.Code != http.StatusConflict {
		t.Fatalf("different query = %d, want 409 (%s)", w.Code, w.Body.String())
	}
	if got := atomic.LoadInt32(env.count); got != 1 {
		t.Fatalf("handler ran %d times, want 1", got)
	}
}

func TestCleanupExpired(t *testing.T) {
	env := newIdemEnv(t)
	row := Record{UserID: 7, Key: "order-key-0005", Method: http.MethodPost,
		Path: "/api/orders", RequestHash: "x", Status: recordSucceeded,
		ExpiresAt: time.Now().Add(-time.Hour)}
	if err := env.db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	if n := Cleanup(env.db, time.Hour); n != 1 {
		t.Fatalf("cleanup deleted %d, want 1", n)
	}
	var count int64
	env.db.Model(&Record{}).Where("id = ?", row.ID).Count(&count)
	if count != 0 {
		t.Fatalf("expired record remains: %d", count)
	}
}
