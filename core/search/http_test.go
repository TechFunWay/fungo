// http_test.go：GET /api/search 端到端（gin + 临时 SQLite）——参数校验、
// 停用模块 1004、partial 透出、每源额度、身份透传、元数据端点。
package search

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/TechFunWay/appforge/core/apps"
	"github.com/TechFunWay/appforge/core/response"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// envelope 是底座统一响应体。
type envelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// newSearchRouter 造一个带假 RequireAuth 的引擎：userID 从 header 取，
// 空间走本件默认解析器（上下文里的 spaceID）。与底座中间件行为等价但不引 core/server。
func newSearchRouter(t *testing.T, db *gorm.DB) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	api := r.Group("/api")
	api.Use(func(c *gin.Context) {
		c.Set("userID", uint(7))
		c.Set("username", "tester")
		c.Set("role", c.GetHeader("X-Test-Role"))
		if raw := c.GetHeader("X-Test-Space"); raw != "" {
			c.Set(ctxSpaceID, parseSpaceOrZero(raw))
		}
		c.Next()
	})
	RegisterRoutes(api, db)
	return r
}

func parseSpaceOrZero(raw string) uint {
	if raw == "8" {
		return 8
	}
	return 7
}

func doGet(t *testing.T, r *gin.Engine, path, space string) (*httptest.ResponseRecorder, envelope) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if space != "" {
		req.Header.Set("X-Test-Space", space)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var env envelope
	if w.Code == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("解析响应 %s: %v", w.Body.String(), err)
		}
	}
	return w, env
}

func decodeResp(t *testing.T, env envelope) Response {
	t.Helper()
	var out Response
	if err := json.Unmarshal(env.Data, &out); err != nil {
		t.Fatalf("解析 data %s: %v", string(env.Data), err)
	}
	return out
}

// 正常路径：一个框搜到两个模块的结果，顺序按相关度。
func TestSearchEndpointHappyPath(t *testing.T) {
	resetRegistry(t)
	db := newTestDB(t)
	RegisterTable(memoSource())
	RegisterTable(choresSource())
	r := newSearchRouter(t, db)

	w, env := doGet(t, r, "/api/search?q=豆腐", "7")
	if w.Code != http.StatusOK || env.Code != response.CodeSuccess {
		t.Fatalf("状态不对: %d %s", w.Code, w.Body.String())
	}
	resp := decodeResp(t, env)
	if resp.Partial || len(resp.Failures) != 0 {
		t.Fatalf("不该有降级: %+v", resp)
	}
	if len(resp.Hits) != 1 || resp.Hits[0].Module != "memo" || resp.Hits[0].Kind != "note" {
		t.Fatalf("命中不对: %+v", resp.Hits)
	}
	// 统一形状的六个字段都要有值（前端只认这一套）。
	hit := resp.Hits[0]
	if hit.ID == "" || hit.Title == "" || hit.Subtitle == "" || hit.Score <= 0 {
		t.Fatalf("结果字段不全: %+v", hit)
	}
}

// 多模块命中时结果里要带上各自的 module/kind，顺序按分数。
func TestSearchEndpointMergesModules(t *testing.T) {
	resetRegistry(t)
	db := newTestDB(t)
	if err := db.Exec("INSERT INTO chores_items (space_id,title,note) VALUES (?,?,?)", 7, "倒垃圾", "每周三").Error; err != nil {
		t.Fatal(err)
	}
	RegisterTable(memoSource())
	RegisterTable(choresSource())
	r := newSearchRouter(t, db)

	w, env := doGet(t, r, "/api/search?q=垃圾", "7")
	if w.Code != http.StatusOK {
		t.Fatalf("状态 %d: %s", w.Code, w.Body.String())
	}
	resp := decodeResp(t, env)
	if len(resp.Hits) == 0 {
		t.Fatalf("该搜到家务: %+v", resp)
	}
	if resp.Hits[0].Module != "chores" {
		t.Fatalf("家务结果该排前面: %+v", resp.Hits)
	}
}

// q 缺失 / 全空白 → 400，且不打库。
func TestSearchEndpointValidatesQuery(t *testing.T) {
	resetRegistry(t)
	RegisterTable(memoSource())
	r := newSearchRouter(t, newTestDB(t))
	for _, path := range []string{"/api/search", "/api/search?q=", "/api/search?q=%20%20", "/api/search?q=%09"} {
		w, _ := doGet(t, r, path, "7")
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s 应 400，得到 %d", path, w.Code)
		}
		if !strings.Contains(w.Body.String(), "搜索关键词") {
			t.Fatalf("文案要人话: %s", w.Body.String())
		}
	}
}

// module= 只搜一个模块；未知模块 → 空结果（200，不是 404）。
func TestSearchEndpointModuleFilter(t *testing.T) {
	resetRegistry(t)
	db := newTestDB(t)
	RegisterTable(memoSource())
	RegisterTable(choresSource())
	r := newSearchRouter(t, db)

	_, env := doGet(t, r, "/api/search?q=豆腐&module=memo", "7")
	if resp := decodeResp(t, env); len(resp.Hits) != 1 || resp.Hits[0].Module != "memo" {
		t.Fatalf("module 过滤没生效: %+v", resp.Hits)
	}
	_, env = doGet(t, r, "/api/search?q=豆腐&module=ghost", "7")
	if resp := decodeResp(t, env); len(resp.Hits) != 0 {
		t.Fatalf("未知模块不该有结果: %+v", resp.Hits)
	}
}

// 显式搜一个被停用的模块 → 404 + 1004，与模块守卫同一口径（设计 3.1）。
func TestSearchEndpointDisabledModule1004(t *testing.T) {
	resetRegistry(t)
	db := newTestDB(t)
	apps.Register(apps.App{Name: "memo", RoutePrefix: "/memo"})
	t.Cleanup(func() {
		reloadAppsState(t, func(*gorm.DB) (map[string]bool, error) { return map[string]bool{}, nil })
	})
	RegisterTable(memoSource())
	r := newSearchRouter(t, db)

	// 停用前正常。
	if w, _ := doGet(t, r, "/api/search?q=豆腐&module=memo", "7"); w.Code != http.StatusOK {
		t.Fatalf("启用时应 200，得到 %d", w.Code)
	}

	reloadAppsState(t, func(*gorm.DB) (map[string]bool, error) {
		return map[string]bool{"memo": true}, nil
	})
	w, _ := doGet(t, r, "/api/search?q=豆腐&module=memo", "7")
	if w.Code != http.StatusNotFound {
		t.Fatalf("停用模块应 404，得到 %d: %s", w.Code, w.Body.String())
	}
	var env envelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("解析: %v", err)
	}
	if env.Code != response.CodeModuleDisabled {
		t.Fatalf("业务码应为 1004，得到 %d", env.Code)
	}

	// 不限定模块时不能报错，只是结果里没有它。
	if w, env := doGet(t, r, "/api/search?q=垃圾", "7"); w.Code != http.StatusOK {
		t.Fatalf("整体搜索应 200，得到 %d", w.Code)
	} else if resp := decodeResp(t, env); !containsStr(resp.Skipped, "memo") {
		t.Fatalf("要说明跳过: %+v", resp)
	}
}

// 单源报错 → 200 + partial + 原因（这就是设计要求的降级口径）。
func TestSearchEndpointPartialOnSourceFailure(t *testing.T) {
	resetRegistry(t)
	db := newTestDB(t)
	Register(&fakeSource{module: "good", kind: "item", hits: []Hit{mkHit("good", "item", "1", 3)}})
	Register(&fakeSource{module: "bad", kind: "item", err: errors.New("查库失败")})
	r := newSearchRouter(t, db)

	w, env := doGet(t, r, "/api/search?q=关键词", "7")
	if w.Code != http.StatusOK {
		t.Fatalf("单源失败不该 5xx，得到 %d", w.Code)
	}
	resp := decodeResp(t, env)
	if !resp.Partial || len(resp.Failures) != 1 || resp.Failures[0].Module != "bad" {
		t.Fatalf("要透出 partial 与原因: %+v", resp)
	}
	if !strings.Contains(resp.Failures[0].Reason, "查库失败") {
		t.Fatalf("原因要带上游错误: %s", resp.Failures[0].Reason)
	}
	if len(resp.Hits) != 1 {
		t.Fatalf("好源的结果要保留: %+v", resp.Hits)
	}
}

// limit 参数：默认 20、非法回落默认、超上限夹住。
func TestSearchEndpointLimitClamping(t *testing.T) {
	resetRegistry(t)
	many := make([]Hit, 0, 120)
	for i := 0; i < 120; i++ {
		many = append(many, mkHit("memo", "note", string(rune('a'+i%26))+itoa(i), float64(120-i)))
	}
	Register(&fakeSource{module: "memo", kind: "note", hits: many})
	r := newSearchRouter(t, newTestDB(t))

	_, env := doGet(t, r, "/api/search?q=关键词", "7")
	if resp := decodeResp(t, env); resp.Limit != DefaultLimit || len(resp.Hits) != DefaultLimit {
		t.Fatalf("默认 limit 不对: %d / %d", resp.Limit, len(resp.Hits))
	}
	_, env = doGet(t, r, "/api/search?q=关键词&limit=abc", "7")
	if resp := decodeResp(t, env); resp.Limit != DefaultLimit {
		t.Fatalf("非法 limit 应回落默认: %d", resp.Limit)
	}
	_, env = doGet(t, r, "/api/search?q=关键词&limit=99999", "7")
	if resp := decodeResp(t, env); resp.Limit != MaxLimit || len(resp.Hits) != MaxLimit {
		t.Fatalf("超大 limit 应夹到上限: %d / %d", resp.Limit, len(resp.Hits))
	}
	_, env = doGet(t, r, "/api/search?q=关键词&limit=-1", "7")
	if resp := decodeResp(t, env); resp.Limit != DefaultLimit {
		t.Fatalf("负 limit 应回落默认: %d", resp.Limit)
	}
}

// 身份透传：UserID 来自登录上下文、SpaceID 来自空间中间件写入的上下文键。
func TestSearchEndpointPassesIdentity(t *testing.T) {
	resetRegistry(t)
	var got Request
	Register(&fakeSource{module: "memo", kind: "note", got: &got, mu: newTestMutex(),
		hits: []Hit{mkHit("memo", "note", "1", 1)}})
	r := newSearchRouter(t, newTestDB(t))
	// ctx 取消时不炸：直接返回空结果（不是 500）。
	// 注意这里必须用**另一个源**（kind=cancelprobe）：Query 对各源是并发调用的，
	// 取消的那次也可能在稍后才写 fakeSource.got，与下面 HTTP 那次的断言互相覆盖
	// （这个用例此前就是偶发红的原因——两个写者共用一个变量）。
	Register(&fakeSource{module: "memo", kind: "cancelprobe", mu: newTestMutex()})
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Query(canceled, nil, "x", Options{Kind: "cancelprobe"}); err != nil {
		t.Fatalf("取消的 ctx 不该整体报错: %v", err)
	}
	_, env := doGet(t, r, "/api/search?q=关键词&kind=note", "8")
	if len(decodeResp(t, env).Hits) != 1 {
		t.Fatal("搜索本身应成功")
	}
	if got.UserID != 7 {
		t.Fatalf("userID 没透传: %+v", got)
	}
	if got.SpaceID != 8 {
		t.Fatalf("spaceID 没从上下文解析: %+v", got)
	}
}

func newTestMutex() *sync.Mutex { return &sync.Mutex{} }

// 没带空间上下文时 SpaceID=0，可见性回调自己决定返回什么（这里是搜不到）。
func TestSearchEndpointWithoutSpaceContext(t *testing.T) {
	resetRegistry(t)
	RegisterTable(memoSource())
	r := newSearchRouter(t, newTestDB(t))
	_, env := doGet(t, r, "/api/search?q=豆腐", "")
	if resp := decodeResp(t, env); len(resp.Hits) != 0 || resp.Partial {
		t.Fatalf("无空间上下文应空结果不报错: %+v", resp)
	}
}

// backend= 非法值 → 400（不能让人以为在用 fts5）。
func TestSearchEndpointRejectsUnknownBackend(t *testing.T) {
	resetRegistry(t)
	RegisterTable(memoSource())
	r := newSearchRouter(t, newTestDB(t))
	if w, _ := doGet(t, r, "/api/search?q=豆腐&backend=nope", "7"); w.Code != http.StatusBadRequest {
		t.Fatalf("未知后端应 400，得到 %d", w.Code)
	}
}

// 一个源都没登记时不能 500：返回空结构，前端显示「还没有可搜索的内容」。
func TestSearchEndpointNoSource(t *testing.T) {
	resetRegistry(t)
	r := newSearchRouter(t, newTestDB(t))
	w, env := doGet(t, r, "/api/search?q=豆腐", "7")
	if w.Code != http.StatusOK {
		t.Fatalf("无源应 200 空结果，得到 %d", w.Code)
	}
	resp := decodeResp(t, env)
	if resp.Hits == nil || len(resp.Hits) != 0 {
		t.Fatalf("Hits 必须是空数组: %v", resp.Hits)
	}
}

// 元数据端点：前端渲染筛选器用，含停用标记。
func TestSearchSourcesEndpoint(t *testing.T) {
	resetRegistry(t)
	RegisterTable(memoSource())
	RegisterTable(choresSource())
	appDB := newTestDB(t)
	apps.Register(apps.App{Name: "chores", RoutePrefix: "/chores"})
	t.Cleanup(func() {
		reloadAppsState(t, func(*gorm.DB) (map[string]bool, error) { return map[string]bool{}, nil })
	})
	reloadAppsState(t, func(*gorm.DB) (map[string]bool, error) {
		return map[string]bool{"chores": true}, nil
	})
	r := newSearchRouter(t, appDB)

	w, env := doGet(t, r, "/api/search/sources", "7")
	if w.Code != http.StatusOK {
		t.Fatalf("元数据端点应 200，得到 %d", w.Code)
	}
	var payload struct {
		Items []SourceInfo `json:"items"`
	}
	if err := json.Unmarshal(env.Data, &payload); err != nil {
		t.Fatalf("解析: %v", err)
	}
	if len(payload.Items) != 2 {
		t.Fatalf("应列出两个源: %+v", payload.Items)
	}
	var enabled, disabled int
	for _, it := range payload.Items {
		if it.Module == "memo" && it.Enabled {
			enabled++
		}
		if it.Module == "chores" && !it.Enabled {
			disabled++
		}
		if it.Kind == "" || it.Backend == "" {
			t.Fatalf("元数据字段不全: %+v", it)
		}
	}
	if enabled != 1 || disabled != 1 {
		t.Fatalf("启停标记不对: %+v", payload.Items)
	}
}

// 空 groups 防御：RegisterRoutes(nil, db) 不许 panic（应用条件装配时会传 nil）。
func TestRegisterRoutesNilGroup(t *testing.T) {
	resetRegistry(t)
	RegisterRoutes(nil, nil)
}

// 自定义 resolver：应用可以按自己的方式决定当前空间与库句柄。
func TestCustomResolvers(t *testing.T) {
	resetRegistry(t)
	db := newTestDB(t)
	var got Request
	Register(&fakeSource{module: "memo", kind: "note", got: &got, mu: newTestMutex(),
		hits: []Hit{mkHit("memo", "note", "1", 1)}})

	SetSpaceResolver(func(c *gin.Context) uint { return 8 })
	SetDBResolver(func(c *gin.Context) *gorm.DB { return db })
	t.Cleanup(func() {
		SetSpaceResolver(nil)
		SetDBResolver(nil)
	})

	gin.SetMode(gin.TestMode)
	r := gin.New()
	api := r.Group("/api")
	api.Use(func(c *gin.Context) { c.Set("userID", uint(3)); c.Next() })
	// 不传 db：走 DBFromContext。
	RegisterRoutes(api, nil)
	w, env := doGet(t, r, "/api/search?q=豆腐", "")
	if w.Code != http.StatusOK {
		t.Fatalf("应 200，得到 %d: %s", w.Code, w.Body.String())
	}
	if len(decodeResp(t, env).Hits) != 1 {
		t.Fatalf("自定义 resolver 的库/空间没生效: %s", w.Body.String())
	}
	if got.SpaceID != 8 || got.UserID != 3 {
		t.Fatalf("自定义解析没透传: %+v", got)
	}
}

// 并发请求 + 启动期注入：解析器的读侧必须加锁，这条用例在 -race 下会抓住裸读。
func TestConcurrentRequestsWithResolvers(t *testing.T) {
	resetRegistry(t)
	db := newTestDB(t)
	RegisterTable(memoSource())
	SetSpaceResolver(func(c *gin.Context) uint { return 7 })
	t.Cleanup(func() { SetSpaceResolver(nil) })
	r := newSearchRouter(t, db)

	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if w, _ := doGet(t, r, "/api/search?q=豆腐", "7"); w.Code != http.StatusOK {
				t.Errorf("并发请求应 200，得到 %d", w.Code)
			}
			// 同时读一次源清单，验证启停快照与注册表的并发读也安全。
			if items := Sources(); len(items) == 0 {
				t.Error("并发读源清单不应为空")
			}
		}()
	}
	wg.Wait()
}

// itoa 是小工具，避免为了一个字符串引入 strconv 让测试导入变长。
func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var buf [8]byte
	n := len(buf)
	for i > 0 {
		n--
		buf[n] = byte('0' + i%10)
		i /= 10
	}
	return string(buf[n:])
}
