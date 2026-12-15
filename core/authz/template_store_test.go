package authz

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

func newTplDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	return db
}

func TestSaveLoadDeleteRoundTrip(t *testing.T) {
	snapshotTemplateRegistry(t)
	m := demoMatrix(t)
	db := newTplDB(t)

	// 表由 ensureTemplateTable 兜底创建（即使应用没调 RegisterModels）
	if err := SaveTemplate(db, "care_giver", "照护者", []string{"item:view", "item:edit", "item:edit"}); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := db.Model(&AuthzTemplate{}).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("建表+落库失败: %d %v", count, err)
	}
	// 内存同步
	if g, ok := GetTemplate("care_giver"); !ok || g.DisplayName != "照护者" || len(g.Caps) != 2 {
		t.Fatalf("内存未同步: %+v", g)
	}
	// upsert：同键再存 = 更新而非追加
	if err := SaveTemplate(db, "care_giver", "照护者v2", []string{"item:view"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&AuthzTemplate{}).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("upsert 应更新原行: %d %v", count, err)
	}
	if g, _ := GetTemplate("care_giver"); g.DisplayName != "照护者v2" {
		t.Fatalf("覆盖显示名失败: %+v", g)
	}
	// 展开语义在「重启回灌」前后一致
	before, err := m.TemplatePermissions("care_giver")
	if err != nil {
		t.Fatal(err)
	}
	if err := UnregisterTemplate("care_giver"); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadTemplates(db)
	if err != nil || loaded != 1 {
		t.Fatalf("回灌 %d 个: %v", loaded, err)
	}
	after, err := m.TemplatePermissions("care_giver")
	if err != nil || after != before {
		t.Fatalf("重启前后展开不一致: %s vs %s (%v)", after, before, err)
	}
	// 管理员改过的库版覆盖代码版
	if err := RegisterTemplate("code_tpl", "代码版", []string{"item:view"}); err != nil {
		t.Fatal(err)
	}
	if err := SaveTemplate(db, "code_tpl", "库版", []string{"member:view"}); err != nil {
		t.Fatal(err)
	}
	if err := UnregisterTemplate("code_tpl"); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadTemplates(db); err != nil {
		t.Fatal(err)
	}
	if g, _ := GetTemplate("code_tpl"); g.DisplayName != "库版" {
		t.Fatalf("应以库为准: %+v", g)
	}
	// 删除：库与内存同清；再删报不存在
	if err := DeleteTemplate(db, "code_tpl"); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&AuthzTemplate{}).Where("key = ?", "code_tpl").Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("库行未删: %d %v", count, err)
	}
	if _, ok := GetTemplate("code_tpl"); ok {
		t.Fatal("内存残留")
	}
	if err := DeleteTemplate(db, "code_tpl"); !errors.Is(err, ErrTemplateNotFound) {
		t.Fatalf("重复删除应报 ErrTemplateNotFound: %v", err)
	}
	// 只登记在代码（从未落库）的模板也能被 DeleteTemplate 清掉
	if err := RegisterTemplate("mem_only", "纯内存", nil); err != nil {
		t.Fatal(err)
	}
	if err := DeleteTemplate(db, "mem_only"); err != nil {
		t.Fatalf("纯内存模板删除应成功: %v", err)
	}
}

func TestSaveTemplateRejectsBuiltinAndBadShape(t *testing.T) {
	snapshotTemplateRegistry(t)
	db := newTplDB(t)
	if err := ensureTemplateTable(db); err != nil {
		t.Fatal(err)
	}
	if err := SaveTemplate(db, TemplateAll, "冒充全部", nil); !errors.Is(err, ErrTemplateBuiltin) {
		t.Fatalf("保存内置键应报 ErrTemplateBuiltin: %v", err)
	}
	if err := SaveTemplate(db, "BAD KEY", "x", nil); !errors.Is(err, ErrTemplateInvalid) {
		t.Fatalf("坏键应报 ErrTemplateInvalid: %v", err)
	}
	var count int64
	if err := db.Model(&AuthzTemplate{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("校验失败不得写库: %d %v", count, err)
	}
	if err := DeleteTemplate(db, TemplateNone); !errors.Is(err, ErrTemplateBuiltin) {
		t.Fatalf("删除内置应报 ErrTemplateBuiltin: %v", err)
	}
}

func TestLoadTemplatesSkipsDirtyRows(t *testing.T) {
	snapshotTemplateRegistry(t)
	db := newTplDB(t)
	if err := ensureTemplateTable(db); err != nil {
		t.Fatal(err)
	}
	// 手写脏行：坏 JSON、非法键名、撞内置键、合法行、空 caps 行
	rows := []AuthzTemplate{
		{Key: "dirty_caps", DisplayName: "坏caps", Caps: "not-json{{{"},
		{Key: "Bad Key", DisplayName: "坏键", Caps: "[]"},
		{Key: TemplateAll, DisplayName: "冒充内置", Caps: "[]"},
		{Key: "ok_tpl", DisplayName: "好模板", Caps: `["item:view"]`},
		{Key: "empty_tpl", DisplayName: "空勾选", Caps: ""},
	}
	for i := range rows {
		if err := db.Create(&rows[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	loaded, err := LoadTemplates(db)
	if err != nil {
		t.Fatal(err)
	}
	if loaded != 2 {
		t.Fatalf("应只回灌 2 个合法模板: %d", loaded)
	}
	if _, ok := GetTemplate("ok_tpl"); !ok {
		t.Fatal("合法模板丢失")
	}
	if g, ok := GetTemplate("empty_tpl"); !ok || len(g.Caps) != 0 {
		t.Fatal("空 caps 行应视为空勾选模板")
	}
	if _, ok := GetTemplate("dirty_caps"); ok {
		t.Fatal("坏 JSON 行不应入库生效")
	}
}

func TestEnsureTemplateTableOnClosedDB(t *testing.T) {
	snapshotTemplateRegistry(t)
	// 数据库故障路径：Save/Delete/Load 返回错误且不动内存
	file := t.TempDir() + "/broken.db"
	db, err := gorm.Open(sqlite.Open(file), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureTemplateTable(db); err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	if err := SaveTemplate(db, "after_close", "关库后保存", []string{"item:view"}); err == nil {
		t.Fatal("已关闭的库应报错")
	}
	if _, ok := GetTemplate("after_close"); ok {
		t.Fatal("库写失败不得污染内存")
	}
	if err := DeleteTemplate(db, "after_close"); err == nil {
		t.Fatal("已关闭的库删除应报错")
	}
	if _, err := LoadTemplates(db); err == nil {
		t.Fatal("已关闭的库回灌应报错")
	}
}

func TestAuthzTemplateTableName(t *testing.T) {
	if got := (AuthzTemplate{}).TableName(); got != "authz_templates" {
		t.Fatalf("表名应为 authz_templates，实际 %s", got)
	}
}

// ===== HTTP 面 =====

func newTplEnv(t *testing.T, withStore bool) (*gin.Engine, *gorm.DB, *Matrix) {
	t.Helper()
	snapshotTemplateRegistry(t)
	m := demoMatrix(t)
	var db *gorm.DB
	if withStore {
		db = newTplDB(t)
	}
	gin.SetMode(gin.TestMode)
	g := gin.New()
	api := g.Group("/api")
	if withStore {
		RegisterRoutesWithStore(api, m, db)
	} else {
		RegisterRoutes(api, m)
	}
	return g, db, m
}

type tplEnvelope struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    struct {
		Templates []TemplateView `json:"templates"`
	} `json:"data"`
}

func doTplJSON(t *testing.T, g *gin.Engine, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body == nil {
		reader = strings.NewReader("")
	} else {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = strings.NewReader(string(b))
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	g.ServeHTTP(w, req)
	return w
}

func listTplViews(t *testing.T, g *gin.Engine) []TemplateView {
	t.Helper()
	w := doTplJSON(t, g, "GET", "/api/authz/templates", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET 应 200: %d %s", w.Code, w.Body.String())
	}
	var env tplEnvelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("解析响应失败: %v body=%s", err, w.Body.String())
	}
	return env.Data.Templates
}

func findTplView(views []TemplateView, key string) (TemplateView, bool) {
	for _, v := range views {
		if v.Key == key {
			return v, true
		}
	}
	return TemplateView{}, false
}

func TestTemplateRoutesReadOnly(t *testing.T) {
	g, _, _ := newTplEnv(t, false)
	if err := RegisterTemplate("ro_tpl", "只读面", []string{"item:view"}); err != nil {
		t.Fatal(err)
	}
	views := listTplViews(t, g)
	if len(views) != 4 {
		t.Fatalf("模板数错: %d", len(views))
	}
	fr, _ := findTplView(views, TemplateFollowRole)
	if !fr.Builtin || fr.Permissions != "" || !fr.Valid {
		t.Fatalf("follow_role 视图错: %+v", fr)
	}
	fr, _ = findTplView(views, TemplateNone)
	if fr.Permissions != "[]" || !fr.Valid {
		t.Fatalf("none 视图错: %+v", fr)
	}
	fr, _ = findTplView(views, "ro_tpl")
	if fr.Permissions != `["item:view"]` || !fr.Valid || fr.Builtin {
		t.Fatalf("自定义视图错: %+v", fr)
	}
	// 残留脏模板也要列出（valid=false + 原因），不能从界面上消失
	if err := RegisterTemplate("ghost_tpl", "残留", []string{"ghost:key"}); err != nil {
		t.Fatal(err)
	}
	fr, ok := findTplView(listTplViews(t, g), "ghost_tpl")
	if !ok || fr.Valid || !strings.Contains(fr.Reason, "ghost:key") {
		t.Fatalf("脏模板应列 valid=false 并给原因: %+v", fr)
	}
	// 只读面没有写路由（gin 默认 HEAD 自动挂到 GET，POST 应 404）
	if c := doTplJSON(t, g, "POST", "/api/authz/templates", gin.H{"key": "x1", "display_name": "x"}); c.Code == http.StatusOK || c.Code == http.StatusCreated {
		t.Fatalf("只读面不应有可用的 POST: %d", c.Code)
	}
}

func TestTemplateRoutesSaveDelete(t *testing.T) {
	g, db, m := newTplEnv(t, true)
	// 保存（乱序勾选入库）
	w := doTplJSON(t, g, "POST", "/api/authz/templates", gin.H{"key": "care", "display_name": "照护", "caps": []string{"item:delete", "item:view", "item:view"}})
	if w.Code != http.StatusOK {
		t.Fatalf("保存应 200: %d %s", w.Code, w.Body.String())
	}
	var postEnv struct {
		Code int          `json:"code"`
		Data TemplateView `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &postEnv); err != nil {
		t.Fatal(err)
	}
	if postEnv.Data.Key != "care" || postEnv.Data.Permissions != `["item:view","item:delete"]` || !postEnv.Data.Valid {
		t.Fatalf("POST 回显错: %+v", postEnv.Data)
	}
	// 列表能看到且已按权威顺序展开
	fr, ok := findTplView(listTplViews(t, g), "care")
	if !ok || fr.Permissions != `["item:view","item:delete"]` || !fr.Valid {
		t.Fatalf("列表视图错: %+v", fr)
	}
	// 跨空间克隆：直接传某成员 permissions 原文（乱序）
	if c := doTplJSON(t, g, "POST", "/api/authz/templates", gin.H{"key": "from_a", "display_name": "从A克隆", "permissions": `["member:view","item:view"]`}); c.Code != http.StatusOK {
		t.Fatalf("克隆保存应 200: %d %s", c.Code, c.Body.String())
	}
	fr, ok = findTplView(listTplViews(t, g), "from_a")
	if !ok || fr.Permissions != `["item:view","member:view"]` {
		t.Fatalf("克隆视图错: %+v", fr)
	}
	// 应用到成员：展开文本过判定，与 A 手工勾选完全等价
	ka, ea := m.ParseOverride(`["member:view","item:view"]`)
	kb, eb := m.ParseOverride(fr.Permissions)
	for _, role := range []string{"", "member", "restricted", "editor", "owner"} {
		for _, key := range m.Keys() {
			if m.Allowed(role, ka, ea, key) != m.Allowed(role, kb, eb, key) {
				t.Fatalf("HTTP 链路克隆后判定漂移: %s/%s", role, key)
			}
		}
	}
	// 库内确实落了两行
	var count int64
	if err := db.Model(&AuthzTemplate{}).Count(&count).Error; err != nil || count != 2 {
		t.Fatalf("库行数 %d: %v", count, err)
	}
	// 撞内置键 → 400；坏键名 → 400
	if c := doTplJSON(t, g, "POST", "/api/authz/templates", gin.H{"key": TemplateNone, "display_name": "冒充"}); c.Code != http.StatusBadRequest {
		t.Fatalf("内置键应 400: %d", c.Code)
	}
	if c := doTplJSON(t, g, "POST", "/api/authz/templates", gin.H{"key": "Bad Key", "display_name": "坏"}); c.Code != http.StatusBadRequest {
		t.Fatalf("坏键应 400: %d", c.Code)
	}
	// caps 含当前矩阵不认识的能力键 → 400，且不能落库
	if c := doTplJSON(t, g, "POST", "/api/authz/templates", gin.H{"key": "bad_caps", "display_name": "坏能力", "caps": []string{"item:view", "ghost:key"}}); c.Code != http.StatusBadRequest {
		t.Fatalf("非法能力键应 400: %d %s", c.Code, c.Body.String())
	}
	if _, ok := findTplView(listTplViews(t, g), "bad_caps"); ok {
		t.Fatal("非法能力键模板不应落库")
	}
	// 克隆源是脏数据 → 400
	if c := doTplJSON(t, g, "POST", "/api/authz/templates", gin.H{"key": "bad_src", "display_name": "坏源", "permissions": "坏数据{{{"}); c.Code != http.StatusBadRequest {
		t.Fatalf("脏克隆源应 400: %d %s", c.Code, c.Body.String())
	}
	// 空 permissions 且无 caps → 合法的具名零权限模板
	if c := doTplJSON(t, g, "POST", "/api/authz/templates", gin.H{"key": "zero_named", "display_name": "具名零权限"}); c.Code != http.StatusOK {
		t.Fatalf("具名零权限应 200: %d", c.Code)
	}
	fr, _ = findTplView(listTplViews(t, g), "zero_named")
	if fr.Permissions != "[]" || !fr.Valid {
		t.Fatalf("具名零权限展开错: %+v", fr)
	}
	// 脏 JSON 请求体 → 400
	req := httptest.NewRequest("POST", "/api/authz/templates", strings.NewReader("{{{"))
	req.Header.Set("Content-Type", "application/json")
	w2 := httptest.NewRecorder()
	g.ServeHTTP(w2, req)
	if w2.Code != http.StatusBadRequest {
		t.Fatalf("脏请求体应 400: %d", w2.Code)
	}
	// 删除：成功 → 200 并从列表消失
	if c := doTplJSON(t, g, "DELETE", "/api/authz/templates/care", nil); c.Code != http.StatusOK {
		t.Fatalf("删除应 200: %d %s", c.Code, c.Body.String())
	}
	if _, ok := findTplView(listTplViews(t, g), "care"); ok {
		t.Fatal("删除后列表仍有")
	}
	// 删内置 → 400；删不存在 → 404
	if c := doTplJSON(t, g, "DELETE", "/api/authz/templates/"+TemplateAll, nil); c.Code != http.StatusBadRequest {
		t.Fatalf("删内置应 400: %d", c.Code)
	}
	if c := doTplJSON(t, g, "DELETE", "/api/authz/templates/never_existed", nil); c.Code != http.StatusNotFound {
		t.Fatalf("删不存在应 404: %d", c.Code)
	}
}

func TestTemplateRoutesDBFailureIs500(t *testing.T) {
	g, db, _ := newTplEnv(t, true)
	// 先走一次成功建表，再关库，保证错误来自真实 IO 而不是表缺失路径之外的噪声
	if err := ensureTemplateTable(db); err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	c := doTplJSON(t, g, "POST", "/api/authz/templates", gin.H{"key": "late_db", "display_name": "库故障", "caps": []string{"item:view"}})
	if c.Code != http.StatusInternalServerError {
		t.Fatalf("库故障应 500: %d %s", c.Code, c.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(c.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if msg, _ := body["message"].(string); strings.Contains(msg, "SQLITE") || strings.Contains(msg, "database") || strings.Contains(msg, "disk") {
		t.Fatalf("500 文案不应泄露内部错误: %q", msg)
	}
	if _, ok := GetTemplate("late_db"); ok {
		t.Fatal("500 后内存不应有半成品")
	}
}
