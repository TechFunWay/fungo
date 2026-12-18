package user

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/TechFunWay/fungo/core/auth"
	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/response"
	"github.com/TechFunWay/fungo/core/sysconfig"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const userTestJWTSecret = "user-test-secret-do-not-use-in-prod"

func setupUserSecurityTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := database.InitDB(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("init db: %v", err)
	}
	if err := database.AutoMigrate(db); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := sysconfig.InitDefaultConfigs(db); err != nil {
		t.Fatalf("init configs: %v", err)
	}
	return db
}

func TestFnOSTicketLeaseAtomic(t *testing.T) {
	ticket, err := storeFnOSTicket(FnOSIdentity{UserID: 101, Username: "atomic"})
	if err != nil {
		t.Fatalf("store ticket: %v", err)
	}

	const workers = 32
	start := make(chan struct{})
	results := make(chan bool, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			<-start
			results <- acquireFnOSTicketLease(ticket)
		}()
	}
	close(start)
	wg.Wait()
	close(results)

	succeeded := 0
	for ok := range results {
		if ok {
			succeeded++
		}
	}
	if succeeded != 1 {
		t.Fatalf("successful lease acquisitions = %d, want 1", succeeded)
	}
	if !consumeFnOSTicket(ticket) {
		t.Fatal("held lease could not be consumed after its business commit")
	}
	if consumeFnOSTicket(ticket) {
		t.Fatal("consumed ticket was accepted again")
	}
	if !acquireFnOSTicketLease("") || !consumeFnOSTicket("") {
		t.Fatal("gateway requests without a ticket must remain unaffected")
	}
}

func TestFnOSTicketLeaseFailureReleasesTicket(t *testing.T) {
	ticket, err := storeFnOSTicket(FnOSIdentity{UserID: 106, Username: "retry"})
	if err != nil {
		t.Fatalf("store ticket: %v", err)
	}
	if !acquireFnOSTicketLease(ticket) {
		t.Fatal("first lease acquisition failed")
	}
	if acquireFnOSTicketLease(ticket) {
		t.Fatal("second request acquired an in-progress ticket")
	}
	releaseFnOSTicketLease(ticket)
	if !acquireFnOSTicketLease(ticket) {
		t.Fatal("failed request did not release its ticket for retry")
	}
	releaseFnOSTicketLease(ticket)
}

func TestFnOSTicketLeaseCompletionSurvivesExpiry(t *testing.T) {
	ticket, err := storeFnOSTicket(FnOSIdentity{UserID: 107, Username: "expiry"})
	if err != nil {
		t.Fatalf("store ticket: %v", err)
	}
	if !acquireFnOSTicketLease(ticket) {
		t.Fatal("lease acquisition failed")
	}
	fnOSTicketsMu.Lock()
	item := fnOSTickets[ticket]
	item.ExpiresAt = time.Now().Add(-time.Second)
	fnOSTickets[ticket] = item
	fnOSTicketsMu.Unlock()

	if _, ok := lookupFnOSTicket(ticket); ok {
		t.Fatal("a new request accepted an expired in-progress ticket")
	}
	if acquireFnOSTicketLease(ticket) {
		t.Fatal("a new request acquired an expired in-progress ticket")
	}
	if _, err := storeFnOSTicket(FnOSIdentity{UserID: 108, Username: "cleanup"}); err != nil {
		t.Fatalf("store cleanup ticket: %v", err)
	}
	fnOSTicketsMu.Lock()
	item, ok := fnOSTickets[ticket]
	fnOSTicketsMu.Unlock()
	if !ok || !item.InProgress {
		t.Fatal("expiry cleanup removed an in-progress lease")
	}
	if !consumeFnOSTicket(ticket) {
		t.Fatal("held lease became invalid merely because its TTL elapsed")
	}
	if acquireFnOSTicketLease(ticket) {
		t.Fatal("completed expired ticket could be replayed")
	}
}

func TestFnOSTicketLeaseFailureAfterExpiryDeletesTicket(t *testing.T) {
	ticket, err := storeFnOSTicket(FnOSIdentity{UserID: 109, Username: "expired-failure"})
	if err != nil {
		t.Fatalf("store ticket: %v", err)
	}
	if !acquireFnOSTicketLease(ticket) {
		t.Fatal("lease acquisition failed")
	}
	fnOSTicketsMu.Lock()
	item := fnOSTickets[ticket]
	item.ExpiresAt = time.Now().Add(-time.Second)
	fnOSTickets[ticket] = item
	fnOSTicketsMu.Unlock()
	releaseFnOSTicketLease(ticket)
	if acquireFnOSTicketLease(ticket) {
		t.Fatal("failed request made an expired ticket reusable")
	}
}

func TestHandleFnOSLoginConcurrentTicketAllowsOneSuccess(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := setupUserSecurityTestDB(t)
	identity := FnOSIdentity{UserID: 102, Username: "bound-nas"}
	fnOSUserID := identity.UserID
	if err := db.Create(&database.User{
		Username:     "bound-app",
		Role:         "user",
		Status:       1,
		AuthVersion:  1,
		FnOSUserID:   &fnOSUserID,
		FnOSUsername: identity.Username,
	}).Error; err != nil {
		t.Fatalf("create bound user: %v", err)
	}
	ticket, err := storeFnOSTicket(identity)
	if err != nil {
		t.Fatalf("store ticket: %v", err)
	}

	router := gin.New()
	router.POST("/login", handleFnOSLogin(db, ""))
	const workers = 16
	start := make(chan struct{})
	statuses := make(chan int, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			<-start
			req := httptest.NewRequest(http.MethodPost, "/login", nil)
			req.Header.Set("X-FnOS-Ticket", ticket)
			resp := httptest.NewRecorder()
			router.ServeHTTP(resp, req)
			statuses <- resp.Code
		}()
	}
	close(start)
	wg.Wait()
	close(statuses)

	succeeded := 0
	unauthorized := 0
	for status := range statuses {
		switch status {
		case http.StatusOK:
			succeeded++
		case http.StatusUnauthorized:
			unauthorized++
		default:
			t.Fatalf("unexpected concurrent login status: %d", status)
		}
	}
	if succeeded != 1 || unauthorized != workers-1 {
		t.Fatalf("concurrent statuses: success=%d unauthorized=%d, want 1/%d", succeeded, unauthorized, workers-1)
	}
	var auditCount int64
	if err := db.Model(&database.AuditLog{}).Where("action = ?", "fnos_login").Count(&auditCount).Error; err != nil {
		t.Fatalf("count login audits: %v", err)
	}
	if auditCount != 1 {
		t.Fatalf("login audit count = %d, want 1", auditCount)
	}
}

func TestHandleFnOSProvisionConcurrentTicketCreatesOneAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := setupUserSecurityTestDB(t)
	// 已有账号才会走「跳过建号」的纯飞牛账号开通；空库必须由用户显式建超管。
	if err := db.Create(&database.User{Username: "seed", Password: "x", Role: "admin", Status: 1, AuthVersion: 1}).Error; err != nil {
		t.Fatalf("seed user: %v", err)
	}
	identity := FnOSIdentity{UserID: 110, Username: "provisioned-nas"}
	ticket, err := storeFnOSTicket(identity)
	if err != nil {
		t.Fatalf("store ticket: %v", err)
	}
	router := gin.New()
	router.POST("/login", handleFnOSLogin(db, ""))

	const workers = 16
	start := make(chan struct{})
	statuses := make(chan int, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			<-start
			req := httptest.NewRequest(http.MethodPost, "/login", nil)
			req.Header.Set("X-FnOS-Ticket", ticket)
			resp := httptest.NewRecorder()
			router.ServeHTTP(resp, req)
			statuses <- resp.Code
		}()
	}
	close(start)
	wg.Wait()
	close(statuses)

	succeeded := 0
	unauthorized := 0
	for status := range statuses {
		switch status {
		case http.StatusOK:
			succeeded++
		case http.StatusUnauthorized:
			unauthorized++
		default:
			t.Fatalf("unexpected concurrent provision status: %d", status)
		}
	}
	if succeeded != 1 || unauthorized != workers-1 {
		t.Fatalf("concurrent provision statuses: success=%d unauthorized=%d, want 1/%d", succeeded, unauthorized, workers-1)
	}
	var userCount int64
	if err := db.Model(&database.User{}).Count(&userCount).Error; err != nil {
		t.Fatalf("count users: %v", err)
	}
	if userCount != 2 {
		t.Fatalf("concurrent provision created %d accounts, want 2", userCount)
	}
	var auditCount int64
	if err := db.Model(&database.AuditLog{}).Where("action = ?", "fnos_login").Count(&auditCount).Error; err != nil {
		t.Fatalf("count audits: %v", err)
	}
	if auditCount != 1 {
		t.Fatalf("concurrent provision audit count = %d, want 1", auditCount)
	}

	replayReq := httptest.NewRequest(http.MethodPost, "/login", nil)
	replayReq.Header.Set("X-FnOS-Ticket", ticket)
	replayResp := httptest.NewRecorder()
	router.ServeHTTP(replayResp, replayReq)
	if replayResp.Code != http.StatusUnauthorized {
		t.Fatalf("replayed provision ticket status = %d, want 401", replayResp.Code)
	}
}

func TestFnOSLoginWithTakenUsernameDerivesFreeName(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := setupUserSecurityTestDB(t)
	passwordHash, err := auth.HashPassword("correct-password")
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	if err := db.Create(&database.User{
		Username:    "existing-nas",
		Password:    passwordHash,
		Role:        "user",
		Status:      1,
		AuthVersion: 1,
	}).Error; err != nil {
		t.Fatalf("create existing user: %v", err)
	}
	if err := sysconfig.UpdateConfig(db, "allow_register", "false", 0); err != nil {
		t.Fatalf("disable registration: %v", err)
	}
	identity := FnOSIdentity{UserID: 103, Username: "existing-nas"}
	ticket, err := storeFnOSTicket(identity)
	if err != nil {
		t.Fatalf("store ticket: %v", err)
	}
	router := gin.New()
	router.POST("/login", handleFnOSLogin(db, ""))
	loginReq := httptest.NewRequest(http.MethodPost, "/login", nil)
	loginReq.Header.Set("X-FnOS-Ticket", ticket)
	loginResp := httptest.NewRecorder()
	router.ServeHTTP(loginResp, loginReq)
	if loginResp.Code != http.StatusOK {
		t.Fatalf("skip-provision login status = %d, body=%s", loginResp.Code, loginResp.Body.String())
	}
	var body struct {
		Code int `json:"code"`
		Data struct {
			Token       string `json:"token"`
			Provisioned bool   `json:"provisioned"`
			User        struct {
				Username string `json:"username"`
			} `json:"user"`
		} `json:"data"`
	}
	if err := json.Unmarshal(loginResp.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode login response: %v", err)
	}
	if body.Code != response.CodeSuccess || body.Data.Token == "" || !body.Data.Provisioned {
		t.Fatalf("login did not provision a fnos-only account: %s", loginResp.Body.String())
	}
	if body.Data.User.Username != "existing-nas_fnos" {
		t.Fatalf("derived username = %q, want existing-nas_fnos", body.Data.User.Username)
	}
	if _, ok := lookupFnOSTicket(ticket); ok {
		t.Fatal("successful login did not consume the ticket")
	}
}

func TestHandleFnOSBindConcurrentTicketBindsOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := setupUserSecurityTestDB(t)
	passwordHash, err := auth.HashPassword("correct-password")
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	if err := db.Create(&database.User{
		Username:    "bind-target",
		Password:    passwordHash,
		Role:        "user",
		Status:      1,
		AuthVersion: 1,
	}).Error; err != nil {
		t.Fatalf("create bind target: %v", err)
	}
	identity := FnOSIdentity{UserID: 111, Username: "bind-nas"}
	ticket, err := storeFnOSTicket(identity)
	if err != nil {
		t.Fatalf("store ticket: %v", err)
	}
	router := gin.New()
	router.POST("/bind", handleFnOSBind(db, ""))

	const workers = 12
	start := make(chan struct{})
	statuses := make(chan int, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			<-start
			req := httptest.NewRequest(http.MethodPost, "/bind", bytes.NewBufferString(
				`{"mode":"bind","username":"bind-target","password":"correct-password"}`,
			))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-FnOS-Ticket", ticket)
			resp := httptest.NewRecorder()
			router.ServeHTTP(resp, req)
			statuses <- resp.Code
		}()
	}
	close(start)
	wg.Wait()
	close(statuses)

	succeeded := 0
	unauthorized := 0
	for status := range statuses {
		switch status {
		case http.StatusOK:
			succeeded++
		case http.StatusUnauthorized:
			unauthorized++
		default:
			t.Fatalf("unexpected concurrent bind status: %d", status)
		}
	}
	if succeeded != 1 || unauthorized != workers-1 {
		t.Fatalf("concurrent bind statuses: success=%d unauthorized=%d, want 1/%d", succeeded, unauthorized, workers-1)
	}
	var boundCount int64
	if err := db.Model(&database.User{}).Where("fn_os_user_id = ?", identity.UserID).Count(&boundCount).Error; err != nil {
		t.Fatalf("count bindings: %v", err)
	}
	if boundCount != 1 {
		t.Fatalf("concurrent bind produced %d bindings, want 1", boundCount)
	}
	var userCount int64
	if err := db.Model(&database.User{}).Count(&userCount).Error; err != nil {
		t.Fatalf("count users: %v", err)
	}
	if userCount != 1 {
		t.Fatalf("concurrent bind created unexpected accounts: count=%d", userCount)
	}
	var auditCount int64
	if err := db.Model(&database.AuditLog{}).Where("action = ?", "fnos_bind").Count(&auditCount).Error; err != nil {
		t.Fatalf("count bind audits: %v", err)
	}
	if auditCount != 1 {
		t.Fatalf("concurrent bind audit count = %d, want 1", auditCount)
	}
}

func TestFnOSLeasedTicketRejectsRequestBeforeBusiness(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Run("login provision", func(t *testing.T) {
		db := setupUserSecurityTestDB(t)
		identity := FnOSIdentity{UserID: 112, Username: "leased-provision"}
		ticket, err := storeFnOSTicket(identity)
		if err != nil {
			t.Fatalf("store ticket: %v", err)
		}
		if !acquireFnOSTicketLease(ticket) {
			t.Fatal("first request did not acquire its lease")
		}
		defer releaseFnOSTicketLease(ticket)

		router := gin.New()
		router.POST("/login", handleFnOSLogin(db, ""))
		req := httptest.NewRequest(http.MethodPost, "/login", nil)
		req.Header.Set("X-FnOS-Ticket", ticket)
		resp := httptest.NewRecorder()
		router.ServeHTTP(resp, req)
		if resp.Code != http.StatusUnauthorized {
			t.Fatalf("second login status = %d, want 401", resp.Code)
		}
		var userCount int64
		if err := db.Model(&database.User{}).Count(&userCount).Error; err != nil {
			t.Fatalf("count users: %v", err)
		}
		if userCount != 0 {
			t.Fatalf("second login entered provisioning and created %d accounts", userCount)
		}
	})

	t.Run("bind", func(t *testing.T) {
		db := setupUserSecurityTestDB(t)
		passwordHash, err := auth.HashPassword("correct-password")
		if err != nil {
			t.Fatalf("hash password: %v", err)
		}
		if err := db.Create(&database.User{
			Username:    "leased-bind-target",
			Password:    passwordHash,
			Role:        "user",
			Status:      1,
			AuthVersion: 1,
		}).Error; err != nil {
			t.Fatalf("create bind target: %v", err)
		}
		identity := FnOSIdentity{UserID: 113, Username: "leased-bind"}
		ticket, err := storeFnOSTicket(identity)
		if err != nil {
			t.Fatalf("store ticket: %v", err)
		}
		if !acquireFnOSTicketLease(ticket) {
			t.Fatal("first request did not acquire its lease")
		}
		defer releaseFnOSTicketLease(ticket)

		router := gin.New()
		router.POST("/bind", handleFnOSBind(db, ""))
		req := httptest.NewRequest(http.MethodPost, "/bind", bytes.NewBufferString(
			`{"mode":"bind","username":"leased-bind-target","password":"correct-password"}`,
		))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-FnOS-Ticket", ticket)
		resp := httptest.NewRecorder()
		router.ServeHTTP(resp, req)
		if resp.Code != http.StatusUnauthorized {
			t.Fatalf("second bind status = %d, want 401", resp.Code)
		}
		var target database.User
		if err := db.Where("username = ?", "leased-bind-target").First(&target).Error; err != nil {
			t.Fatalf("load bind target: %v", err)
		}
		if target.FnOSUserID != nil {
			t.Fatalf("second bind entered business and changed binding: %+v", target.FnOSUserID)
		}
		var auditCount int64
		if err := db.Model(&database.AuditLog{}).Count(&auditCount).Error; err != nil {
			t.Fatalf("count audits: %v", err)
		}
		if auditCount != 0 {
			t.Fatalf("second bind wrote %d audit entries", auditCount)
		}
	})
}

func TestLoginWithFnOSRegisterDisabledStillAllowsSkip(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := setupUserSecurityTestDB(t)
	if err := db.Create(&database.User{
		Username:    "existing",
		Role:        "admin",
		Status:      1,
		AuthVersion: 1,
	}).Error; err != nil {
		t.Fatalf("create existing user: %v", err)
	}
	if err := sysconfig.UpdateConfig(db, "allow_register", "false", 0); err != nil {
		t.Fatalf("disable registration: %v", err)
	}
	identity := FnOSIdentity{UserID: 104, Username: "new-fn-os-user"}
	result, err := LoginWithFnOS(db, identity, userTestJWTSecret)
	if err != nil {
		t.Fatalf("LoginWithFnOS: %v", err)
	}
	if disabled, _ := result["register_disabled"].(bool); !disabled {
		t.Fatalf("missing register_disabled notice: %v", result)
	}
	if notice, _ := result["notice"].(string); notice == "" {
		t.Fatalf("missing notice text: %v", result)
	}
	user, ok := result["user"].(map[string]interface{})
	if !ok || user["role"] != "user" || user["has_password"] != false {
		t.Fatalf("skip-provisioned account should be a passwordless user: %v", result)
	}

	ticket, err := storeFnOSTicket(identity)
	if err != nil {
		t.Fatalf("store ticket: %v", err)
	}
	router := gin.New()
	router.POST("/login", handleFnOSLogin(db, ""))
	req := httptest.NewRequest(http.MethodPost, "/login", nil)
	req.Header.Set("X-FnOS-Ticket", ticket)
	resp := httptest.NewRecorder()
	router.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("login status = %d, want 200; body=%s", resp.Code, resp.Body.String())
	}
}

func TestLoginWithFnOSFirstAccountRequiresExplicitAdmin(t *testing.T) {
	db := setupUserSecurityTestDB(t)
	if err := sysconfig.UpdateConfig(db, "allow_register", "false", 0); err != nil {
		t.Fatalf("disable registration: %v", err)
	}
	identity := FnOSIdentity{UserID: 105, Username: "first-admin"}
	if _, err := LoginWithFnOS(db, identity, userTestJWTSecret); !errors.Is(err, ErrFirstAdminRequired) {
		t.Fatalf("first fnOS login err = %v, want ErrFirstAdminRequired", err)
	}
	var userCount int64
	if err := db.Model(&database.User{}).Count(&userCount).Error; err != nil {
		t.Fatalf("count users: %v", err)
	}
	if userCount != 0 {
		t.Fatalf("user count = %d, want 0", userCount)
	}
}
