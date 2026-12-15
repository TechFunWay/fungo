// coverage_test.go：把剩下几个边角补齐——Handle 裸入口、后端名回退、
// 排序全分支、字段类型转换、FTS5 可用性的各条早退分支。
// 这些用例都不是新语义，纯粹为了让「改坏一点就有测试红」这句话成立。
package search

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TechFunWay/fungo/core/refuri"

	"github.com/gin-gonic/gin"
)

// Handle 是 RegisterRoutes 之外的裸 handler 入口，应用要能独立挂组并工作。
func TestHandleExposedForCustomGroups(t *testing.T) {
	resetRegistry(t)
	db := newTestDB(t)
	RegisterTable(memoSource())
	gin.SetMode(gin.TestMode)
	r := gin.New()
	api := r.Group("/api")
	api.Use(func(c *gin.Context) {
		c.Set("userID", uint(1))
		c.Set(ctxSpaceID, uint(7))
		c.Next()
	})
	api.GET("/search", Handle(db))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/api/search?q=豆腐", nil))
	if w.Code != 200 {
		t.Fatalf("应 200，得到 %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "买豆腐") {
		t.Fatalf("结果不对: %s", w.Body.String())
	}
}

// 非 TableSearcher 的自定义源在 Sources 里按 LIKE 报后端名；
// 绕过 NewTableSearcher 直接构造的空 Spec 也要报 like（不能报空串给前端）。
func TestBackendNameForCustomSearcher(t *testing.T) {
	resetRegistry(t)
	Register(&fakeSource{module: "custom", kind: "thing"})
	items := Sources()
	if items[0].Backend != BackendLike {
		t.Fatalf("自定义源应报 like: %+v", items[0])
	}
	if got := backendName(&TableSearcher{spec: Spec{Module: "x", Kind: "y"}}); got != BackendLike {
		t.Fatalf("空 Spec.Backend 应报 like，得到 %s", got)
	}
}

// 未知后端名一律退回 LIKE，而不是把 nil 传下去造成 panic。
func TestBackendForUnknownFallsBack(t *testing.T) {
	resetRegistry(t)
	s := &TableSearcher{spec: Spec{Module: "x", Kind: "y", Backend: "ghost"}}
	if got := backendFor(s, Request{Backend: "alsonope"}).Name(); got != BackendLike {
		t.Fatalf("两次未知都应退回 like，得到 %s", got)
	}
}

// SortHits 的完整分支：分数 → 模块 → 类型 → ID。
func TestSortHitsFullOrdering(t *testing.T) {
	hits := []Hit{
		{Module: "b", Kind: "1", ID: "2", Score: 5},
		{Module: "a", Kind: "2", ID: "1", Score: 5},
		{Module: "a", Kind: "1", ID: "9", Score: 5},
		{Module: "a", Kind: "1", ID: "3", Score: 5},
		{Module: "c", Kind: "1", ID: "1", Score: 50},
	}
	SortHits(hits)
	want := []string{"c:1:1", "a:1:3", "a:1:9", "a:2:1", "b:1:2"}
	for i, h := range hits {
		got := h.Module + ":" + h.Kind + ":" + h.ID
		if got != want[i] {
			t.Fatalf("第 %d 位应为 %s，得到 %s（%+v）", i, want[i], got, hits)
		}
	}
}

// FieldString 的其余分支：int、未知类型、未超长不加省略号、false。
func TestFieldStringRemainingBranches(t *testing.T) {
	if got := FieldString(int(7), 0); got != "7" {
		t.Fatalf("int 分支: %q", got)
	}
	if got := FieldString(map[string]int{"a": 1}, 0); !strings.Contains(got, "a") {
		t.Fatalf("兜底 fmt.Sprint 分支: %q", got)
	}
	if got := FieldString("短", 100); got != "短" {
		t.Fatalf("未超长不该加省略号: %q", got)
	}
	if got := FieldString(false, 0); got != "false" {
		t.Fatalf("false 分支: %q", got)
	}
}

// 检索列与主键同名、或重复声明同一列时，SELECT 不能出现重复列。
func TestSelectColumnsDedupes(t *testing.T) {
	cols := selectColumns("t", "id", []Column{{Name: "id"}, {Name: "title"}, {Name: "title"}}, "sqlite")
	if len(cols) != 2 {
		t.Fatalf("重复列没去重: %+v", cols)
	}
	if !strings.HasPrefix(cols[0], "\"t\".\"id\" AS id") {
		t.Fatalf("主键别名不对: %s", cols[0])
	}
}

// scoreRows 的边界：无 id 的行、全 NULL 的行都要被丢掉而不是产出空命中。
func TestScoreRowsEdgeCases(t *testing.T) {
	s := NewTableSearcher(memoSource())
	rows := []map[string]interface{}{
		{"id": nil, "title": "感冒", "body": "x"},
		{"id": int64(1), "title": nil, "body": nil},
		{"id": int64(2), "title": "感冒", "body": "没这个词"},
	}
	hits := scoreRows(s.Spec(), rows, []string{"感冒"})
	if len(hits) != 1 || hits[0].ID != "2" {
		t.Fatalf("打分边界不对: %+v", hits)
	}
	// 副标题照实返回（哪怕这个词只在标题里命中）——前端展示要靠它认条目。
	if hits[0].Subtitle != "没这个词" {
		t.Fatalf("副标题映射不对: %+v", hits[0])
	}
}

// clampedLimit 的三条分支（无源可跑时也要如实回报 limit）。
func TestClampedLimitBranches(t *testing.T) {
	if got := clampedLimit(0); got != DefaultLimit {
		t.Fatalf("0 应回落默认: %d", got)
	}
	if got := clampedLimit(-3); got != DefaultLimit {
		t.Fatalf("负数应回落默认: %d", got)
	}
	if got := clampedLimit(MaxLimit * 5); got != MaxLimit {
		t.Fatalf("超上限应夹住: %d", got)
	}
	if got := clampedLimit(7); got != 7 {
		t.Fatalf("区间内不该改: %d", got)
	}
}

// 全源被停用时，响应要带 skipped 而不是一个空对象。
func TestQueryNoSourceStillReportsSkipped(t *testing.T) {
	resetRegistry(t)
	withDisabled(t, "memo")
	RegisterTable(memoSource())
	resp, err := Query(context.Background(), nil, "豆腐", Options{SpaceID: 7})
	if err == nil {
		t.Fatal("应 ErrNoSource")
	}
	if resp == nil || !containsStr(resp.Skipped, "memo") {
		t.Fatalf("要说明跳过: %+v", resp)
	}
	if resp.Hits == nil {
		t.Fatal("Hits 必须是空数组而不是 null")
	}
	if resp.Limit != DefaultLimit {
		t.Fatalf("limit 要如实回报: %+v", resp)
	}
}

// 自定义 Searcher 什么都不填时，聚合层要把 module/kind 补齐。
func TestQueryFillsMissingModuleKind(t *testing.T) {
	resetRegistry(t)
	Register(&fakeSource{module: "x", kind: "y", hits: []Hit{{ID: "1"}}})
	resp, err := Query(context.Background(), nil, "词", Options{})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if resp.Hits[0].Module != "x" || resp.Hits[0].Kind != "y" {
		t.Fatalf("补齐失败: %+v", resp.Hits[0])
	}
}

// refuri 的 ID 段不合法时不许编造 route（例如源返回了带空格的怪异 ID）。
func TestFillRoutesSkipsInvalidRef(t *testing.T) {
	refuri.RegisterEntityType(refuri.Type{Module: "odd", Entity: "thing", DisplayName: "怪", Route: "/odd/{id}"})
	hits := []Hit{{Module: "odd", Kind: "thing", ID: "带 空格"}}
	fillRoutes(hits)
	if hits[0].Route != "" {
		t.Fatalf("非法引用不该生成 route: %q", hits[0].Route)
	}
}

// fts5 后端在虚表缺失、表名非法时的早退分支（默认构建就能覆盖）。
func TestFTS5AvailabilityBranches(t *testing.T) {
	resetRegistry(t)
	db := newTestDB(t)
	b := NewFTS5Backend()

	good := memoSource()
	good.Backend = BackendFTS5
	good.FTS5 = FTS5Spec{Table: "memo_items_fts"}
	if ok, reason := b.Available(db, NewTableSearcher(good)); ok {
		t.Fatalf("虚表不存在时必须判不可用: %q", reason)
	}

	// 绕过 NewTableSearcher 直接改 spec 的非法表名也要拦住。
	ts := NewTableSearcher(good)
	ts.spec.FTS5.Table = "bad name"
	if ok, reason := b.Available(db, ts); ok || !strings.Contains(reason, "非法") {
		t.Fatalf("非法虚表名应拦住: ok=%v reason=%q", ok, reason)
	}
}

// TableFunc 返回空串是最现实的接错法：要按源失败上报，不能拼出非法 SQL。
func TestEmptyTableNameBecomesFailure(t *testing.T) {
	resetRegistry(t)
	spec := memoSource()
	spec.Table = ""
	spec.TableFunc = func() string { return "   " }
	RegisterTable(spec)
	resp, err := Query(context.Background(), newTestDB(t), "豆腐", Options{SpaceID: 7})
	if err != nil {
		t.Fatalf("不该整体报错: %v", err)
	}
	if !resp.Partial || !strings.Contains(resp.Failures[0].Reason, "空表名") {
		t.Fatalf("要报空表名: %+v", resp.Failures)
	}
}

// 编译期确保测试桩实现了接口。
var (
	_ Searcher = (*fakeSource)(nil)
	_ Backend  = (*stubBackend)(nil)
)
