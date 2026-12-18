package user

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TechFunWay/fungo/core/auth"
	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/response"
	"github.com/TechFunWay/fungo/core/sysconfig"
	"github.com/gin-gonic/gin"
)

func legacyDoubleMD5(value string) string {
	first := md5.Sum([]byte(value))
	second := md5.Sum([]byte(hex.EncodeToString(first[:])))
	return hex.EncodeToString(second[:])
}

func TestValidateUsernameRules(t *testing.T) {
	valid := map[string]string{
		"alice":    "alice",
		" MyUser ": "myuser",
		"a.b-c_1":  "a.b-c_1",
		"worker01": "worker01",
	}
	for input, want := range valid {
		got, err := ValidateUsername(input)
		if err != nil || got != want {
			t.Fatalf("ValidateUsername(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
	for _, input := range []string{"", "   ", "a", strings.Repeat("a", 33)} {
		if _, err := ValidateUsername(input); !errors.Is(err, ErrUsernameLength) {
			t.Fatalf("ValidateUsername(%q) err = %v, want ErrUsernameLength", input, err)
		}
	}
	for _, input := range []string{"bad name", "坏名字", "abc$", "a\nb"} {
		if _, err := ValidateUsername(input); !errors.Is(err, ErrUsernameCharset) {
			t.Fatalf("ValidateUsername(%q) err = %v, want ErrUsernameCharset", input, err)
		}
	}
}

func TestRegisterRejectsInvalidUsernames(t *testing.T) {
	db := adminCreateDB(t)
	for _, bad := range []string{"   ", "a", strings.Repeat("x", 33), "bad name", "坏名字"} {
		if _, err := Register(db, bad, "password123", "s3cret"); err == nil {
			t.Fatalf("Register(%q) should fail", bad)
		}
	}
	var count int64
	if err := db.Model(&database.User{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("invalid usernames created %d users", count)
	}
	if _, err := Register(db, " NewUser ", "password123", "s3cret"); err != nil {
		t.Fatalf("valid register: %v", err)
	}
	var u database.User
	if err := db.Where("username = ?", "newuser").First(&u).Error; err != nil {
		t.Fatalf("stored username not normalized: %v", err)
	}
}

func TestFnOSProvisionValidatesUsernameAndSetsAdminSlot(t *testing.T) {
	db := setupUserSecurityTestDB(t)
	// 空库：第一个账号必须显式创建为超级管理员，飞牛登录不能悄悄开通。
	if _, err := LoginWithFnOS(db, FnOSIdentity{UserID: 900, Username: "first"}, userTestJWTSecret); !errors.Is(err, ErrFirstAdminRequired) {
		t.Fatalf("empty db fnos login err = %v, want ErrFirstAdminRequired", err)
	}
	var count int64
	db.Model(&database.User{}).Count(&count)
	if count != 0 {
		t.Fatalf("empty db fnos login created %d users", count)
	}
	if _, err := Register(db, "root", "password123", userTestJWTSecret); err != nil {
		t.Fatalf("register first admin: %v", err)
	}

	// 已有账号：跳过建号，落一条纯飞牛账号（role=user，无密码）。
	for _, identity := range []FnOSIdentity{
		{UserID: 901, Username: "x"},
		{UserID: 902, Username: "bad name"},
		{UserID: 903, Username: "First-Nas"},
	} {
		if _, err := LoginWithFnOS(db, identity, userTestJWTSecret); err != nil {
			t.Fatalf("fnos provision %q: %v", identity.Username, err)
		}
	}
	var fnosUsers []database.User
	if err := db.Where("fn_os_user_id IS NOT NULL").Find(&fnosUsers).Error; err != nil {
		t.Fatal(err)
	}
	if len(fnosUsers) != 3 {
		t.Fatalf("fnos users = %d, want 3", len(fnosUsers))
	}
	for _, u := range fnosUsers {
		if u.Role != "user" || u.Password != "" || u.SuperAdminSlot != nil {
			t.Fatalf("fnos-only account must be plain user without password: %+v", u)
		}
	}
	var u database.User
	if err := db.Where("fn_os_user_id = ?", 903).First(&u).Error; err != nil {
		t.Fatal(err)
	}
	if u.Username != "first-nas" {
		t.Fatalf("fnos username = %q, want first-nas", u.Username)
	}
}

func TestBindFnOSRegisterValidatesAndSetsAdminSlot(t *testing.T) {
	db := setupUserSecurityTestDB(t)
	identity := FnOSIdentity{UserID: 910, Username: "nas-user"}
	for _, bad := range []string{"   ", "x", "bad name", strings.Repeat("a", 33)} {
		if _, err := BindFnOSAccount(db, identity, bad, "", "register", userTestJWTSecret); err == nil {
			t.Fatalf("bind-register(%q) should fail", bad)
		}
	}
	result, err := BindFnOSAccount(db, identity, "NewAdmin", "", "register", userTestJWTSecret)
	if err != nil {
		t.Fatalf("bind-register: %v", err)
	}
	if result["token"] == nil {
		t.Fatalf("no token in result: %v", result)
	}
	var u database.User
	if err := db.Where("username = ?", "newadmin").First(&u).Error; err != nil {
		t.Fatal(err)
	}
	if u.Role != "admin" || u.SuperAdminSlot == nil || *u.SuperAdminSlot != 1 {
		t.Fatalf("bind-register first account must occupy admin slot: %+v", u)
	}
}

func TestFnOSConcurrentFirstProvisionKeepsSingleAdmin(t *testing.T) {
	db := setupUserSecurityTestDB(t)
	identities := []FnOSIdentity{
		{UserID: 921, Username: "first-a"},
		{UserID: 922, Username: "first-b"},
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, identity := range identities {
		wg.Add(1)
		go func(identity FnOSIdentity) {
			defer wg.Done()
			<-start
			_, _ = LoginWithFnOS(db, identity, userTestJWTSecret)
		}(identity)
	}
	close(start)
	wg.Wait()
	var admins, slots int64
	if err := db.Model(&database.User{}).Where("role = ? AND status = ?", "admin", 1).Count(&admins).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&database.User{}).Where("super_admin_slot = ?", 1).Count(&slots).Error; err != nil {
		t.Fatal(err)
	}
	if admins > 1 {
		t.Fatalf("concurrent first provision created %d admins", admins)
	}
	if admins >= 1 && slots != 1 {
		t.Fatalf("admin exists but slot count = %d", slots)
	}
}

func TestLegacyLongPasswordLoginDoesNotFailRehash(t *testing.T) {
	db := setupUserSecurityTestDB(t)
	longPassword := strings.Repeat("p", 80)
	stored := legacyDoubleMD5(longPassword)
	if err := db.Create(&database.User{
		Username: "longpass", Password: stored, Role: "user", Status: 1, AuthVersion: 1,
	}).Error; err != nil {
		t.Fatal(err)
	}
	result, err := Login(db, "longpass", longPassword, "", "secret")
	if err != nil {
		t.Fatalf("long legacy password login failed: %v", err)
	}
	if result["token"] == nil {
		t.Fatal("login did not issue token")
	}
	var u database.User
	if err := db.Where("username = ?", "longpass").First(&u).Error; err != nil {
		t.Fatal(err)
	}
	if u.Password != stored {
		t.Fatal("overlong legacy password should skip bcrypt upgrade")
	}
	if _, err := Login(db, "longpass", "wrong-password", "", "secret"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong password = %v", err)
	}

	// 飞牛绑定路径同样不能因为 72 字节上限拒绝已验证通过的历史密码。
	if err := db.Create(&database.User{
		Username: "legacybind", Password: legacyDoubleMD5(longPassword), Role: "user", Status: 1, AuthVersion: 1,
	}).Error; err != nil {
		t.Fatal(err)
	}
	identity := FnOSIdentity{UserID: 930, Username: "nas-long"}
	if _, err := BindFnOSAccount(db, identity, "legacybind", longPassword, "bind", "secret"); err != nil {
		t.Fatalf("long legacy password bind failed: %v", err)
	}
}

func TestBindFnOSPasswordFailuresUseLoginGuard(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := setupUserSecurityTestDB(t)
	if err := sysconfig.UpdateConfig(db, LoginLockThresholdKey, "2", 0); err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword("correct-password")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&database.User{
		Username: "victim", Password: hash, Role: "user", Status: 1, AuthVersion: 1,
	}).Error; err != nil {
		t.Fatal(err)
	}
	identity := FnOSIdentity{UserID: 940, Username: "nas-binder"}
	ticket, err := storeFnOSTicket(identity)
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.POST("/bind", handleFnOSBind(db, ""))
	doBind := func(password string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/bind", bytes.NewBufferString(
			`{"mode":"bind","username":"victim","password":"`+password+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-FnOS-Ticket", ticket)
		req.RemoteAddr = "10.1.1.1:1234"
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	for i := 0; i < 2; i++ {
		if w := doBind("wrong"); w.Code != http.StatusBadRequest {
			t.Fatalf("wrong bind %d: HTTP %d %s", i+1, w.Code, w.Body.String())
		}
	}
	w := doBind("correct-password")
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Fatalf("locked bind: HTTP %d %s retry=%q", w.Code, w.Body.String(), w.Header().Get("Retry-After"))
	}
	var attempts LoginAttempt
	if err := db.Where(map[string]interface{}{"username": "victim", "ip": "10.1.1.1"}).First(&attempts).Error; err != nil {
		t.Fatalf("login_attempts not recorded: %v", err)
	}
	if attempts.Failures != 2 || attempts.LockedUntil == nil {
		t.Fatalf("attempts = %+v", attempts)
	}
	// 锁过期后正确绑定成功并清空失败计数。
	if err := db.Model(&LoginAttempt{}).Where("id = ?", attempts.ID).
		Update("locked_until", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	if w := doBind("correct-password"); w.Code != http.StatusOK {
		t.Fatalf("bind after lock expiry: HTTP %d %s", w.Code, w.Body.String())
	}
	var count int64
	db.Model(&LoginAttempt{}).Where(map[string]interface{}{"username": "victim", "ip": "10.1.1.1"}).Count(&count)
	if count != 0 {
		t.Fatalf("successful bind must clear attempts, rows=%d", count)
	}
}

func TestPasswordChangeAndResetRotateAPIKey(t *testing.T) {
	db := setupUserSecurityTestDB(t)
	if _, err := Register(db, "apikeyuser", "secret123", "s3cret"); err != nil {
		t.Fatal(err)
	}
	var u database.User
	if err := db.Where("username = ?", "apikeyuser").First(&u).Error; err != nil {
		t.Fatal(err)
	}
	oldKey := u.APIKey
	if oldKey == "" {
		t.Fatal("missing initial api key")
	}
	if err := ChangePassword(db, u.ID, "secret123", "", "newsecret123"); err != nil {
		t.Fatalf("change password: %v", err)
	}
	if err := db.First(&u, u.ID).Error; err != nil {
		t.Fatal(err)
	}
	keyAfterChange := u.APIKey
	if keyAfterChange == "" || keyAfterChange == oldKey {
		t.Fatalf("change password must rotate api key: old=%q new=%q", oldKey, keyAfterChange)
	}
	if err := db.Model(&database.User{}).Where("username = ?", "apikeyuser").First(&u).Error; err != nil {
		t.Fatal(err)
	}
	if err := ResetPassword(db, u.ID, "resetpass123"); err != nil {
		t.Fatalf("reset password: %v", err)
	}
	if err := db.First(&u, u.ID).Error; err != nil {
		t.Fatal(err)
	}
	if u.APIKey == "" || u.APIKey == keyAfterChange {
		t.Fatalf("reset password must rotate api key: before=%q after=%q", keyAfterChange, u.APIKey)
	}
	var oldKeyRows int64
	if err := db.Model(&database.User{}).Where("api_key = ? AND status = ?", keyAfterChange, 1).Count(&oldKeyRows).Error; err != nil {
		t.Fatal(err)
	}
	if oldKeyRows != 0 {
		t.Fatalf("rotated api key still identifies a user: rows=%d", oldKeyRows)
	}
}

func TestResetAdminPasswordRotatesAPIKey(t *testing.T) {
	db := setupUserSecurityTestDB(t)
	hash, err := auth.HashPassword("old-admin-pw")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&database.User{
		Username: "admin", Password: hash, Role: "admin", Status: 1, AuthVersion: 1,
		APIKey: "sg_admin_old", SuperAdminSlot: superAdminSlot(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := ResetAdminPassword(db); err != nil {
		t.Fatalf("reset admin password: %v", err)
	}
	var admin database.User
	if err := db.Where("username = ?", "admin").First(&admin).Error; err != nil {
		t.Fatal(err)
	}
	if admin.APIKey == "" || admin.APIKey == "sg_admin_old" {
		t.Fatalf("reset admin password must rotate api key: %q", admin.APIKey)
	}
}

func TestRegisterErrorMappingForSlotsAndDuplicates(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := adminCreateDB(t)
	if err := db.Exec(`CREATE TRIGGER fail_slot BEFORE INSERT ON users WHEN NEW.username = 'slotclash' BEGIN SELECT RAISE(ABORT, 'UNIQUE constraint failed: users.super_admin_slot'); END`).Error; err != nil {
		t.Fatalf("create slot trigger: %v", err)
	}
	if err := db.Exec(`CREATE TRIGGER fail_dup BEFORE INSERT ON users WHEN NEW.username = 'duprace' BEGIN SELECT RAISE(ABORT, 'UNIQUE constraint failed: users.username'); END`).Error; err != nil {
		t.Fatalf("create dup trigger: %v", err)
	}
	r := gin.New()
	pub := r.Group("/api")
	prot := r.Group("/api")
	RegisterRoutes(pub, prot, prot, prot, db, false, "")
	post := func(username, password string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{"username": username, "password": password})
		req := httptest.NewRequest(http.MethodPost, "/api/auth/register", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	if w := post("   ", "password123"); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid username via HTTP: HTTP %d %s", w.Code, w.Body.String())
	}
	if w := post("slotclash", "password123"); w.Code != http.StatusConflict {
		t.Fatalf("slot conflict via HTTP: HTTP %d %s", w.Code, w.Body.String())
	}
	var resp response.Response
	if err := json.Unmarshal(post("duprace", "password123").Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.Message, "已存在") {
		t.Fatalf("duplicate race message = %q", resp.Message)
	}
	if w := post("duprace", "password123"); w.Code != http.StatusConflict {
		t.Fatalf("duplicate username via HTTP: HTTP %d %s", w.Code, w.Body.String())
	}
}

func TestLoginAcceptsEmailAndPhone(t *testing.T) {
	db := setupUserSecurityTestDB(t)
	if _, err := RegisterWithContact(db, "mailuser", "password123", " A@B.com ", "138-0013-8000", userTestJWTSecret); err != nil {
		t.Fatalf("register with contact: %v", err)
	}
	for _, account := range []string{"mailuser", "a@b.com", "13800138000"} {
		result, err := Login(db, account, "password123", "", "secret")
		if err != nil {
			t.Fatalf("login by %q: %v", account, err)
		}
		if result["token"] == nil {
			t.Fatalf("login by %q issued no token", account)
		}
	}
	if _, err := RegisterWithContact(db, "other", "password123", "a@b.com", "", userTestJWTSecret); !errors.Is(err, ErrContactTaken) {
		t.Fatalf("duplicate email err = %v, want ErrContactTaken", err)
	}
	if _, err := RegisterWithContact(db, "other", "password123", "", "13800138000", userTestJWTSecret); !errors.Is(err, ErrContactTaken) {
		t.Fatalf("duplicate phone err = %v, want ErrContactTaken", err)
	}
}

func TestSetLocalAccountUpgradesFnOSAccount(t *testing.T) {
	db := setupUserSecurityTestDB(t)
	uid := uint(77)
	if err := db.Create(&database.User{Username: "fnos77", Password: "", Role: "user", Status: 1, AuthVersion: 1, FnOSUserID: &uid}).Error; err != nil {
		t.Fatalf("create fnos account: %v", err)
	}
	if _, err := SetLocalAccount(db, 1, "named", "password123", "me@example.com", "13900139000"); err != nil {
		t.Fatalf("set local account: %v", err)
	}
	if _, err := Login(db, "me@example.com", "password123", "", "secret"); err != nil {
		t.Fatalf("login after upgrade: %v", err)
	}
	if _, err := SetLocalAccount(db, 1, "", "password456", "", ""); err == nil {
		t.Fatal("second upgrade should be rejected")
	}
}
