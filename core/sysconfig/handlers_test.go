package sysconfig

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/TechFunWay/fungo/core/database"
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

// 写库前按类型规范化：多选按候选项顺序去重；非法值 400 且不落库。
func TestHandleUpdateConfigNormalizesByType(t *testing.T) {
	db := setupTestDB(t)
	def := ConfigDef{
		Key: "tags", Scope: ScopeSystem, Type: TypeMultiselect, Default: `["a"]`,
		Options: []string{"a", "b"}, Group: "测试", Label: "标签",
	}
	RegisterConfig(def)
	t.Cleanup(func() { delete(configRegistry, def.Key) })
	admin := func(c *gin.Context) { c.Set("role", "admin") }

	recorder := runConfigHandler(handleUpdateConfig(db), http.MethodPut, `{"key":"tags","value":"[\"b\",\"a\",\"b\"]"}`, admin)
	if recorder.Code != http.StatusOK {
		t.Fatalf("合法多选 status = %d, body=%s", recorder.Code, recorder.Body.String())
	}
	value, err := GetConfig(db, "tags", 0)
	if err != nil {
		t.Fatalf("读回配置: %v", err)
	}
	if value != `["a","b"]` {
		t.Fatalf("落库值 = %q, want [\"a\",\"b\"]（按候选项顺序去重）", value)
	}

	recorder = runConfigHandler(handleUpdateConfig(db), http.MethodPut, `{"key":"tags","value":"[\"z\"]"}`, admin)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("非法候选 status = %d, want 400; body=%s", recorder.Code, recorder.Body.String())
	}
	if value, _ = GetConfig(db, "tags", 0); value != `["a","b"]` {
		t.Fatalf("非法值不应落库，当前 %q", value)
	}
}

// meta 接口要把 JSON 结构带给前端：模式、字段、只读标记缺一不可，
// 否则页面只能退回原始文本域，管理员改不了单个字段。
func TestConfigMetaExposesJSONSchema(t *testing.T) {
	db := setupTestDB(t)
	def := ConfigDef{
		Key: "json_demo", Scope: ScopeSystem, Type: TypeJSON, Default: `{"title":"x"}`,
		JSONMode: JSONModeFixed, Group: "测试", Label: "JSON 示例",
		JSONFields: []JSONField{
			{Key: "title", Label: "标题", Type: TypeString, Default: `"x"`},
			{Key: "version", Label: "版本", Type: TypeInt, Default: `1`, Readonly: true},
		},
	}
	RegisterConfig(def)
	t.Cleanup(func() { delete(configRegistry, def.Key) })

	recorder := runConfigHandler(handleGetSystemConfigMeta(db), http.MethodGet, "", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", recorder.Code, recorder.Body.String())
	}
	var payload struct {
		Data struct {
			Items []ConfigMeta `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("解析响应: %v body=%s", err, recorder.Body.String())
	}
	var found *ConfigMeta
	for i := range payload.Data.Items {
		if payload.Data.Items[i].Key == def.Key {
			found = &payload.Data.Items[i]
		}
	}
	if found == nil {
		t.Fatalf("meta 缺少 %q: %s", def.Key, recorder.Body.String())
	}
	if found.JSONMode != JSONModeFixed || len(found.JSONFields) != 2 {
		t.Fatalf("json 结构未带出: %+v", found)
	}
	if !found.JSONFields[1].Readonly || found.JSONFields[1].Key != "version" {
		t.Fatalf("json 字段只读标记错误: %+v", found.JSONFields[1])
	}
}
