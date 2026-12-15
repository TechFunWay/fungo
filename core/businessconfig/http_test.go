// http_test.go：GET / PUT 端到端（gin + 临时 SQLite），覆盖只改值、批量原子性、并发同键、审计、权限守卫。
package businessconfig

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/TechFunWay/fungo/core/database"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// newTestRouter 造一个带 auth / admin 两个组的 gin 引擎，挂上本件的两个接口。
// auth 组用一个假 RequireAuth（直接放行 + 写 userID/role）；admin 组按 header 里的 x-test-role 判权。
// 与底座 RequireAuth/RequireAdmin 行为等价，但不引入完整 core/server 依赖。
func newTestRouter(t *testing.T, db *gorm.DB) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	api := r.Group("/api")
	auth := api.Group("")
	auth.Use(fakeAuth())
	admin := api.Group("")
	admin.Use(fakeAuth(), fakeAdmin())
	RegisterRoutes(auth, admin, db)
	return r
}

func fakeAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Set("userID", uint(7))
		c.Set("username", "tester")
		c.Set("role", c.GetHeader("X-Test-Role"))
		c.Next()
	}
}

func fakeAdmin() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.GetString("role") != "admin" {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		c.Next()
	}
}

func doRequest(t *testing.T, r *gin.Engine, method, path, role string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if role != "" {
		req.Header.Set("X-Test-Role", role)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// seedSampleDefs 建一个覆盖所有 6 种类型的样例，给 HTTP 测试用。
func seedSampleDefs(t *testing.T) {
	t.Helper()
	resetRegistryForTest(t)
	RegisterDefaults(
		Def{Key: "s_text", Name: "文本", Type: TypeText, Default: "hello", Enabled: true, Group: "g", Sort: 1},
		Def{Key: "s_switch", Name: "开关", Type: TypeSwitch, Default: "false", Enabled: true, Group: "g", Sort: 2},
		Def{Key: "s_number", Name: "数字", Type: TypeNumber, Default: "5", Enabled: true, Group: "n", Sort: 3,
			Options: Options{Min: ptrFloat(1), Max: ptrFloat(10), Unit: "元"}},
		Def{Key: "s_radio", Name: "单选", Type: TypeRadio, Default: "a", Enabled: true, Group: "n", Sort: 4,
			Options: Options{Options: []Option{{Label: "甲", Value: "a"}, {Label: "乙", Value: "b"}}}},
		Def{Key: "s_multi", Name: "多选", Type: TypeMultiselect, Default: `["a"]`, Enabled: true, Group: "n", Sort: 5,
			Options: Options{Options: []Option{{Label: "甲", Value: "a"}, {Label: "乙", Value: "b"}}}},
		Def{Key: "s_json", Name: "对象", Type: TypeJSON, Default: `{"show":true}`, Enabled: true, Group: "n", Sort: 6,
			Options: Options{Mode: JSONModeFixed, Fields: []JSONField{{
				Key: "show", Label: "显示", Type: TypeSwitch, Default: jsonRawTrue,
			}}}},
	)
}

func ptrFloat(v float64) *float64 { return &v }

// GET 一次返回：schema + 当前值 + 默认值；管理员能看见停用项，普通用户也能读同一份
// （业务代码用 helper 走 enabled=true 过滤，接口不过滤是有意为之）。
func TestHandleListReturnsSchemaValuesAndDefaults(t *testing.T) {
	seedSampleDefs(t)
	db := newTestDB(t)
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	// 停用一个（模拟管理员在代码里改了 Enabled=false 之后落库），验证 GET 仍返回。
	if err := db.Model(&Entity{}).Where("`key` = ?", "s_text").Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	r := newTestRouter(t, db)
	w := doRequest(t, r, http.MethodGet, "/api/business-configs", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET 状态 = %d body=%s", w.Code, w.Body.String())
	}
	var payload struct {
		Code int `json:"code"`
		Data struct {
			Items  []map[string]interface{} `json:"items"`
			Groups []struct {
				Name  string `json:"name"`
				Count int    `json:"count"`
			} `json:"groups"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatalf("解析响应: %v body=%s", err, w.Body.String())
	}
	if payload.Code != 0 {
		t.Fatalf("code = %d, want 0", payload.Code)
	}
	if len(payload.Data.Items) != 6 {
		t.Fatalf("items = %d, want 6", len(payload.Data.Items))
	}
	// 分组清单按条目顺序汇总：g 两项在前，n 四项在后，前端不再硬编码分组数组。
	if len(payload.Data.Groups) != 2 ||
		payload.Data.Groups[0].Name != "g" || payload.Data.Groups[0].Count != 2 ||
		payload.Data.Groups[1].Name != "n" || payload.Data.Groups[1].Count != 4 {
		t.Fatalf("groups = %+v, want g/2 + n/4", payload.Data.Groups)
	}
	byKey := map[string]map[string]interface{}{}
	for _, it := range payload.Data.Items {
		byKey[it["key"].(string)] = it
	}
	text := byKey["s_text"]
	if text["enabled"].(bool) {
		t.Fatal("停用状态应原样返回给管理页")
	}
	if text["value_raw"].(string) != "hello" {
		t.Fatalf("value_raw = %v", text["value_raw"])
	}
	if text["default_raw"].(string) != "hello" {
		t.Fatalf("default_raw = %v", text["default_raw"])
	}
	num := byKey["s_number"]
	if num["value"].(float64) != 5 {
		t.Fatalf("number value 应解析成 5, got %v", num["value"])
	}
	opts := num["options"].(map[string]interface{})
	if opts["unit"].(string) != "元" {
		t.Fatalf("options.unit 未回填: %v", opts["unit"])
	}
	radio := byKey["s_radio"]
	if radio["value"].(string) != "a" {
		t.Fatalf("radio value 应为默认 a, got %v", radio["value"])
	}
	jsonv := byKey["s_json"]
	show, ok := jsonv["value"].(map[string]interface{})["show"]
	if !ok || show != true {
		t.Fatalf("json 值解析失败: %v", jsonv["value"])
	}
}

// PUT 一次只改一个 key 的 value；成功后返回最新列表，其他字段保持不变。
func TestHandleUpdateSingleValueOnlyChangesValue(t *testing.T) {
	seedSampleDefs(t)
	db := newTestDB(t)
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	before := mustEntityByKey(t, db, "s_text")
	// 修改值。
	body := `{"items":[{"key":"s_text","value":"world"}]}`
	r := newTestRouter(t, db)
	w := doRequest(t, r, http.MethodPut, "/api/business-configs", "admin", []byte(body))
	if w.Code != http.StatusOK {
		t.Fatalf("PUT 状态 = %d body=%s", w.Code, w.Body.String())
	}
	after := mustEntityByKey(t, db, "s_text")
	if after.Value != "world" {
		t.Fatalf("value 未更新: %q", after.Value)
	}
	if after.Name != before.Name || after.Type != before.Type || after.Group != before.Group ||
		after.Sort != before.Sort || after.Description != before.Description ||
		after.Enabled != before.Enabled || after.System != before.System {
		t.Fatalf("非 value 字段被改: before=%+v after=%+v", before, after)
	}
}

// PUT 只改值：请求里带其他字段（name/type/enabled）应被拒绝，且不改任何东西。
// 这是「管理员只改值，不改键/类型/标签」硬约束的实现——strict decoder。
func TestHandleUpdateRejectsNonValueFields(t *testing.T) {
	seedSampleDefs(t)
	db := newTestDB(t)
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	cases := []string{
		`{"items":[{"key":"s_text","value":"x","name":"改名"}]}`,
		`{"items":[{"key":"s_text","value":"x","type":"number"}]}`,
		`{"items":[{"key":"s_text","value":"x","enabled":false}]}`,
		`{"items":[{"key":"s_text","value":"x","options":{}}]}`,
		`{"items":[{"key":"s_text","value":"x","system":true}]}`,
		`{"items":[{"key":"s_text","value":"x"}],"extra":"越权字段"}`,
	}
	before := mustEntityByKey(t, db, "s_text")
	r := newTestRouter(t, db)
	for i, body := range cases {
		w := doRequest(t, r, http.MethodPut, "/api/business-configs", "admin", []byte(body))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("case %d 期望 400, got %d body=%s", i, w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), "无效") && !strings.Contains(w.Body.String(), "未知") {
			t.Fatalf("case %d 错误消息应说明字段无效: %s", i, w.Body.String())
		}
	}
	after := mustEntityByKey(t, db, "s_text")
	if after.Value != before.Value {
		t.Fatalf("被拒的 PUT 不该改数据: before=%v after=%v", before.Value, after.Value)
	}
}

// PUT 校验类型 / 范围：非法值一律 400，且整批不落。
func TestHandleUpdateTypeAndRangeFailures(t *testing.T) {
	seedSampleDefs(t)
	db := newTestDB(t)
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	r := newTestRouter(t, db)
	cases := []struct {
		name string
		body string
		want string
	}{
		{name: "switch 收字符串", body: `{"items":[{"key":"s_switch","value":"true"}]}`, want: "布尔"},
		{name: "number 越界", body: `{"items":[{"key":"s_number","value":999}]}`, want: "不能大于 10"},
		{name: "radio 未知选项", body: `{"items":[{"key":"s_radio","value":"zzz"}]}`, want: "不在 options"},
		{name: "multiselect 未知选项", body: `{"items":[{"key":"s_multi","value":["zzz"]}]}`, want: "不在 options"},
		{name: "json 缺固定字段", body: `{"items":[{"key":"s_json","value":{}}]}`, want: "缺少固定字段"},
		{name: "text 类型不匹配", body: `{"items":[{"key":"s_text","value":123}]}`, want: "字符串"},
		{name: "未注册 key", body: `{"items":[{"key":"ghost","value":"x"}]}`, want: "未注册"},
		{name: "items 空", body: `{"items":[]}`, want: "不能为空"},
		{name: "key 重复", body: `{"items":[{"key":"s_text","value":"a"},{"key":"s_text","value":"b"}]}`, want: "重复"},
	}
	before := mustEntityByKey(t, db, "s_text")
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := doRequest(t, r, http.MethodPut, "/api/business-configs", "admin", []byte(tc.body))
			if w.Code != http.StatusBadRequest {
				t.Fatalf("期望 400, got %d body=%s", w.Code, w.Body.String())
			}
			if !strings.Contains(w.Body.String(), tc.want) {
				t.Fatalf("错误消息应含 %q, got %s", tc.want, w.Body.String())
			}
			if after := mustEntityByKey(t, db, "s_text"); after.Value != before.Value {
				t.Fatalf("失败的 PUT 改了其他数据: %v", after.Value)
			}
		})
	}
}

// 批量原子性：一批两项，其中一项非法 → 整批回滚（要么全改要么全不改）。
func TestHandleUpdateBatchAtomicity(t *testing.T) {
	seedSampleDefs(t)
	db := newTestDB(t)
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	beforeText := mustEntityByKey(t, db, "s_text").Value
	beforeSwitch := mustEntityByKey(t, db, "s_switch").Value
	// 第 1 项合法，第 2 项非法（radio 越界）。
	body := `{"items":[{"key":"s_text","value":"changed"},{"key":"s_radio","value":"ghost"}]}`
	r := newTestRouter(t, db)
	w := doRequest(t, r, http.MethodPut, "/api/business-configs", "admin", []byte(body))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("期望 400, got %d", w.Code)
	}
	if got := mustEntityByKey(t, db, "s_text").Value; got != beforeText {
		t.Fatalf("合法项被写入（应原子回滚）: %q", got)
	}
	if got := mustEntityByKey(t, db, "s_switch").Value; got != beforeSwitch {
		t.Fatalf("无关项被改: %q", got)
	}
}

// 批量正常路径：一次改多个，全部生效并返回最新 items。
func TestHandleUpdateBatchSuccess(t *testing.T) {
	seedSampleDefs(t)
	db := newTestDB(t)
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	body := `{"items":[
		{"key":"s_text","value":"world"},
		{"key":"s_switch","value":true},
		{"key":"s_number","value":8},
		{"key":"s_radio","value":"b"},
		{"key":"s_multi","value":["a","b"]},
		{"key":"s_json","value":{"show":false}}]}`
	r := newTestRouter(t, db)
	w := doRequest(t, r, http.MethodPut, "/api/business-configs", "admin", []byte(body))
	if w.Code != http.StatusOK {
		t.Fatalf("PUT 状态 = %d body=%s", w.Code, w.Body.String())
	}
	if v := mustEntityByKey(t, db, "s_text").Value; v != "world" {
		t.Errorf("s_text = %q", v)
	}
	if v := mustEntityByKey(t, db, "s_switch").Value; v != "true" {
		t.Errorf("s_switch = %q", v)
	}
	if v := mustEntityByKey(t, db, "s_number").Value; v != "8" {
		t.Errorf("s_number = %q", v)
	}
	if v := mustEntityByKey(t, db, "s_json").Value; !strings.Contains(v, `"show":false`) {
		t.Errorf("s_json = %q", v)
	}
}

// PUT 成功响应必须与 GET 使用同一套视图组装：
// 已注册但未落库的项要按默认值补齐，库里已下线的脏孤儿行不能让提交成功的 PUT 返回 500。
func TestHandleUpdateResponseReusesListTolerance(t *testing.T) {
	seedSampleDefs(t)
	db := newTestDB(t)
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	// 让 s_switch 暂时没有数据库行（模拟未落库/新注册项）。
	if err := db.Where("`key` = ?", "s_switch").Delete(&Entity{}).Error; err != nil {
		t.Fatal(err)
	}
	// 插入一条已下线且值非法的历史孤儿行。
	if err := db.Create(&Entity{
		Key: "legacy_orphan", Name: "旧配置", Type: "switch", Value: "not-a-bool", Enabled: true,
	}).Error; err != nil {
		t.Fatal(err)
	}
	r := newTestRouter(t, db)
	w := doRequest(t, r, http.MethodPut, "/api/business-configs", "admin",
		[]byte(`{"items":[{"key":"s_text","value":"changed"}]}`))
	if w.Code != http.StatusOK {
		t.Fatalf("PUT 状态 = %d body=%s", w.Code, w.Body.String())
	}
	var payload struct {
		Data struct {
			Items []map[string]interface{} `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatalf("解析响应: %v body=%s", err, w.Body.String())
	}
	byKey := map[string]map[string]interface{}{}
	for _, it := range payload.Data.Items {
		byKey[it["key"].(string)] = it
	}
	if len(payload.Data.Items) != 7 {
		t.Fatalf("items = %d, want 7（6 个已注册 + 1 个孤儿）", len(payload.Data.Items))
	}
	if byKey["s_text"]["value_raw"] != "changed" {
		t.Fatalf("s_text 未更新: %v", byKey["s_text"])
	}
	if _, ok := byKey["s_switch"]; !ok {
		t.Fatal("未落库的已注册项 s_switch 未按默认值补齐")
	}
	orphan, ok := byKey["legacy_orphan"]
	if !ok {
		t.Fatal("孤儿行应保留返回")
	}
	if orphan["enabled"].(bool) {
		t.Fatal("孤儿行 Enabled 必须强制为 false")
	}
}

// 并发写同一 key：SQLite MaxOpenConns=1，事务串行；不允许出现部分写或崩溃。
// 与 AGENTS.md「并发好」硬要求一致。
func TestHandleUpdateConcurrentSameKey(t *testing.T) {
	seedSampleDefs(t)
	db := newTestDB(t)
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	r := newTestRouter(t, db)
	const workers = 20
	var wg sync.WaitGroup
	errs := make(chan string, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			body := `{"items":[{"key":"s_text","value":"v-` + strconv.Itoa(idx) + `"}]}`
			w := doRequest(t, r, http.MethodPut, "/api/business-configs", "admin", []byte(body))
			if w.Code != http.StatusOK {
				errs <- w.Body.String()
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatalf("并发 PUT 出现非 200: %s", e)
	}
	// 最后落库的一定是 workers 里的某个 v-N。
	v := mustEntityByKey(t, db, "s_text").Value
	if !strings.HasPrefix(v, "v-") {
		t.Fatalf("并发写结果异常: %q", v)
	}
}

// 写操作要有审计：audit_logs 里必须有一行 action=businessconfig.update target=business_config。
// 与 core/sysconfig 的 audit 挂载方式同源（audit.Log），不改 audit 包。
func TestHandleUpdateWritesAuditLog(t *testing.T) {
	seedSampleDefs(t)
	db := newTestDB(t)
	// 审计落在 database.AuditLog 表里，需要一起 AutoMigrate。
	if err := db.AutoMigrate(&database.AuditLog{}); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	r := newTestRouter(t, db)
	w := doRequest(t, r, http.MethodPut, "/api/business-configs", "admin",
		[]byte(`{"items":[{"key":"s_text","value":"audited"}]}`))
	if w.Code != http.StatusOK {
		t.Fatalf("PUT 状态 = %d body=%s", w.Code, w.Body.String())
	}
	var count int64
	if err := db.Model(&database.AuditLog{}).
		Where("target_type = ? AND action = ?", TargetType, ActionUpdate).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("审计行数 = %d, want 1", count)
	}
}

// 未授权请求（没有 role=admin）访问 PUT 应被 admin 组拦下（403）；GET 登录用户可访问。
// 与 AGENTS.md「权限：读给登录用户，改仅管理员」口径一致。
func TestHandleUpdateRequiresAdmin(t *testing.T) {
	seedSampleDefs(t)
	db := newTestDB(t)
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	r := newTestRouter(t, db)
	w := doRequest(t, r, http.MethodPut, "/api/business-configs", "user",
		[]byte(`{"items":[{"key":"s_text","value":"x"}]}`))
	if w.Code != http.StatusForbidden {
		t.Fatalf("普通用户 PUT 应 403, got %d", w.Code)
	}
	if w := doRequest(t, r, http.MethodGet, "/api/business-configs", "user", nil); w.Code != http.StatusOK {
		t.Fatalf("普通用户 GET 应 200, got %d", w.Code)
	}
}

// 更新未落库但已注册的关键字：走 seedOne 分支补种一次再改，不 500。
// （应用忘了在 Migrate 里调 businessconfig.Migrate 时的兜底）
func TestHandleUpdateAutoSeedsMissingRow(t *testing.T) {
	seedSampleDefs(t)
	db := newTestDB(t)
	// 故意不 Migrate，直接 PUT：应自动补种一条并落新值。
	r := newTestRouter(t, db)
	w := doRequest(t, r, http.MethodPut, "/api/business-configs", "admin",
		[]byte(`{"items":[{"key":"s_text","value":"auto-seed"}]}`))
	if w.Code != http.StatusOK {
		t.Fatalf("PUT 状态 = %d body=%s", w.Code, w.Body.String())
	}
	if got := mustEntityByKey(t, db, "s_text").Value; got != "auto-seed" {
		t.Fatalf("补种 + 改值失败, got %q", got)
	}
}

// 库里出现注册表没有的 orphan 行：GET 应仍然返回（Enabled 强制 false，值保留原文）。
// 让管理页能显式提示「已下线」而不是让用户看不见又改不掉。
func TestHandleListIncludesOrphanRows(t *testing.T) {
	seedSampleDefs(t)
	db := newTestDB(t)
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&Entity{
		Key: "orphan_x", Name: "已下线", Type: "text", Value: "legacy", Enabled: true,
	}).Error; err != nil {
		t.Fatal(err)
	}
	r := newTestRouter(t, db)
	w := doRequest(t, r, http.MethodGet, "/api/business-configs", "admin", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET 状态 = %d", w.Code)
	}
	var payload struct {
		Data struct {
			Items []map[string]interface{} `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, it := range payload.Data.Items {
		if it["key"] == "orphan_x" {
			found = true
			if it["enabled"] != false {
				t.Fatalf("orphan 行必须强制 enabled=false, got %v", it["enabled"])
			}
		}
	}
	if !found {
		t.Fatal("orphan 行没出现在 GET")
	}
}

// mustEntityByKey 从库里按 key 取一行，取不到 fatal。
func mustEntityByKey(t *testing.T, db *gorm.DB, key string) Entity {
	t.Helper()
	var row Entity
	if err := db.Where("`key` = ?", key).First(&row).Error; err != nil {
		t.Fatalf("读 %q 失败: %v", key, err)
	}
	return row
}
