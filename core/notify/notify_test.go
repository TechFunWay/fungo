package notify

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/sysconfig"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type notifyEnv struct {
	engine *gin.Engine
	db     *gorm.DB
}

func newNotifyEnv(t *testing.T) *notifyEnv {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&Channel{}, &Outbox{}, &Delivery{}, &Prefs{}, &database.SystemConfig{}, &database.User{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	// 种子配置（含渠道加密密钥的 DefaultFunc 求值落库）。
	if err := sysconfig.InitDefaultConfigs(db); err != nil {
		t.Fatalf("seed configs: %v", err)
	}

	gin.SetMode(gin.TestMode)
	g := gin.New()
	api := g.Group("/api")
	fakeAuth := func(c *gin.Context) {
		c.Set("userID", uint(7))
		c.Next()
	}
	auth := api.Group("", fakeAuth)
	admin := api.Group("", fakeAuth)
	RegisterRoutes(auth, admin, db)
	return &notifyEnv{engine: g, db: db}
}

func (e *notifyEnv) do(t *testing.T, method, path, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	e.engine.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

// mustSealIM 把一个 HTTP 机器人配置加密成渠道可落库的密文。
func mustSealIM(t *testing.T, db *gorm.DB, cfg imConfig) string {
	t.Helper()
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	enc, err := sealChannelConfig(db, raw)
	if err != nil {
		t.Fatal(err)
	}
	return enc
}

func TestSendInAppCreatesOutboxAndDelivery(t *testing.T) {
	env := newNotifyEnv(t)
	ob, err := Send(env.db, 3, 7, "chore.overdue", "拖地逾期", "今天轮到你拖地", "chore_occurrence:9", SendOptions{})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if ob.ID == 0 || ob.Seq != 1 {
		t.Fatalf("outbox = %+v", ob)
	}
	var d Delivery
	if err := env.db.Where("outbox_id = ?", ob.ID).First(&d).Error; err != nil {
		t.Fatalf("delivery missing: %v", err)
	}
	if d.ChannelType != ChannelInApp || d.Status != StatusSent || d.SentAt == nil {
		t.Fatalf("inapp delivery = %+v", d)
	}
}

func TestThrottleMergesIntoOneOutbox(t *testing.T) {
	env := newNotifyEnv(t)
	opts := SendOptions{ThrottleAnchor: "2026-11-29"}
	first, _ := Send(env.db, 1, 7, "chore.overdue", "拖地逾期", "第 1 次", "", opts)
	second, _ := Send(env.db, 1, 7, "chore.overdue", "拖地逾期", "第 2 次", "", opts)
	if first.ID != second.ID {
		t.Fatalf("throttle must merge into one outbox: %d vs %d", first.ID, second.ID)
	}
	if second.Seq != 2 || !strings.Contains(second.Body, "已合并 2 次") {
		t.Fatalf("merged body broken: seq=%d body=%q", second.Seq, second.Body)
	}
	var count int64
	env.db.Model(&Outbox{}).Where("user_id = 7").Count(&count)
	if count != 1 {
		t.Fatalf("outbox rows = %d, want 1", count)
	}
}

func TestPrefOffSuppressesInApp(t *testing.T) {
	env := newNotifyEnv(t)
	if err := env.db.Create(&Prefs{UserID: 7, EventKey: "chore.overdue", Channel: ChannelInApp, Enabled: false}).Error; err != nil {
		t.Fatalf("seed pref: %v", err)
	}
	if _, err := Send(env.db, 1, 7, "chore.overdue", "t", "b", "", SendOptions{}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	var count int64
	env.db.Model(&Delivery{}).Count(&count)
	if count != 0 {
		t.Fatalf("inapp delivery created despite pref off: %d", count)
	}
}

func TestWebhookDeliveryRoundtrip(t *testing.T) {
	var gotBody string
	var gotSecret string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, r.ContentLength)
		_, _ = r.Body.Read(buf)
		gotBody = string(buf)
		gotSecret = r.Header.Get("X-Notify-Secret")
		w.WriteHeader(200)
	}))
	defer srv.Close()

	env := newNotifyEnv(t)
	enc := mustSealIM(t, env.db, imConfig{URL: srv.URL, Secret: "hush"})
	ch := Channel{UserID: 7, Type: ChannelWebhook, Name: "家里钩子", ConfigEnc: enc, Enabled: true}
	if err := env.db.Create(&ch).Error; err != nil {
		t.Fatalf("seed channel: %v", err)
	}
	if _, err := Send(env.db, 2, 7, "points.reward.approved", "兑换通过", "冰淇淋换好了", "point_redemption:5", SendOptions{}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	var d Delivery
	if err := env.db.Where("channel_type = ?", ChannelWebhook).First(&d).Error; err != nil {
		t.Fatalf("webhook delivery missing: %v", err)
	}
	if d.Status != StatusSent || d.SentAt == nil {
		t.Fatalf("webhook delivery = %+v", d)
	}
	if gotSecret != "hush" {
		t.Fatalf("secret header = %q", gotSecret)
	}
	var payload map[string]interface{}
	if json.Unmarshal([]byte(gotBody), &payload) != nil || payload["title"] != "兑换通过" {
		t.Fatalf("payload broken: %s", gotBody)
	}
}

func TestWebhook4xxFailsFast(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	env := newNotifyEnv(t)
	enc := mustSealIM(t, env.db, imConfig{URL: srv.URL})
	ch := Channel{UserID: 7, Type: ChannelWebhook, ConfigEnc: enc, Enabled: true}
	env.db.Create(&ch)
	Send(env.db, 1, 7, "chore.overdue", "t", "b", "", SendOptions{})
	var d Delivery
	env.db.Where("channel_type = ?", ChannelWebhook).First(&d)
	if d.Status != StatusFailed || d.NextRetryAt != nil {
		t.Fatalf("4xx must fail fast: %+v", d)
	}
	if !strings.Contains(d.LastError, "4xx") {
		t.Fatalf("last_error = %q", d.LastError)
	}
}

func TestWebhook5xxRetriesAndRecovers(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(500)
			return
		}
		w.WriteHeader(200)
	}))
	defer srv.Close()
	env := newNotifyEnv(t)
	enc := mustSealIM(t, env.db, imConfig{URL: srv.URL})
	ch := Channel{UserID: 7, Type: ChannelWebhook, ConfigEnc: enc, Enabled: true}
	env.db.Create(&ch)
	Send(env.db, 1, 7, "chore.overdue", "t", "b", "", SendOptions{})
	var d Delivery
	env.db.Where("channel_type = ?", ChannelWebhook).First(&d)
	if d.Status != StatusPending || d.NextRetryAt == nil {
		t.Fatalf("5xx must schedule retry: %+v", d)
	}
	// 到点重投（测试直接调 RetryDue，不等 5 分钟）：把 next_retry_at 拨到过去。
	past := time.Now().Add(-time.Minute)
	d.NextRetryAt = &past
	env.db.Save(&d)
	if n := RetryDue(env.db); n != 1 {
		t.Fatalf("RetryDue processed %d, want 1", n)
	}
	env.db.First(&d)
	if d.Status != StatusSent || calls.Load() != 2 {
		t.Fatalf("retry did not recover: %+v calls=%d", d, calls.Load())
	}
}

func TestRetryPendingNullNextRetryAfterRestart(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	env := newNotifyEnv(t)
	enc := mustSealIM(t, env.db, imConfig{URL: srv.URL})
	ch := Channel{UserID: 7, Type: ChannelWebhook, Name: "hook", ConfigEnc: enc, Enabled: true}
	if err := env.db.Create(&ch).Error; err != nil {
		t.Fatal(err)
	}
	ob := Outbox{SpaceID: 1, UserID: 7, EventKey: "chore.overdue", Title: "t", Body: "b", Seq: 1}
	if err := env.db.Create(&ob).Error; err != nil {
		t.Fatal(err)
	}
	// 模拟首次投递落库后进程崩溃：pending 且 next_retry_at 为 NULL。
	d := Delivery{OutboxID: ob.ID, UserID: 7, ChannelID: ch.ID, ChannelType: ChannelWebhook,
		Status: StatusPending, Attempts: 1}
	if err := env.db.Create(&d).Error; err != nil {
		t.Fatal(err)
	}
	if n := RetryDue(env.db); n != 1 {
		t.Fatalf("RetryDue processed %d, want 1", n)
	}
	var got Delivery
	if err := env.db.First(&got, d.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusSent || got.SentAt == nil {
		t.Fatalf("pending NULL next_retry_at should be retried: %+v", got)
	}
}

func TestRetryRespectsPrefsAndChannelEnabled(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	newDelivery := func(t *testing.T, env *notifyEnv, ch Channel, eventKey string) Delivery {
		t.Helper()
		ob := Outbox{SpaceID: 1, UserID: 7, EventKey: eventKey, Title: "t", Body: "b", Seq: 1}
		if err := env.db.Create(&ob).Error; err != nil {
			t.Fatal(err)
		}
		past := time.Now().Add(-time.Minute)
		d := Delivery{OutboxID: ob.ID, UserID: 7, ChannelID: ch.ID, ChannelType: ch.Type,
			Status: StatusPending, Attempts: 2, NextRetryAt: &past}
		if err := env.db.Create(&d).Error; err != nil {
			t.Fatal(err)
		}
		return d
	}

	t.Run("pref off", func(t *testing.T) {
		env := newNotifyEnv(t)
		enc := mustSealIM(t, env.db, imConfig{URL: srv.URL})
		ch := Channel{UserID: 7, Type: ChannelWebhook, Name: "hook", ConfigEnc: enc, Enabled: true}
		if err := env.db.Create(&ch).Error; err != nil {
			t.Fatal(err)
		}
		if err := env.db.Create(&Prefs{UserID: 7, EventKey: "chore.overdue", Channel: ChannelWebhook, Enabled: false}).Error; err != nil {
			t.Fatal(err)
		}
		d := newDelivery(t, env, ch, "chore.overdue")
		if n := RetryDue(env.db); n != 0 {
			t.Fatalf("RetryDue processed %d, want 0", n)
		}
		var got Delivery
		env.db.First(&got, d.ID)
		if got.Status != StatusSkipped || got.NextRetryAt != nil {
			t.Fatalf("pref off should skip retry: %+v", got)
		}
	})

	t.Run("channel disabled", func(t *testing.T) {
		env := newNotifyEnv(t)
		enc := mustSealIM(t, env.db, imConfig{URL: srv.URL})
		ch := Channel{UserID: 7, Type: ChannelWebhook, Name: "hook", ConfigEnc: enc, Enabled: true}
		if err := env.db.Create(&ch).Error; err != nil {
			t.Fatal(err)
		}
		if err := env.db.Model(&Channel{}).Where("id = ?", ch.ID).Update("enabled", false).Error; err != nil {
			t.Fatal(err)
		}
		d := newDelivery(t, env, ch, "points.reward.approved")
		if n := RetryDue(env.db); n != 0 {
			t.Fatalf("RetryDue processed %d, want 0", n)
		}
		var got Delivery
		env.db.First(&got, d.ID)
		if got.Status != StatusSkipped {
			t.Fatalf("disabled channel should skip retry: %+v", got)
		}
	})
	if calls.Load() != 0 {
		t.Fatalf("skipped deliveries must not call webhook, calls=%d", calls.Load())
	}
}

func TestWebhookRetriesMaxThreeAttempts(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	env := newNotifyEnv(t)
	enc := mustSealIM(t, env.db, imConfig{URL: srv.URL})
	ch := Channel{UserID: 7, Type: ChannelWebhook, ConfigEnc: enc, Enabled: true}
	if err := env.db.Create(&ch).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := Send(env.db, 1, 7, "chore.overdue", "t", "b", "", SendOptions{}); err != nil {
		t.Fatal(err)
	}
	var d Delivery
	if err := env.db.Where("channel_type = ?", ChannelWebhook).First(&d).Error; err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 || d.Status != StatusPending {
		t.Fatalf("first attempt = %d, delivery=%+v", calls.Load(), d)
	}
	for attempt := 2; attempt <= 3; attempt++ {
		past := time.Now().Add(-time.Minute)
		d.NextRetryAt = &past
		if err := env.db.Save(&d).Error; err != nil {
			t.Fatal(err)
		}
		if n := RetryDue(env.db); n != 1 {
			t.Fatalf("attempt %d: RetryDue processed %d, want 1", attempt, n)
		}
		if calls.Load() != int64(attempt) {
			t.Fatalf("attempt %d: calls=%d", attempt, calls.Load())
		}
		var checked Delivery
		if err := env.db.First(&checked, d.ID).Error; err != nil {
			t.Fatal(err)
		}
		d = checked
		if attempt < 3 && d.Status != StatusPending {
			t.Fatalf("attempt %d should stay pending: %+v", attempt, d)
		}
	}
	if d.Status != StatusFailed || d.Attempts != 3 || d.NextRetryAt != nil {
		t.Fatalf("after max attempts: %+v", d)
	}
	if n := RetryDue(env.db); n != 0 {
		t.Fatalf("failed delivery must not be retried again: %d", n)
	}
}

func TestChannelConfigEncryptedAtRest(t *testing.T) {
	env := newNotifyEnv(t)
	code, body := env.do(t, http.MethodPost, "/api/notifications/channels",
		`{"type":"webhook","name":"钩","url":"https://example.com/hook?token=TOPSECRET"}`)
	if code != http.StatusOK {
		t.Fatalf("create channel = %d %s", code, body)
	}
	var row Channel
	if err := env.db.First(&row).Error; err != nil {
		t.Fatalf("channel row: %v", err)
	}
	if strings.Contains(row.ConfigEnc, "TOPSECRET") || strings.Contains(row.ConfigEnc, "example.com") {
		t.Fatal("channel config stored in plaintext")
	}
	// 编辑回填：GET 渠道能看到解密后的 config。
	code, body = env.do(t, http.MethodGet, "/api/notifications/channels", "")
	if code != http.StatusOK || !strings.Contains(body, "TOPSECRET") {
		t.Fatalf("decrypted backfill missing: %d %s", code, body)
	}
	// 站内通知列表不外泄渠道配置。
	code, body = env.do(t, http.MethodGet, "/api/notifications", "")
	if code != http.StatusOK || strings.Contains(body, "TOPSECRET") {
		t.Fatalf("notifications leak config: %d %s", code, body)
	}
}

func TestReadOwnNotificationOnly(t *testing.T) {
	env := newNotifyEnv(t)
	ob, _ := Send(env.db, 1, 7, "chore.overdue", "t", "b", "", SendOptions{})
	code, _ := env.do(t, http.MethodPatch, "/api/notifications/"+itoa64(ob.ID)+"/read", "")
	if code != http.StatusOK {
		t.Fatalf("read = %d", code)
	}
	if code, _ := env.do(t, http.MethodPatch, "/api/notifications/999999/read", ""); code != http.StatusNotFound {
		t.Fatal("reading a non-existent notice must 404")
	}
}

func itoa64(v uint) string {
	b, _ := json.Marshal(v)
	return string(b)
}
