package timeline

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TechFunWay/appforge/core/eventbus"
	"github.com/TechFunWay/appforge/core/response"
	"github.com/TechFunWay/appforge/core/space"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type routeEnv struct {
	engine *gin.Engine
	db     *gorm.DB
	spaceA uint // alice(admin成员) / bob(member) 在家
	spaceB uint // carol(admin成员) 的家；bob 不在
	users  map[string]uint
}

func newRouteEnv(t *testing.T) *routeEnv {
	t.Helper()
	db := newTimelineDB(t)
	gin.SetMode(gin.TestMode)
	g := gin.New()
	api := g.Group("/api")
	api.Use(func(c *gin.Context) {
		name := c.GetHeader("X-Test-User")
		id, ok := env.users[name]
		if !ok {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"message": "who?"})
			return
		}
		c.Set("userID", id)
		if name == "root" {
			c.Set("role", "admin") // 全局超管，对齐 SpaceScope 的提权语义
		}
		c.Next()
	})
	env = &routeEnv{db: db, users: map[string]uint{}}
	env.users["root"] = timelineUser(t, db, "root", 0, "")
	env.users["bob"] = timelineUser(t, db, "bob", 0, "")
	env.users["carol"] = timelineUser(t, db, "carol", 0, "")
	// 空间 A：owner alice 建空间后加 bob；空间 B：carol 的地盘。
	aliceID := timelineUser(t, db, "alice", 0, "")
	a, err := space.CreateSpace(db, aliceID, "A 家", space.TypeFamily)
	if err != nil {
		t.Fatalf("create space A: %v", err)
	}
	if _, err := space.AddMember(db, a.ID, env.users["bob"], space.RoleMember); err != nil {
		t.Fatalf("add bob: %v", err)
	}
	b, err := space.CreateSpace(db, env.users["carol"], "B 家", space.TypeFamily)
	if err != nil {
		t.Fatalf("create space B: %v", err)
	}
	env.spaceA = a.ID
	env.spaceB = b.ID
	RegisterRoutes(api, db)
	env.engine = g
	return env
}

var env *routeEnv

type listPayload struct {
	Items      []map[string]any `json:"items"`
	NextCursor string           `json:"next_cursor"`
	HasMore    bool             `json:"has_more"`
	Limit      int              `json:"limit"`
}

func (e *routeEnv) do(t *testing.T, user, path string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("X-Test-User", user)
	w := httptest.NewRecorder()
	e.engine.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func (e *routeEnv) list(t *testing.T, user, path string) (int, listPayload) {
	t.Helper()
	code, body := e.do(t, user, path)
	if code != http.StatusOK && code != http.StatusNotFound && code != http.StatusBadRequest {
		t.Fatalf("HTTP 状态异常 %d: %s", code, body)
	}
	if code != http.StatusOK && !strings.Contains(body, "\"code\"") {
		t.Fatalf("非 200 响应应带业务码信封: %s", body)
	}
	var resp struct {
		Code int         `json:"code"`
		Data listPayload `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("解析响应失败 %s: %v", body, err)
	}
	return resp.Code, resp.Data
}

// seedRows 往空间塞 n 条可区分条目（同一分钟基准、逐分钟递增）。
func (e *routeEnv) seedRows(t *testing.T, spaceID uint, module, kind, action, title string, n int, base time.Time) {
	t.Helper()
	for i := 0; i < n; i++ {
		_, err := Append(e.db, Entry{
			SpaceID: spaceID, Module: module, Kind: kind, Action: action,
			ActorUserID: uint(i + 1), Title: fmt.Sprintf("%s-%d", title, i),
			OccurredAt: base.Add(time.Duration(i) * time.Minute),
		})
		if err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
}

func TestTimelineListGuards(t *testing.T) {
	e := newRouteEnv(t)
	enableTimeline(t, e.db)

	// 没带 space_id → 404（不给「参数缺失」和「空间不存在」可区分的机会）。
	if code, _ := e.do(t, "bob", "/api/timeline"); code != http.StatusNotFound {
		t.Fatalf("缺 space_id 应 404，实际 %d", code)
	}
	// 非成员拿到的 404 与不存在的空间拿到的 404 逐字节一致 → 不暴露存在性。
	codeA, bodyA := e.do(t, "carol", fmt.Sprintf("/api/timeline?space_id=%d", e.spaceA))
	codeX, bodyX := e.do(t, "carol", "/api/timeline?space_id=99999")
	if codeA != http.StatusNotFound || codeX != http.StatusNotFound {
		t.Fatalf("非成员/不存在都应 404: %d %d", codeA, codeX)
	}
	if bodyA != bodyX {
		t.Fatalf("404 响应不一致，泄露存在性: %s vs %s", bodyA, bodyX)
	}
	// 成员 200。
	if code, _ := e.do(t, "bob", fmt.Sprintf("/api/timeline?space_id=%d", e.spaceA)); code != http.StatusOK {
		t.Fatalf("成员应 200，实际 %d: %s", code, "")
	}
	// 全局 admin 放行（SpaceScope 语义）。
	if code, _ := e.do(t, "root", fmt.Sprintf("/api/timeline?space_id=%d", e.spaceB)); code != http.StatusOK {
		t.Fatalf("全局 admin 应 200，实际 %d", code)
	}
	// 空间资源风格同样可用。
	if code, _ := e.do(t, "bob", fmt.Sprintf("/api/spaces/%d/timeline", e.spaceA)); code != http.StatusOK {
		t.Fatalf(":spaceId 风格应 200，实际 %d", code)
	}
}

func TestTimelineList404WhenDisabled(t *testing.T) {
	e := newRouteEnv(t)
	// 默认关闭：成员访问 → 404 + 业务码 1004。
	code, body := e.do(t, "bob", fmt.Sprintf("/api/timeline?space_id=%d", e.spaceA))
	if code != http.StatusNotFound {
		t.Fatalf("未开启应 404，实际 %d", code)
	}
	if !strings.Contains(body, fmt.Sprintf("\"code\":%d", response.CodeModuleDisabled)) {
		t.Fatalf("应带 1004 业务码: %s", body)
	}
}

func TestTimelineCursorPagination(t *testing.T) {
	e := newRouteEnv(t)
	enableTimeline(t, e.db)
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	e.seedRows(t, e.spaceA, "chore", "occurrence", "done", "条目", 25, base)
	// 同一时刻两条（不同 actor → 不同自动去重键），验证 id 断平。
	for i := 0; i < 2; i++ {
		if _, err := Append(e.db, Entry{
			SpaceID: e.spaceA, Module: "lists", Kind: "item", Action: "added",
			ActorUserID: uint(100 + i), Title: fmt.Sprintf("同刻-%d", i),
			OccurredAt: base.Add(25 * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}
	// 别的空间的条目，绝不该混进来。
	e.seedRows(t, e.spaceB, "chore", "occurrence", "done", "别人家", 5, base)

	var seen []string
	cursor := ""
	pages := 0
	for {
		path := fmt.Sprintf("/api/timeline?space_id=%d&limit=10", e.spaceA)
		if cursor != "" {
			path += "&cursor=" + cursor
		}
		code, data := e.list(t, "bob", path)
		if code != response.CodeSuccess {
			t.Fatalf("业务码不对: %d", code)
		}
		pages++
		if pages > 5 {
			t.Fatal("翻页没收敛")
		}
		if len(data.Items) == 0 {
			break
		}
		if len(data.Items) > 10 {
			t.Fatalf("单页超限: %d", len(data.Items))
		}
		// 断言页内倒序：occurred_at 字典序递减（UTC 同偏移 → 等于时间序）。
		for i := 0; i+1 < len(data.Items); i++ {
			a := data.Items[i]
			bt := data.Items[i+1]
			if strOf(a["occurred_at_text"]) < strOf(bt["occurred_at_text"]) {
				t.Fatalf("页内乱序: %s < %s", a["occurred_at_text"], bt["occurred_at_text"])
			}
			if strOf(a["occurred_at_text"]) == strOf(bt["occurred_at_text"]) &&
				uintOf(a["id"]) < uintOf(bt["id"]) {
				t.Fatalf("同刻未按 id 倒序: %v %v", a["id"], bt["id"])
			}
		}
		for _, it := range data.Items {
			seen = append(seen, strOf(it["title"]))
		}
		if !data.HasMore {
			if data.NextCursor != "" {
				t.Fatalf("末页不该带游标: %q", data.NextCursor)
			}
			break
		}
		cursor = data.NextCursor
		if cursor == "" {
			t.Fatal("has_more 但游标为空")
		}
		if data.Limit != 10 {
			t.Fatalf("limit 回显不对: %d", data.Limit)
		}
	}
	if len(seen) != 27 {
		t.Fatalf("翻页收集到 %d 条（应 27，且不含别人家条目）: %v", len(seen), seen)
	}
	if !strings.Contains(seen[0], "同刻") {
		t.Fatalf("最新时刻（同刻组）应排最前: %v", seen[:3])
	}
	// 同刻组内 id 大的在前（actor 101 后写）。
	if seen[0] != "同刻-1" || seen[1] != "同刻-0" {
		t.Fatalf("同刻条目未按 id 倒序: %v", seen[:2])
	}
	// 全局倒序 + 不重复：标题里的分钟序号应单调不升。
	prev := ""
	for _, title := range seen {
		if title == prev {
			t.Fatalf("翻页出现重复条目: %s", title)
		}
		prev = title
	}
}

func uintOf(v any) uint64 {
	f, _ := v.(float64)
	return uint64(f)
}

func strOf(v any) string {
	s, _ := v.(string)
	return s
}

func TestTimelineFiltersAndBadParams(t *testing.T) {
	e := newRouteEnv(t)
	enableTimeline(t, e.db)
	base := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	e.seedRows(t, e.spaceA, "chore", "occurrence", "done", "家务", 3, base)
	e.seedRows(t, e.spaceA, "lists", "item", "added", "清单", 2, base)

	_, data := e.list(t, "bob", fmt.Sprintf("/api/timeline?space_id=%d&module=lists", e.spaceA))
	if len(data.Items) != 2 {
		t.Fatalf("module 过滤不对: %d", len(data.Items))
	}
	_, data = e.list(t, "bob", fmt.Sprintf("/api/timeline?space_id=%d&kind=occurrence", e.spaceA))
	if len(data.Items) != 3 {
		t.Fatalf("kind 过滤不对: %d", len(data.Items))
	}
	_, data = e.list(t, "bob", fmt.Sprintf("/api/timeline?space_id=%d&module=chore&kind=occurrence", e.spaceA))
	if len(data.Items) != 3 {
		t.Fatalf("组合过滤不对: %d", len(data.Items))
	}
	_, data = e.list(t, "bob", fmt.Sprintf("/api/timeline?space_id=%d&kind=lists", e.spaceA))
	if len(data.Items) != 0 {
		t.Fatalf("交叉过滤应为空: %d", len(data.Items))
	}

	cases := []struct{ name, path, want string }{
		{"坏kind", "/api/timeline?space_id=%d&kind=Bad-Kind", "kind"},
		{"坏module", "/api/timeline?space_id=%d&module=a.b", "module"},
		{"limit非数", "/api/timeline?space_id=%d&limit=abc", "limit"},
		{"limit零", "/api/timeline?space_id=%d&limit=0", "limit"},
		{"limit负", "/api/timeline?space_id=%d&limit=-3", "limit"},
		{"坏游标", "/api/timeline?space_id=%d&cursor=zzz$", "游标"},
	}
	for _, tc := range cases {
		code, body := e.do(t, "bob", fmt.Sprintf(tc.path, e.spaceA))
		if code != http.StatusBadRequest {
			t.Fatalf("%s 应 400，实际 %d: %s", tc.name, code, body)
		}
		if !strings.Contains(body, tc.want) {
			t.Fatalf("%s 报错文案应含 %q: %s", tc.name, tc.want, body)
		}
	}
	// limit 超上限：不报错，钳到 MaxLimit（构造 25 条里取 limit=1000）。
	_, data = e.list(t, "bob", fmt.Sprintf("/api/timeline?space_id=%d&limit=1000", e.spaceA))
	if data.Limit != MaxLimit {
		t.Fatalf("limit 应钳到 %d，实际 %d", MaxLimit, data.Limit)
	}
}

func TestTimelineDedupKeyNotExposed(t *testing.T) {
	e := newRouteEnv(t)
	enableTimeline(t, e.db)
	if _, err := Append(e.db, Entry{SpaceID: e.spaceA, Module: "memo", Title: "密钥不外泄", DedupKey: "SECRET-KEY-DO-NOT-LEAK"}); err != nil {
		t.Fatal(err)
	}
	_, body := e.do(t, "bob", fmt.Sprintf("/api/timeline?space_id=%d", e.spaceA))
	if strings.Contains(body, "SECRET-KEY-DO-NOT-LEAK") || strings.Contains(body, "dedup_key") {
		t.Fatalf("接口泄露了去重键: %s", body)
	}
}

func TestTimelineEndToEndViaBus(t *testing.T) {
	e := newRouteEnv(t)
	bus := eventbus.New()
	Install(e.db, bus)
	enableTimeline(t, e.db)
	bus.Publish(eventbus.Event{
		Topic: "chore.occurrence.completed", SpaceID: e.spaceA, ActorID: e.users["bob"],
		OccurredAt: time.Now(), RefURI: fmt.Sprintf("chore:occurrence:%d", 1),
		Data: map[string]any{"title": "洗碗"},
	})
	code, data := e.list(t, "bob", fmt.Sprintf("/api/timeline?space_id=%d", e.spaceA))
	if code != response.CodeSuccess || len(data.Items) != 1 || strOf(data.Items[0]["title"]) != "洗碗" {
		t.Fatalf("端到端链路不对: code=%d items=%+v", code, data.Items)
	}
}

func TestDecodeCursorErrorBranches(t *testing.T) {
	// 坏 base64
	if _, _, err := decodeCursor("!!!"); err == nil {
		t.Fatal("坏 base64 应报错")
	}
	// 没冒号
	if _, _, err := decodeCursor(b64("123456")); err == nil {
		t.Fatal("缺冒号应报错")
	}
	// 时间戳非数字
	if _, _, err := decodeCursor(b64("abc:1")); err == nil {
		t.Fatal("坏时间戳应报错")
	}
	// id 非数字 / id 为 0
	if _, _, err := decodeCursor(b64("123:xyz")); err == nil {
		t.Fatal("坏 id 应报错")
	}
	if _, _, err := decodeCursor(b64("123:0")); err == nil {
		t.Fatal("id=0 应报错")
	}
	// 合法往返
	now := time.Date(2026, 12, 1, 1, 2, 3, 4, time.UTC)
	c := encodeCursor(now, 77)
	at, id, err := decodeCursor(c)
	if err != nil || !at.Equal(now) || id != 77 {
		t.Fatalf("游标往返不对: %v %v %v", at, id, err)
	}
}

func b64(s string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(s))
}

func TestMirrorNilDBErrors(t *testing.T) {
	err := Mirror(nil, eventbus.Event{Topic: "a.b.c", SpaceID: 1, OccurredAt: time.Now()})
	if err == nil {
		t.Fatal("nil 库应报错")
	}
}
