package sysconfig

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/TechFunWay/appforge/core/database"
)

func runConfigHandler(handler gin.HandlerFunc, method, body string, setup func(*gin.Context)) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(method, "/", strings.NewReader(body))
	ctx.Request.Header.Set("Content-Type", "application/json")
	if setup != nil {
		setup(ctx)
	}
	handler(ctx)
	return recorder
}

func TestConfigMetaHandlersReturnInternalErrorWhenDBClosed(t *testing.T) {
	tests := []struct {
		name    string
		handler func(*gorm.DB) gin.HandlerFunc
		setup   func(*gin.Context)
	}{
		{name: "system", handler: handleGetSystemConfigMeta},
		{name: "user", handler: handleGetUserConfigMeta, setup: func(c *gin.Context) { c.Set("userID", uint(9)) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := setupTestDB(t)
			if err := database.CloseDB(db); err != nil {
				t.Fatalf("close db: %v", err)
			}
			recorder := runConfigHandler(tt.handler(db), http.MethodGet, "", tt.setup)
			if recorder.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want 500; body=%s", recorder.Code, recorder.Body.String())
			}
		})
	}
}

func TestConfigMetaHandlersUseDefaultsForMissingRows(t *testing.T) {
	db := setupTestDB(t)
	tests := []struct {
		name    string
		handler gin.HandlerFunc
		setup   func(*gin.Context)
	}{
		{name: "system", handler: handleGetSystemConfigMeta(db)},
		{name: "user", handler: handleGetUserConfigMeta(db), setup: func(c *gin.Context) { c.Set("userID", uint(9)) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := runConfigHandler(tt.handler, http.MethodGet, "", tt.setup)
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
			}
		})
	}
}

func TestHandleUpdateConfigAllowsEmptyStringButRequiresValue(t *testing.T) {
	db := setupTestDB(t)
	if err := UpdateConfig(db, "site_title", "before", 0); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	admin := func(c *gin.Context) { c.Set("role", "admin") }

	recorder := runConfigHandler(handleUpdateConfig(db), http.MethodPut, `{"key":"site_title","value":""}`, admin)
	if recorder.Code != http.StatusOK {
		t.Fatalf("empty string update status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
	}
	value, err := GetConfig(db, "site_title", 0)
	if err != nil {
		t.Fatalf("read updated config: %v", err)
	}
	if value != "" {
		t.Fatalf("site_title = %q, want explicit empty string", value)
	}

	recorder = runConfigHandler(handleUpdateConfig(db), http.MethodPut, `{"key":"site_title"}`, admin)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("missing value status = %d, want 400; body=%s", recorder.Code, recorder.Body.String())
	}
}
