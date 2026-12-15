package captcha

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type fakeSender struct {
	code   string
	target string
	scene  string
	err    error
	calls  int
}

func (f *fakeSender) Send(_ context.Context, target, code, scene string) error {
	f.calls++
	f.target, f.code, f.scene = target, code, scene
	return f.err
}

func newCaptchaEnv(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&Challenge{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

func knownChallenge(t *testing.T, db *gorm.DB, kind, scene, target, ip, code string) Challenge {
	t.Helper()
	row, err := create(db, normalize(Options{}), kind, scene, target, ip, code)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	return row
}

// 挑战 ID 来自客户端：OTP 挑战不能被当作图形码通过，否则攻击者给
// 自己发一条 OTP、拿它的 ID 就能过任意业务里的图形码校验。
func TestVerifyRejectsOTPChallengeID(t *testing.T) {
	db := newCaptchaEnv(t)
	row := knownChallenge(t, db, KindOTP, "login", "a@example.com", "", "123456")
	if err := Verify(db, row.ID, "123456"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("OTP 挑战不应通过图形码校验，得到 %v", err)
	}
}

func TestImageCreateAndRender(t *testing.T) {
	db := newCaptchaEnv(t)
	opts := Options{RateLimit: 100, AllowedScenes: []string{"login"}}
	challenge, err := CreateImage(db, opts, "login", "1.2.3.4")
	if err != nil {
		t.Fatalf("CreateImage: %v", err)
	}
	if challenge.ID == 0 || len(challenge.PNG) == 0 || !challenge.ExpiresAt.After(time.Now()) {
		t.Fatalf("challenge = %+v", challenge)
	}
	img, err := png.Decode(bytes.NewReader(challenge.PNG))
	if err != nil {
		t.Fatalf("png decode: %v", err)
	}
	if img.Bounds().Dx() != 200 || img.Bounds().Dy() != 64 {
		t.Fatalf("bounds = %v", img.Bounds())
	}
	var row Challenge
	if err := db.First(&row, challenge.ID).Error; err != nil {
		t.Fatalf("row: %v", err)
	}
	if row.Kind != KindImage || row.CodeHash == "" || row.Salt == "" || row.MaxAttempts != defaultMaxAttempts {
		t.Fatalf("row = %+v", row)
	}
}

func TestVerifyOnceAndAttempts(t *testing.T) {
	db := newCaptchaEnv(t)
	row := knownChallenge(t, db, KindImage, "login", "", "1.1.1.1", "ABCDE")
	if err := Verify(db, row.ID, " abcde "); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if err := Verify(db, row.ID, "ABCDE"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("verify twice = %v", err)
	}

	row = knownChallenge(t, db, KindImage, "login", "", "1.1.1.1", "ABCDE")
	for i := 0; i < 4; i++ {
		if err := Verify(db, row.ID, "WRONG"); !errors.Is(err, ErrInvalid) {
			t.Fatalf("wrong %d = %v", i, err)
		}
	}
	if err := Verify(db, row.ID, "WRONG"); !errors.Is(err, ErrTooManyAttempts) {
		t.Fatalf("max attempts = %v", err)
	}

	row = knownChallenge(t, db, KindImage, "login", "", "1.1.1.1", "ABCDE")
	if err := db.Model(&Challenge{}).Where("id = ?", row.ID).
		Update("expires_at", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	if err := Verify(db, row.ID, "ABCDE"); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired = %v", err)
	}
	if err := Verify(db, 9999, "ABCDE"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown id = %v", err)
	}
}

func TestOTPFlow(t *testing.T) {
	db := newCaptchaEnv(t)
	sender := &fakeSender{}
	opts := Options{Sender: sender, RateLimit: 100, OTPCooldown: 30 * time.Second, AllowedScenes: []string{"reset"}}
	challenge, err := CreateOTP(db, opts, "reset", "a@example.com", "2.2.2.2")
	if err != nil {
		t.Fatalf("CreateOTP: %v", err)
	}
	if sender.calls != 1 || sender.target != "a@example.com" || sender.scene != "reset" ||
		len(sender.code) != 6 || challenge.ID == 0 {
		t.Fatalf("sender = %+v challenge = %+v", sender, challenge)
	}
	if err := VerifyOTP(db, "reset", "a@example.com", wrongCode(sender.code)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("wrong otp = %v", err)
	}
	if err := VerifyOTP(db, "reset", "a@example.com", sender.code); err != nil {
		t.Fatalf("VerifyOTP: %v", err)
	}
	if err := VerifyOTP(db, "reset", "a@example.com", sender.code); !errors.Is(err, ErrInvalid) {
		t.Fatalf("otp reuse = %v", err)
	}
	if _, err := CreateOTP(db, opts, "reset", "a@example.com", "2.2.2.2"); !errors.Is(err, ErrTooManyRequests) {
		t.Fatalf("cooldown = %v", err)
	}
	if _, err := CreateOTP(db, opts, "reset", "b@example.com", "2.2.2.2"); err != nil {
		t.Fatalf("other target: %v", err)
	}
}

func TestOTPSenderMissingAndFailure(t *testing.T) {
	db := newCaptchaEnv(t)
	if _, err := CreateOTP(db, Options{AllowedScenes: []string{"reset"}}, "reset", "a@example.com", "3.3.3.3"); !errors.Is(err, ErrSenderMissing) {
		t.Fatalf("missing sender = %v", err)
	}
	sender := &fakeSender{err: errors.New("smtp down")}
	if _, err := CreateOTP(db, Options{Sender: sender, RateLimit: 100, AllowedScenes: []string{"reset"}}, "reset", "a@example.com", "3.3.3.3"); err == nil {
		t.Fatal("send failure should return error")
	}
	var count int64
	db.Model(&Challenge{}).Where("target = ?", "a@example.com").Count(&count)
	if count != 0 {
		t.Fatalf("failed send left rows = %d", count)
	}
}

func TestOTPResendInvalidatesOldCode(t *testing.T) {
	db := newCaptchaEnv(t)
	sender := &fakeSender{}
	opts := Options{Sender: sender, RateLimit: 100, OTPCooldown: time.Millisecond, AllowedScenes: []string{"bind"}}
	if _, err := CreateOTP(db, opts, "bind", "c@example.com", "4.4.4.4"); err != nil {
		t.Fatal(err)
	}
	oldCode := sender.code
	time.Sleep(5 * time.Millisecond)
	if _, err := CreateOTP(db, opts, "bind", "c@example.com", "4.4.4.4"); err != nil {
		t.Fatal(err)
	}
	if err := VerifyOTP(db, "bind", "c@example.com", oldCode); err == nil {
		t.Fatal("old otp should be invalid after resend")
	}
	if err := VerifyOTP(db, "bind", "c@example.com", sender.code); err != nil {
		t.Fatalf("new otp = %v", err)
	}
}

func TestRateLimit(t *testing.T) {
	db := newCaptchaEnv(t)
	opts := Options{RateLimit: 1, AllowedScenes: []string{"login", "register"}}
	if _, err := CreateImage(db, opts, "login", "5.5.5.5"); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateImage(db, opts, "login", "5.5.5.5"); !errors.Is(err, ErrTooManyRequests) {
		t.Fatalf("rate limit = %v", err)
	}
	if _, err := CreateImage(db, opts, "register", "5.5.5.5"); err != nil {
		t.Fatalf("other scene: %v", err)
	}
	if _, err := CreateImage(db, opts, "login", "6.6.6.6"); err != nil {
		t.Fatalf("other ip: %v", err)
	}
}

func TestCleanup(t *testing.T) {
	db := newCaptchaEnv(t)
	old := knownChallenge(t, db, KindImage, "login", "", "7.7.7.7", "ABCDE")
	db.Model(&Challenge{}).Where("id = ?", old.ID).
		Update("expires_at", time.Now().Add(-48*time.Hour))
	if deleted := Cleanup(db); deleted != 1 {
		t.Fatalf("cleanup = %d", deleted)
	}
}

func TestHTTPRoutes(t *testing.T) {
	db := newCaptchaEnv(t)
	sender := &fakeSender{}
	opts := Options{Sender: sender, RateLimit: 100, AllowedScenes: []string{"login", "reset", "signup"}}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	api := r.Group("/api")
	RegisterRoutes(api, db, opts)

	body := doJSON(t, r, http.MethodPost, "/api/captcha/image", `{"scene":"login"}`)
	if !strings.Contains(body, "data:image/png;base64,") || !strings.Contains(body, `"id"`) {
		t.Fatalf("image = %s", body)
	}
	if w := doReq(r, http.MethodPost, "/api/captcha/image", `{"scene":"bad scene"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("bad scene = %d", w.Code)
	}
	otp := doJSON(t, r, http.MethodPost, "/api/captcha/otp", `{"scene":"reset","target":"a@example.com"}`)
	if !strings.Contains(otp, "expires_in") || sender.calls != 1 {
		t.Fatalf("otp = %s calls=%d", otp, sender.calls)
	}
	if w := doReq(r, http.MethodPost, "/api/captcha/otp", `{"scene":"reset","target":""}`); w.Code != http.StatusBadRequest {
		t.Fatalf("bad target = %d", w.Code)
	}

	limited := gin.New()
	group := limited.Group("/api")
	RegisterRoutes(group, db, Options{Sender: sender, RateLimit: 1, AllowedScenes: []string{"signup"}})
	if w := doReqWith(limited, http.MethodPost, "/api/captcha/image", `{"scene":"signup"}`); w.Code != http.StatusOK {
		t.Fatalf("first = %d", w.Code)
	}
	if w := doReqWith(limited, http.MethodPost, "/api/captcha/image", `{"scene":"signup"}`); w.Code != http.StatusTooManyRequests {
		t.Fatalf("limited = %d", w.Code)
	}

	noSender := gin.New()
	RegisterRoutes(noSender.Group("/api"), db, Options{AllowedScenes: []string{"reset"}})
	if w := doReqWith(noSender, http.MethodPost, "/api/captcha/otp", `{"scene":"reset","target":"a@example.com"}`); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("no sender = %d", w.Code)
	}
}

func TestSMTPSenderValidation(t *testing.T) {
	if _, err := NewSMTPSender(SMTPConfig{}); err == nil {
		t.Fatal("empty addr should fail")
	}
	if _, err := NewSMTPSender(SMTPConfig{Addr: "smtp.example.com:587", From: "bad@"}); err == nil {
		t.Fatal("bad from should fail")
	}
	if _, err := NewSMTPSender(SMTPConfig{Addr: "smtp.example.com:587", From: "App <no-reply@example.com>"}); err != nil {
		t.Fatalf("valid config: %v", err)
	}
}

func TestSceneAllowlistAndTargetValidation(t *testing.T) {
	db := newCaptchaEnv(t)
	sender := &fakeSender{}
	imageOpts := Options{RateLimit: 100, AllowedScenes: []string{"login"}}
	if _, err := CreateImage(db, imageOpts, "login", "1.1.1.1"); err != nil {
		t.Fatalf("allowed scene: %v", err)
	}
	if _, err := CreateImage(db, imageOpts, "register", "1.1.1.1"); !errors.Is(err, ErrInvalidScene) {
		t.Fatalf("disallowed scene = %v", err)
	}
	if _, err := CreateImage(db, Options{}, "login", "1.1.1.1"); !errors.Is(err, ErrInvalidScene) {
		t.Fatalf("default deny scene = %v", err)
	}

	otpOpts := Options{Sender: sender, RateLimit: 100, AllowedScenes: []string{"reset"}}
	if _, err := CreateOTP(db, otpOpts, "other", "a@example.com", "1.1.1.1"); !errors.Is(err, ErrInvalidScene) {
		t.Fatalf("otp disallowed scene = %v", err)
	}
	for _, bad := range []string{"", "bad target", "not-an-email", "a@example.com\r\nBcc:x@y.com", "-123", "123"} {
		if _, err := CreateOTP(db, otpOpts, "reset", bad, "1.1.1.1"); !errors.Is(err, ErrInvalidTarget) {
			t.Fatalf("target %q = %v, want ErrInvalidTarget", bad, err)
		}
	}
	if sender.calls != 0 {
		t.Fatalf("invalid target/scene must not send, calls=%d", sender.calls)
	}
	// 邮箱与手机号都应接受。
	if _, err := CreateOTP(db, otpOpts, "reset", "a@example.com", "1.1.1.1"); err != nil {
		t.Fatalf("email target: %v", err)
	}
	if _, err := CreateOTP(db, otpOpts, "reset", "+8613800138000", "1.1.1.1"); err != nil {
		t.Fatalf("phone target: %v", err)
	}
}

func TestHTTPRoutesRejectDisallowedSceneAndBadTarget(t *testing.T) {
	db := newCaptchaEnv(t)
	sender := &fakeSender{}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	RegisterRoutes(r.Group("/api"), db, Options{Sender: sender, RateLimit: 100, AllowedScenes: []string{"reset"}})
	if w := doReq(r, http.MethodPost, "/api/captcha/image", `{"scene":"login"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("disallowed image scene = %d %s", w.Code, w.Body.String())
	}
	if w := doReq(r, http.MethodPost, "/api/captcha/otp", `{"scene":"reset","target":"not-an-email"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("bad otp target = %d %s", w.Code, w.Body.String())
	}
	if sender.calls != 0 {
		t.Fatalf("bad requests must not send, calls=%d", sender.calls)
	}
}

func TestOTPSendFailureKeepsOldCode(t *testing.T) {
	db := newCaptchaEnv(t)
	sender := &fakeSender{}
	opts := Options{Sender: sender, RateLimit: 100, OTPCooldown: time.Millisecond, AllowedScenes: []string{"reset"}}
	if _, err := CreateOTP(db, opts, "reset", "a@example.com", "1.1.1.1"); err != nil {
		t.Fatalf("first otp: %v", err)
	}
	oldCode := sender.code
	time.Sleep(5 * time.Millisecond)
	sender.err = errors.New("smtp down")
	if _, err := CreateOTP(db, opts, "reset", "a@example.com", "1.1.1.1"); err == nil {
		t.Fatal("resend should fail")
	}
	if err := VerifyOTP(db, "reset", "a@example.com", oldCode); err != nil {
		t.Fatalf("send failure must leave old code valid: %v", err)
	}
}

func TestOTPConcurrentCooldownAllowsOneSend(t *testing.T) {
	db := newCaptchaEnv(t)
	sender := &fakeSender{}
	opts := Options{Sender: sender, RateLimit: 100, OTPCooldown: time.Hour, AllowedScenes: []string{"reset"}}
	const workers = 8
	start := make(chan struct{})
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, errs[i] = CreateOTP(db, opts, "reset", "a@example.com", "1.1.1.1")
		}(i)
	}
	close(start)
	wg.Wait()
	ok, limited := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrTooManyRequests):
			limited++
		default:
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if ok != 1 || limited != workers-1 {
		t.Fatalf("concurrent otp ok=%d limited=%d, want 1/%d", ok, limited, workers-1)
	}
	if sender.calls != 1 {
		t.Fatalf("sender calls = %d, want 1", sender.calls)
	}
}

func TestVerifyAttemptsConcurrentRespectMax(t *testing.T) {
	db := newCaptchaEnv(t)
	row := knownChallenge(t, db, KindImage, "login", "", "1.1.1.1", "ABCDE")
	const workers = 20
	start := make(chan struct{})
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			errs[i] = Verify(db, row.ID, "WRONG")
		}(i)
	}
	close(start)
	wg.Wait()
	var current Challenge
	if err := db.First(&current, row.ID).Error; err != nil {
		t.Fatal(err)
	}
	if current.Attempts > current.MaxAttempts {
		t.Fatalf("attempts = %d exceeds max %d", current.Attempts, current.MaxAttempts)
	}
	invalid := 0
	for _, err := range errs {
		if errors.Is(err, ErrInvalid) {
			invalid++
		}
	}
	if invalid > current.MaxAttempts {
		t.Fatalf("invalid results = %d, exceeds max attempts %d", invalid, current.MaxAttempts)
	}
}

type fakeTTLSender struct {
	calls int
	code  string
	ttl   time.Duration
}

func (f *fakeTTLSender) Send(ctx context.Context, target, code, scene string) error {
	return f.SendWithTTL(ctx, target, code, scene, 0)
}

func (f *fakeTTLSender) SendWithTTL(_ context.Context, target, code, scene string, ttl time.Duration) error {
	f.calls++
	f.code = code
	f.ttl = ttl
	return nil
}

func TestOTPSenderReceivesConfiguredTTL(t *testing.T) {
	db := newCaptchaEnv(t)
	sender := &fakeTTLSender{}
	opts := Options{Sender: sender, RateLimit: 100, TTL: 90 * time.Second, AllowedScenes: []string{"reset"}}
	if _, err := CreateOTP(db, opts, "reset", "a@example.com", "1.1.1.1"); err != nil {
		t.Fatal(err)
	}
	if sender.ttl != 90*time.Second {
		t.Fatalf("sender ttl = %v, want 90s", sender.ttl)
	}
	if err := VerifyOTP(db, "reset", "a@example.com", sender.code); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if got := formatTTL(5 * time.Minute); got != "5 分钟" {
		t.Fatalf("formatTTL(5m) = %q", got)
	}
	if got := formatTTL(90 * time.Second); got != "1 分 30 秒" {
		t.Fatalf("formatTTL(90s) = %q", got)
	}
	if got := formatTTL(30 * time.Second); got != "30 秒" {
		t.Fatalf("formatTTL(30s) = %q", got)
	}
}

func TestCreateOTPContextCanceledDoesNotSendOrWrite(t *testing.T) {
	db := newCaptchaEnv(t)
	sender := &fakeSender{}
	opts := Options{Sender: sender, RateLimit: 100, AllowedScenes: []string{"reset"}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := CreateOTPContext(ctx, db, opts, "reset", "a@example.com", "1.1.1.1"); err == nil {
		t.Fatal("canceled context should fail")
	}
	if sender.calls != 0 {
		t.Fatalf("sender calls = %d, want 0", sender.calls)
	}
	var count int64
	db.Model(&Challenge{}).Count(&count)
	if count != 0 {
		t.Fatalf("rows = %d, want 0", count)
	}
}

func doReq(r *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	return doReqWith(r, method, path, body)
}

func doReqWith(r *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.RemoteAddr = "9.9.9.9:1234"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func doJSON(t *testing.T, r *gin.Engine, method, path, body string) string {
	t.Helper()
	w := doReq(r, method, path, body)
	if w.Code != http.StatusOK {
		t.Fatalf("%s %s = %d %s", method, path, w.Code, w.Body.String())
	}
	var out struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s: %v", w.Body.String(), err)
	}
	return string(out.Data)
}

func wrongCode(code string) string {
	if code == "000000" {
		return "111111"
	}
	return "000000"
}
