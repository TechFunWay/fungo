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
	opts := Options{RateLimit: 100}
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
	opts := Options{Sender: sender, RateLimit: 100, OTPCooldown: 30 * time.Second}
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
	if _, err := CreateOTP(db, Options{}, "reset", "a@example.com", "3.3.3.3"); !errors.Is(err, ErrSenderMissing) {
		t.Fatalf("missing sender = %v", err)
	}
	sender := &fakeSender{err: errors.New("smtp down")}
	if _, err := CreateOTP(db, Options{Sender: sender, RateLimit: 100}, "reset", "a@example.com", "3.3.3.3"); err == nil {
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
	opts := Options{Sender: sender, RateLimit: 100, OTPCooldown: time.Millisecond}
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
	opts := Options{RateLimit: 1}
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
	opts := Options{Sender: sender, RateLimit: 100}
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
	RegisterRoutes(group, db, Options{Sender: sender, RateLimit: 1})
	if w := doReqWith(limited, http.MethodPost, "/api/captcha/image", `{"scene":"signup"}`); w.Code != http.StatusOK {
		t.Fatalf("first = %d", w.Code)
	}
	if w := doReqWith(limited, http.MethodPost, "/api/captcha/image", `{"scene":"signup"}`); w.Code != http.StatusTooManyRequests {
		t.Fatalf("limited = %d", w.Code)
	}

	noSender := gin.New()
	RegisterRoutes(noSender.Group("/api"), db, Options{})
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
