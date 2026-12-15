package security

import (
	"net/http"
	"testing"
	"time"

	"github.com/TechFunWay/fungo/core/database"
)

func TestForgotFlowFailureLockAndSuccessClear(t *testing.T) {
	db := newTestDB(t)
	if err := db.AutoMigrate(&database.SystemConfig{}); err != nil {
		t.Fatalf("migrate system_configs: %v", err)
	}
	for k, v := range map[string]string{"login_lock_threshold": "2", "login_lock_minutes": "15"} {
		if err := db.Create(&database.SystemConfig{UserID: 0, Key: k, Value: v}).Error; err != nil {
			t.Fatalf("seed config %s: %v", k, err)
		}
	}
	u := seedUser(t, db, "alice")
	if err := SetSecurityQuestions(db, u.ID, "q1", "a1", "q2", "a2", "q3", "a3"); err != nil {
		t.Fatal(err)
	}
	r := newTestRouter(t, db)
	wrong := jsonBody{"username": "alice", "answer1": "x", "answer2": "y", "answer3": "z"}
	for i := 0; i < 2; i++ {
		w := doJSON(r.Protected, http.MethodPost, "/api/security/forgot/verify", "", wrong)
		if w.Code != http.StatusBadRequest || decodeBody(t, w)["message"] != "安全问题验证失败" {
			t.Fatalf("failure %d: HTTP %d %s", i+1, w.Code, w.Body.String())
		}
	}
	good := jsonBody{"username": "alice", "answer1": "a1", "answer2": "a2", "answer3": "a3"}
	w := doJSON(r.Protected, http.MethodPost, "/api/security/forgot/verify", "", good)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("locked verify: HTTP %d %s", w.Code, w.Body.String())
	}
	if w.Header().Get("Retry-After") == "" {
		t.Fatal("locked response missing Retry-After")
	}
	reset := jsonBody{"username": "alice", "answer1": "a1", "answer2": "a2", "answer3": "a3", "new_password": "NewPass-123"}
	if w := doJSON(r.Protected, http.MethodPost, "/api/security/forgot/reset", "", reset); w.Code != http.StatusTooManyRequests {
		t.Fatalf("locked reset: HTTP %d %s", w.Code, w.Body.String())
	}

	// 锁过期后允许重试；正确验证成功应清空失败计数。
	if err := db.Model(&SecurityAnswerAttempt{}).Where("username = ?", "alice").
		Update("locked_until", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	if w := doJSON(r.Protected, http.MethodPost, "/api/security/forgot/verify", "", good); w.Code != http.StatusOK {
		t.Fatalf("verify after lock expiry: HTTP %d %s", w.Code, w.Body.String())
	}
	var count int64
	if err := db.Model(&SecurityAnswerAttempt{}).Where("username = ?", "alice").Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("success must clear attempts, rows=%d", count)
	}
}

// 失败计数不应把重置接口漏掉：reset 的答案错误同样累加并最终锁定。
func TestForgotResetFailuresCountTowardLock(t *testing.T) {
	db := newTestDB(t)
	if err := db.AutoMigrate(&database.SystemConfig{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&database.SystemConfig{UserID: 0, Key: "login_lock_threshold", Value: "2"}).Error; err != nil {
		t.Fatal(err)
	}
	u := seedUser(t, db, "alice")
	if err := SetSecurityQuestions(db, u.ID, "q1", "a1", "q2", "a2", "q3", "a3"); err != nil {
		t.Fatal(err)
	}
	r := newTestRouter(t, db)
	wrongReset := jsonBody{"username": "alice", "answer1": "x", "answer2": "y", "answer3": "z", "new_password": "NewPass-123"}
	for i := 0; i < 2; i++ {
		w := doJSON(r.Protected, http.MethodPost, "/api/security/forgot/reset", "", wrongReset)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("wrong reset %d: HTTP %d %s", i+1, w.Code, w.Body.String())
		}
	}
	goodVerify := jsonBody{"username": "alice", "answer1": "a1", "answer2": "a2", "answer3": "a3"}
	if w := doJSON(r.Protected, http.MethodPost, "/api/security/forgot/verify", "", goodVerify); w.Code != http.StatusTooManyRequests {
		t.Fatalf("verify after reset failures should be locked: HTTP %d %s", w.Code, w.Body.String())
	}
}

// md5-only 兼容协议必须能通过 HTTP 层；三个答案全空仍返回 400 提示。
func TestForgotRoutesAcceptMD5OnlyAnswers(t *testing.T) {
	db := newTestDB(t)
	u := seedUser(t, db, "alice")
	seedQuestions(t, db, u.ID,
		"q1", legacyHash(md5Hex("南京")), "q2", legacyHash(md5Hex("一中")), "q3", legacyHash(md5Hex("旺财")))
	r := newTestRouter(t, db)

	missing := jsonBody{"username": "alice"}
	if w := doJSON(r.Protected, http.MethodPost, "/api/security/forgot/verify", "", missing); w.Code != http.StatusBadRequest || decodeBody(t, w)["message"] != "请填写所有安全问题答案" {
		t.Fatalf("missing answers: HTTP %d %s", w.Code, w.Body.String())
	}

	md5Only := jsonBody{
		"username":    "alice",
		"answer1_md5": md5Hex("南京"),
		"answer2_md5": md5Hex("一中"),
		"answer3_md5": md5Hex("旺财"),
	}
	if w := doJSON(r.Protected, http.MethodPost, "/api/security/forgot/verify", "", md5Only); w.Code != http.StatusOK {
		t.Fatalf("md5-only verify: HTTP %d %s", w.Code, w.Body.String())
	}
	reset := jsonBody{
		"username":     "alice",
		"answer1_md5":  md5Hex("南京"),
		"answer2_md5":  md5Hex("一中"),
		"answer3_md5":  md5Hex("旺财"),
		"new_password": "Reset-Pass-9",
	}
	if w := doJSON(r.Protected, http.MethodPost, "/api/security/forgot/reset", "", reset); w.Code != http.StatusOK {
		t.Fatalf("md5-only reset: HTTP %d %s", w.Code, w.Body.String())
	}
	if _, ok := loadUserByUsername(t, db, "alice"); !ok {
		t.Fatal("alice missing")
	}
}

func TestForgotRoutesUniformErrorsForMissingAccountAndQuestion(t *testing.T) {
	db := newTestDB(t)
	seedUser(t, db, "noquestions")
	r := newTestRouter(t, db)
	payload := jsonBody{"username": "ghost", "answer1": "a", "answer2": "b", "answer3": "c"}
	ghost := doJSON(r.Protected, http.MethodPost, "/api/security/forgot/verify", "", payload)
	payload["username"] = "noquestions"
	noq := doJSON(r.Protected, http.MethodPost, "/api/security/forgot/verify", "", payload)
	if ghost.Code != http.StatusBadRequest || noq.Code != http.StatusBadRequest {
		t.Fatalf("status ghost=%d noq=%d", ghost.Code, noq.Code)
	}
	if decodeBody(t, ghost)["message"] != decodeBody(t, noq)["message"] || decodeBody(t, ghost)["message"] != "安全问题验证失败" {
		t.Fatalf("messages leaked distinction: ghost=%s noq=%s", ghost.Body.String(), noq.Body.String())
	}
}

func TestVerifyAndResetPasswordRotatesAPIKey(t *testing.T) {
	db := newTestDB(t)
	u := seedUser(t, db, "alice")
	u.APIKey = "sg_old_key"
	if err := db.Model(&database.User{}).Where("id = ?", u.ID).Update("api_key", u.APIKey).Error; err != nil {
		t.Fatal(err)
	}
	if err := SetSecurityQuestions(db, u.ID, "q1", "a1", "q2", "a2", "q3", "a3"); err != nil {
		t.Fatal(err)
	}
	if err := VerifyAndResetPassword(db, "alice", "a1", "a2", "a3", "", "", "", "NewPass-123"); err != nil {
		t.Fatalf("reset: %v", err)
	}
	after := loadUser(t, db, "alice")
	if after.APIKey == "" || after.APIKey == "sg_old_key" {
		t.Fatalf("reset password must rotate api key: %q", after.APIKey)
	}
}

func TestCleanupSecurityAnswerAttempts(t *testing.T) {
	db := newTestDB(t)
	old := SecurityAnswerAttempt{Username: "old-user", Failures: 1, LastFailedAt: time.Now().AddDate(0, 0, -40)}
	if err := db.Create(&old).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&old).UpdateColumn("updated_at", time.Now().AddDate(0, 0, -40)).Error; err != nil {
		t.Fatal(err)
	}
	if err := cleanupSecurityAnswerAttempts(db, time.Now()); err != nil {
		t.Fatal(err)
	}
	var count int64
	db.Model(&SecurityAnswerAttempt{}).Where("username = ?", "old-user").Count(&count)
	if count != 0 {
		t.Fatalf("old attempt rows not cleaned: %d", count)
	}
}
