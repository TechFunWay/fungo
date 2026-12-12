package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/TechFunWay/appforge/core/database"
)

func TestBootstrapPublicAndAuthenticated(t *testing.T) {
	router, _, _ := setupTestRouter(t)
	response := doJSON(router, http.MethodGet, "/api/bootstrap", "", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("bootstrap status=%d body=%s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), "jwt_secret") {
		t.Fatal("bootstrap 泄漏内部配置")
	}
	data := decode(t, response)["data"].(map[string]interface{})
	if data["setup_required"] != true || data["fnos_app"] != false {
		t.Fatalf("首次启动状态错误: %v", data)
	}
	configs := data["configs"].(map[string]interface{})
	if configs["site_title"] == "" || configs["require_login"] != "true" {
		t.Fatalf("公开配置缺失: %v", configs)
	}
	auth := data["auth"].(map[string]interface{})
	if auth["authenticated"] != false || auth["user"] != nil {
		t.Fatalf("匿名会话状态错误: %v", auth)
	}

	token := registerUser(t, router, "admin", "secret123")
	response = doJSON(router, http.MethodGet, "/api/bootstrap", token, nil)
	data = decode(t, response)["data"].(map[string]interface{})
	if data["setup_required"] != false {
		t.Fatalf("注册后仍要求初始化: %v", data)
	}
	auth = data["auth"].(map[string]interface{})
	user := auth["user"].(map[string]interface{})
	if auth["authenticated"] != true || user["username"] != "admin" || user["role"] != "admin" {
		t.Fatalf("登录会话未聚合: %v", auth)
	}
}

func TestBootstrapFnOSFields(t *testing.T) {
	router, _ := setupFnOSTestRouter(t)
	response := doJSON(router, http.MethodGet, "/app/techfunway-smallgo/api/bootstrap", "", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("fnOS bootstrap status=%d body=%s", response.Code, response.Body.String())
	}
	data := decode(t, response)["data"].(map[string]interface{})
	if data["fnos_app"] != true || data["service_port"] != "0" {
		t.Fatalf("fnOS 运行字段缺失: %v", data)
	}
	if _, exists := data["session_source"]; exists {
		t.Fatal("显式登录底座不应输出隐式网关 session_source")
	}
}

func TestBootstrapDatabaseFailure(t *testing.T) {
	router, db, _ := setupTestRouter(t)
	if err := database.CloseDB(db); err != nil {
		t.Fatal(err)
	}
	response := doJSON(router, http.MethodGet, "/api/bootstrap", "", nil)
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("数据库故障应返回 500，实际 %d: %s", response.Code, response.Body.String())
	}
}
