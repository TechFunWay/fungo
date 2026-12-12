package stats

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TechFunWay/appforge/core/database"
	"github.com/TechFunWay/appforge/core/sysconfig"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func setupDB(t *testing.T) *gorm.DB {
	t.Helper()
	dir := t.TempDir()
	db, err := database.InitDB(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("init db: %v", err)
	}
	if err := database.AutoMigrate(db); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := sysconfig.InitDefaultConfigs(db); err != nil {
		t.Fatalf("init configs: %v", err)
	}
	t.Cleanup(func() { database.CloseDB(db) })
	return db
}

func stubRetrySleep(t *testing.T) *[]time.Duration {
	t.Helper()
	old := retrySleep
	var delays []time.Duration
	retrySleep = func(d time.Duration) {
		delays = append(delays, d)
	}
	t.Cleanup(func() { retrySleep = old })
	return &delays
}

func newDonationRouter(db *gorm.DB) *gin.Engine {
	r := gin.New()
	RegisterRoutes(r.Group("/api"), db)
	return r
}

func postDonation(r *gin.Engine) *httptest.ResponseRecorder {
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, httptest.NewRequest(http.MethodPost, "/api/donate/support", nil))
	return resp
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestEndpointEnvOverride(t *testing.T) {
	t.Setenv("STATS_ENDPOINT", "http://127.0.0.1:1/fake")
	if got := Endpoint(); got != "http://127.0.0.1:1/fake" {
		t.Fatalf("Endpoint() = %q, want env override", got)
	}
	os.Unsetenv("STATS_ENDPOINT")
	if got := Endpoint(); got != "https://techfunway.wycto.cn/api/apps.online/refresh" {
		t.Fatalf("Endpoint() default = %q", got)
	}
}

func TestDeviceIDIsHashedAndStable(t *testing.T) {
	dir := t.TempDir()
	a := DeviceID("testapp", dir)
	b := DeviceID("testapp", dir)
	if a != b {
		t.Fatalf("DeviceID not stable: %q vs %q", a, b)
	}
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(a) {
		t.Fatalf("DeviceID = %q, want 32-hex md5", a)
	}
	if DeviceID("otherapp", dir) == a {
		t.Fatalf("different app names must not share device id")
	}
}

func TestPersistentDeviceIDReused(t *testing.T) {
	dir := t.TempDir()
	first := persistentDeviceID(dir)
	if first == "" {
		t.Fatal("persistentDeviceID returned empty")
	}
	if _, err := os.Stat(filepath.Join(dir, "device.id")); err != nil {
		t.Fatalf("device.id not persisted: %v", err)
	}
	if second := persistentDeviceID(dir); second != first {
		t.Fatalf("persistent id changed: %q vs %q", first, second)
	}
}

func TestDonateSupport(t *testing.T) {
	gin.SetMode(gin.TestMode)

	newRouter := func(t *testing.T, db *gorm.DB) *gin.Engine {
		r := gin.New()
		RegisterRoutes(r.Group("/api"), db)
		return r
	}

	t.Run("success", func(t *testing.T) {
		db := setupDB(t)
		var received map[string]any
		var calls atomic.Int32
		fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			_ = json.NewDecoder(r.Body).Decode(&received)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer fake.Close()
		t.Setenv("STATS_ENDPOINT", fake.URL)

		Init("testapp", "v1.0.0", "fnos", t.TempDir())
		r := newRouter(t, db)

		resp := httptest.NewRecorder()
		r.ServeHTTP(resp, httptest.NewRequest(http.MethodPost, "/api/donate/support", nil))
		if resp.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", resp.Code, resp.Body.String())
		}
		if calls.Load() != 1 {
			t.Fatalf("upstream calls = %d, want 1", calls.Load())
		}
		if received["event"] != donateEvent {
			t.Fatalf("event = %v, want %q", received["event"], donateEvent)
		}
		if received["app_name"] != "testapp" {
			t.Fatalf("app_name = %v", received["app_name"])
		}
		// 隐私红线：不允许出现主机名字段
		if _, ok := received["hostname"]; ok {
			t.Fatal("hostname must never be reported")
		}
		// 未附带金额时不上报 amount 字段（omitempty）
		if _, ok := received["amount"]; ok {
			t.Fatalf("amount should be omitted when not provided, got %v", received["amount"])
		}
	})

	t.Run("amount forwarded", func(t *testing.T) {
		db := setupDB(t)
		var received map[string]any
		fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&received)
			w.WriteHeader(http.StatusOK)
		}))
		defer fake.Close()
		t.Setenv("STATS_ENDPOINT", fake.URL)

		Init("testapp", "v1.0.0", "", t.TempDir())
		r := newRouter(t, db)

		body := strings.NewReader(`{"amount": 6.6}`)
		req := httptest.NewRequest(http.MethodPost, "/api/donate/support", body)
		req.Header.Set("Content-Type", "application/json")
		resp := httptest.NewRecorder()
		r.ServeHTTP(resp, req)
		if resp.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", resp.Code, resp.Body.String())
		}
		if received["amount"] != 6.6 {
			t.Fatalf("amount = %v, want 6.6", received["amount"])
		}
	})

	t.Run("negative amount clamped to 0", func(t *testing.T) {
		db := setupDB(t)
		var received map[string]any
		fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&received)
			w.WriteHeader(http.StatusOK)
		}))
		defer fake.Close()
		t.Setenv("STATS_ENDPOINT", fake.URL)

		Init("testapp", "v1.0.0", "", t.TempDir())
		r := newRouter(t, db)

		body := strings.NewReader(`{"amount": -5}`)
		req := httptest.NewRequest(http.MethodPost, "/api/donate/support", body)
		req.Header.Set("Content-Type", "application/json")
		resp := httptest.NewRecorder()
		r.ServeHTTP(resp, req)
		if resp.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", resp.Code, resp.Body.String())
		}
		// 负数金额被钳制为 0，0 值因 omitempty 不上报
		if _, ok := received["amount"]; ok {
			t.Fatalf("clamped amount should be omitted, got %v", received["amount"])
		}
	})

	t.Run("upstream 5xx fails", func(t *testing.T) {
		db := setupDB(t)
		stubRetrySleep(t)
		var calls atomic.Int32
		fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer fake.Close()
		t.Setenv("STATS_ENDPOINT", fake.URL)

		Init("testapp", "v1.0.0", "", t.TempDir())
		r := newRouter(t, db)

		resp := httptest.NewRecorder()
		r.ServeHTTP(resp, httptest.NewRequest(http.MethodPost, "/api/donate/support", nil))
		if resp.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500 on upstream failure", resp.Code)
		}
		if calls.Load() != 3 {
			t.Fatalf("upstream calls = %d, want 3", calls.Load())
		}
	})

	t.Run("disabled by admin config", func(t *testing.T) {
		db := setupDB(t)
		if err := sysconfig.UpdateConfig(db, "stats_enabled", "false", 0); err != nil {
			t.Fatalf("disable stats: %v", err)
		}
		fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer fake.Close()
		t.Setenv("STATS_ENDPOINT", fake.URL)

		Init("testapp", "v1.0.0", "", t.TempDir())
		r := newRouter(t, db)

		resp := httptest.NewRecorder()
		r.ServeHTTP(resp, httptest.NewRequest(http.MethodPost, "/api/donate/support", nil))
		if resp.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403 when disabled", resp.Code)
		}
	})
}

func TestStartOptOutDisablesHeartbeatAndDonate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	Stop()
	OptOut(false)
	t.Cleanup(func() {
		Stop()
		OptOut(false)
	})
	db := setupDB(t)
	var calls atomic.Int32
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer fake.Close()
	t.Setenv("STATS_ENDPOINT", fake.URL)

	OptOut(true)
	Start("testapp", "v1.0.0", "", t.TempDir())
	mu.Lock()
	isRunning := running
	mu.Unlock()
	if isRunning {
		t.Fatal("heartbeat started despite startup opt-out")
	}
	if Enabled(db) {
		t.Fatal("Enabled() = true despite startup opt-out")
	}
	if resp := postDonation(newDonationRouter(db)); resp.Code != http.StatusForbidden {
		t.Fatalf("donate status = %d, want 403", resp.Code)
	}
	if calls.Load() != 0 {
		t.Fatalf("upstream calls = %d, want 0", calls.Load())
	}
}

func TestReportRespectsRuntimeSwitch(t *testing.T) {
	OptOut(false)
	t.Cleanup(func() { OptOut(false) })
	db := setupDB(t)
	var calls atomic.Int32
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer fake.Close()
	t.Setenv("STATS_ENDPOINT", fake.URL)
	Init("testapp", "v1.0.0", "", t.TempDir())

	report(db)
	if calls.Load() != 1 {
		t.Fatalf("initial heartbeat calls = %d, want 1", calls.Load())
	}
	if err := sysconfig.UpdateConfig(db, "stats_enabled", "false", 0); err != nil {
		t.Fatalf("disable stats: %v", err)
	}
	if Enabled(db) {
		t.Fatal("Enabled() = true with stats_enabled=false")
	}
	report(db)
	if calls.Load() != 1 {
		t.Fatalf("disabled heartbeat calls = %d, want still 1", calls.Load())
	}
	if err := sysconfig.UpdateConfig(db, "stats_enabled", "true", 0); err != nil {
		t.Fatalf("enable stats: %v", err)
	}
	report(db)
	if calls.Load() != 2 {
		t.Fatalf("re-enabled heartbeat calls = %d, want 2", calls.Load())
	}
	OptOut(true)
	report(db)
	if calls.Load() != 2 {
		t.Fatalf("opted-out heartbeat calls = %d, want still 2", calls.Load())
	}
}

func TestClampAmount(t *testing.T) {
	tests := []struct {
		name string
		in   float64
		want float64
	}{
		{name: "NaN", in: math.NaN(), want: 0},
		{name: "positive infinity", in: math.Inf(1), want: 0},
		{name: "negative infinity", in: math.Inf(-1), want: 0},
		{name: "negative", in: -1, want: 0},
		{name: "ordinary", in: 6.6, want: 6.6},
		{name: "over limit", in: maxDonateAmount + 1, want: maxDonateAmount},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := clampAmount(tt.in); got != tt.want {
				t.Fatalf("clampAmount(%v) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

func TestDonateBusinessFailureDoesNotRetry(t *testing.T) {
	gin.SetMode(gin.TestMode)
	OptOut(false)
	db := setupDB(t)
	delays := stubRetrySleep(t)
	var calls atomic.Int32
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":4001,"message":"invalid app"}`))
	}))
	defer fake.Close()
	t.Setenv("STATS_ENDPOINT", fake.URL)
	Init("testapp", "v1.0.0", "", t.TempDir())

	if resp := postDonation(newDonationRouter(db)); resp.Code != http.StatusInternalServerError {
		t.Fatalf("donate status = %d, want 500", resp.Code)
	}
	if calls.Load() != 1 || len(*delays) != 0 {
		t.Fatalf("business failure calls = %d, delays = %v; want one attempt", calls.Load(), *delays)
	}
}

func TestDonate4xxDoesNotRetry(t *testing.T) {
	gin.SetMode(gin.TestMode)
	OptOut(false)
	db := setupDB(t)
	delays := stubRetrySleep(t)
	var calls atomic.Int32
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer fake.Close()
	t.Setenv("STATS_ENDPOINT", fake.URL)
	Init("testapp", "v1.0.0", "", t.TempDir())

	if resp := postDonation(newDonationRouter(db)); resp.Code != http.StatusInternalServerError {
		t.Fatalf("donate status = %d, want 500", resp.Code)
	}
	if calls.Load() != 1 || len(*delays) != 0 {
		t.Fatalf("4xx calls = %d, delays = %v; want one attempt", calls.Load(), *delays)
	}
}

func TestDonateRetries5xxUntilSuccess(t *testing.T) {
	gin.SetMode(gin.TestMode)
	OptOut(false)
	db := setupDB(t)
	delays := stubRetrySleep(t)
	var calls atomic.Int32
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":0}`))
	}))
	defer fake.Close()
	t.Setenv("STATS_ENDPOINT", fake.URL)
	Init("testapp", "v1.0.0", "", t.TempDir())

	if resp := postDonation(newDonationRouter(db)); resp.Code != http.StatusOK {
		t.Fatalf("donate status = %d, body = %s; want 200", resp.Code, resp.Body.String())
	}
	if calls.Load() != 3 {
		t.Fatalf("upstream calls = %d, want 3", calls.Load())
	}
	wantDelays := []time.Duration{400 * time.Millisecond, 1600 * time.Millisecond}
	if len(*delays) != len(wantDelays) || (*delays)[0] != wantDelays[0] || (*delays)[1] != wantDelays[1] {
		t.Fatalf("retry delays = %v, want %v", *delays, wantDelays)
	}
}

func TestDonateNetworkErrorStopsAfterThreeAttempts(t *testing.T) {
	OptOut(false)
	Init("testapp", "v1.0.0", "", t.TempDir())
	delays := stubRetrySleep(t)
	oldClient := httpClient
	var calls atomic.Int32
	httpClient = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return nil, errors.New("network unavailable")
	})}
	t.Cleanup(func() { httpClient = oldClient })
	t.Setenv("STATS_ENDPOINT", "http://stats.invalid")

	if SendDonate(1) {
		t.Fatal("SendDonate() = true despite network errors")
	}
	if calls.Load() != 3 || len(*delays) != 2 {
		t.Fatalf("network calls = %d, delays = %v; want 3 attempts and 2 backoffs", calls.Load(), *delays)
	}
}

func TestDonateEmptyIdentityMakesNoRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	OptOut(false)
	db := setupDB(t)
	var calls atomic.Int32
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer fake.Close()
	t.Setenv("STATS_ENDPOINT", fake.URL)
	Init("", "v1.0.0", "", t.TempDir())

	if SendDonate(1) {
		t.Fatal("SendDonate() = true with empty AppName")
	}
	if resp := postDonation(newDonationRouter(db)); resp.Code != http.StatusInternalServerError {
		t.Fatalf("donate status = %d, want 500", resp.Code)
	}
	report(db)
	if calls.Load() != 0 {
		t.Fatalf("upstream calls = %d, want 0", calls.Load())
	}
}
