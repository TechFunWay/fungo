// query_test.go：注册表与聚合层——重复登记、并发调用、单源超时与 panic 隔离、
// 停用模块过滤、每源额度与总上限排序、ctx 取消、route 补全。
package search

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TechFunWay/appforge/core/apps"
	"github.com/TechFunWay/appforge/core/refuri"

	"gorm.io/gorm"
)

// fakeSource 是一个可编程的源：能控制返回、报错、panic、耗时与并发计数。
type fakeSource struct {
	module string
	kind   string
	hits   []Hit
	err    error
	boom   any
	sleep  time.Duration
	calls  *int64
	live   *int64
	max    *int64
	got    *Request
	mu     *sync.Mutex
}

func (f *fakeSource) Module() string { return f.module }
func (f *fakeSource) Kind() string   { return f.kind }

func (f *fakeSource) Search(ctx context.Context, q Request) ([]Hit, error) {
	if f.calls != nil {
		atomic.AddInt64(f.calls, 1)
	}
	if f.live != nil && f.max != nil && f.mu != nil {
		now := atomic.AddInt64(f.live, 1)
		f.mu.Lock()
		if now > *f.max {
			*f.max = now
		}
		f.mu.Unlock()
		defer atomic.AddInt64(f.live, -1)
	}
	if f.got != nil && f.mu != nil {
		f.mu.Lock()
		*f.got = q
		f.mu.Unlock()
	}
	if f.sleep > 0 {
		select {
		case <-time.After(f.sleep):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if f.boom != nil {
		panic(f.boom)
	}
	if f.err != nil {
		return nil, f.err
	}
	return f.hits, nil
}

func mkHit(module, kind, id string, score float64) Hit {
	return Hit{Module: module, Kind: kind, ID: id, Title: module + "-" + id, Score: score}
}

// --- 注册表 ---

func TestRegistryOrderAndSnapshot(t *testing.T) {
	resetRegistry(t)
	Register(&fakeSource{module: "zeta", kind: "item"})
	Register(&fakeSource{module: "alpha", kind: "b"})
	Register(&fakeSource{module: "alpha", kind: "a"})
	got := Snapshot()
	if len(got) != 3 {
		t.Fatalf("应有 3 个源，得到 %d", len(got))
	}
	// 快照按 模块 → 类型 稳定排序，与登记顺序无关（接口返回顺序必须可预期）。
	want := [][2]string{{"alpha", "a"}, {"alpha", "b"}, {"zeta", "item"}}
	for i, w := range want {
		if got[i].Module() != w[0] || got[i].Kind() != w[1] {
			t.Fatalf("第 %d 个源顺序不对: %s/%s", i, got[i].Module(), got[i].Kind())
		}
	}
	// 改快照不许影响注册表。
	got[0] = &fakeSource{module: "tampered"}
	if Snapshot()[0].Module() == "tampered" {
		t.Fatal("Snapshot 泄漏了内部切片")
	}
}

func TestRegistryRejectsBadRegistration(t *testing.T) {
	cases := []struct {
		name string
		s    Searcher
	}{
		{"nil", nil},
		{"空模块", &fakeSource{kind: "x"}},
		{"空类型", &fakeSource{module: "x"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetRegistry(t)
			defer func() {
				if recover() == nil {
					t.Fatalf("%s 应 panic", tc.name)
				}
			}()
			Register(tc.s)
		})
	}
}

func TestRegistryRejectsDuplicate(t *testing.T) {
	resetRegistry(t)
	Register(&fakeSource{module: "memo", kind: "note"})
	defer func() {
		if recover() == nil {
			t.Fatal("同 module/kind 重复登记应 panic")
		}
	}()
	Register(&fakeSource{module: "memo", kind: "note"})
}

// 同模块多个实体类型是合法且必要的（家务要同时搜任务与打卡日志）。
func TestRegistryAllowsSameModuleDifferentKind(t *testing.T) {
	resetRegistry(t)
	Register(&fakeSource{module: "chores", kind: "task"})
	Register(&fakeSource{module: "chores", kind: "log"})
	if len(Snapshot()) != 2 {
		t.Fatal("同模块不同 kind 应能同时登记")
	}
}

// kind 大小写混写要按同一键查重（前端传参不区分大小写）。
func TestRegistryDuplicateIsCaseInsensitive(t *testing.T) {
	resetRegistry(t)
	Register(&fakeSource{module: "Memo", kind: "Note"})
	defer func() {
		if recover() == nil {
			t.Fatal("大小写不同的同键也应判重复")
		}
	}()
	Register(&fakeSource{module: "memo", kind: "note"})
}

func TestSourcesMetadata(t *testing.T) {
	resetRegistry(t)
	Register(&fakeSource{module: "memo", kind: "note"})
	items := Sources()
	if len(items) != 1 || !items[0].Enabled || items[0].Backend != BackendLike {
		t.Fatalf("元数据不对: %+v", items)
	}
	// 非 TableSearcher 的自定义源也按 LIKE 报（它自己决定怎么查，这里只是给前端看）。
}

// --- 聚合 ---

func TestQueryEmptyTermFailsFast(t *testing.T) {
	resetRegistry(t)
	var calls int64
	Register(&fakeSource{module: "memo", kind: "note", calls: &calls})
	for _, raw := range []string{"", "   ", string(chr(9)) + string(chr(10)), strings.Repeat(" ", 10)} {
		if _, err := Query(context.Background(), nil, raw, Options{}); err == nil {
			t.Errorf("空检索词 %q 应报错", raw)
		}
	}
	if atomic.LoadInt64(&calls) != 0 {
		t.Fatal("空检索词不许打源")
	}
}

func TestQueryNoSourceReturnsSentinel(t *testing.T) {
	resetRegistry(t)
	if _, err := Query(context.Background(), nil, "豆腐", Options{}); !errors.Is(err, ErrNoSource) {
		t.Fatalf("应返回 ErrNoSource，得到 %v", err)
	}
}

// 单源报错不能让整次搜索失败：其他源结果照常返回，响应标 partial + 原因。
func TestQuerySingleSourceFailureDegrades(t *testing.T) {
	resetRegistry(t)
	Register(&fakeSource{module: "good", kind: "item", hits: []Hit{mkHit("good", "item", "1", 5)}})
	Register(&fakeSource{module: "bad", kind: "item", err: errors.New("表不存在")})
	resp, err := Query(context.Background(), nil, "关键词", Options{Limit: 10})
	if err != nil {
		t.Fatalf("不该整体失败: %v", err)
	}
	if !resp.Partial {
		t.Fatal("应标 partial")
	}
	if len(resp.Hits) != 1 || resp.Hits[0].Module != "good" {
		t.Fatalf("正常源的结果要保留: %+v", resp.Hits)
	}
	if len(resp.Failures) != 1 || resp.Failures[0].Module != "bad" || !strings.Contains(resp.Failures[0].Reason, "表不存在") {
		t.Fatalf("失败要带模块与原因: %+v", resp.Failures)
	}
}

// 单源 panic 也不能带崩搜索（同 core/eventbus 的隔离口径）。
func TestQueryIsolatesPanic(t *testing.T) {
	resetRegistry(t)
	Register(&fakeSource{module: "boom", kind: "item", boom: "炸了"})
	Register(&fakeSource{module: "ok", kind: "item", hits: []Hit{mkHit("ok", "item", "1", 1)}})
	resp, err := Query(context.Background(), nil, "关键词", Options{Limit: 10})
	if err != nil {
		t.Fatalf("不该整体失败: %v", err)
	}
	if len(resp.Hits) != 1 || resp.Failures[0].Module != "boom" {
		t.Fatalf("panic 应只影响该源: %+v", resp)
	}
	if !strings.Contains(resp.Failures[0].Reason, "panic") {
		t.Fatalf("原因里要写明 panic: %s", resp.Failures[0].Reason)
	}
}

// 单源超时：慢源被掐掉记 failure，快源照常返回；超时是每源额度不是总预算。
func TestQueryPerSourceTimeout(t *testing.T) {
	resetRegistry(t)
	Register(&fakeSource{module: "slow", kind: "item", sleep: 500 * time.Millisecond})
	Register(&fakeSource{module: "fast", kind: "item", hits: []Hit{mkHit("fast", "item", "1", 1)}})
	start := time.Now()
	resp, err := Query(context.Background(), nil, "关键词", Options{Limit: 10, Timeout: 60 * time.Millisecond})
	if err != nil {
		t.Fatalf("不该整体失败: %v", err)
	}
	if len(resp.Failures) != 1 || !strings.Contains(resp.Failures[0].Reason, "检索超时") {
		t.Fatalf("超时要写进原因: %+v", resp.Failures)
	}
	if len(resp.Hits) != 1 || resp.Hits[0].Module != "fast" {
		t.Fatalf("快源要照常返回: %+v", resp.Hits)
	}
	if d := time.Since(start); d > 400*time.Millisecond {
		t.Fatalf("不该等慢源跑完，耗时 %v", d)
	}
}

// 调用方 ctx 取消（用户关页面）不记失败、不标 partial。
func TestQueryContextCanceledNotCountedAsFailure(t *testing.T) {
	resetRegistry(t)
	Register(&fakeSource{module: "slow", kind: "item", sleep: 300 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	resp, err := Query(ctx, nil, "关键词", Options{Limit: 10, Timeout: time.Second})
	if err != nil {
		t.Fatalf("取消不该整体报错: %v", err)
	}
	if resp.Partial || len(resp.Failures) != 0 {
		t.Fatalf("取消不该记失败: %+v", resp)
	}
}

// 并发度自控：同时活跃的源数不能超过设定值。
func TestQueryRespectsConcurrency(t *testing.T) {
	resetRegistry(t)
	var live, peak int64
	var mu sync.Mutex
	for i := 0; i < 6; i++ {
		Register(&fakeSource{
			module: fmt.Sprintf("m%d", i), kind: "item",
			sleep: 20 * time.Millisecond,
			live:  &live, max: &peak, mu: &mu,
		})
	}
	if _, err := Query(context.Background(), nil, "关键词", Options{Limit: 10, Concurrency: 2, Timeout: time.Second}); err != nil {
		t.Fatalf("Query: %v", err)
	}
	mu.Lock()
	got := peak
	mu.Unlock()
	if got > 2 {
		t.Fatalf("并发度上限 2，实际同时跑了 %d 个源", got)
	}
	if got == 0 {
		t.Fatal("一次都没跑，并发计数没生效")
	}
}

// 并发选项必须收进安全区间（0/负数会死锁，超大值会打爆连接池）。
func TestNormalizeBoundsOptions(t *testing.T) {
	limit, conc, timeout := Options{}.normalize(10)
	if limit != DefaultLimit || conc != DefaultConcurrency || timeout != DefaultTimeout {
		t.Fatalf("零值默认不对: %v %v %v", limit, conc, timeout)
	}
	// 源数给够，才看得出并发硬上限（源数不足时会被降到源数，那是另一条断言）。
	limit, conc, timeout = Options{Limit: 1e6, Concurrency: 999, Timeout: time.Hour}.normalize(MaxConcurrency)
	if limit != MaxLimit || conc != MaxConcurrency || timeout != MaxTimeout {
		t.Fatalf("上限没夹住: limit=%v conc=%v timeout=%v", limit, conc, timeout)
	}
	// 负并发度回落默认值，但默认值 4 超过源数 2 时还要再夹到源数。
	_, conc, _ = Options{Concurrency: -5}.normalize(8)
	if conc != DefaultConcurrency {
		t.Fatalf("负并发度应回落默认，得到 %d", conc)
	}
	_, conc, _ = Options{Concurrency: 50}.normalize(2)
	if conc != 2 {
		t.Fatalf("并发度不该超过源数，得到 %d", conc)
	}
	_, _, timeout = Options{Timeout: -1}.normalize(1)
	if timeout != DefaultTimeout {
		t.Fatalf("负超时应回落默认，得到 %v", timeout)
	}
}

// 合并排序：必须按分数排，而不是按谁先跑完。
func TestQueryMergesByScoreAcrossSources(t *testing.T) {
	resetRegistry(t)
	Register(&fakeSource{module: "aaa", kind: "item", sleep: 10 * time.Millisecond,
		hits: []Hit{mkHit("aaa", "item", "1", 1)}})
	Register(&fakeSource{module: "zzz", kind: "item", hits: []Hit{mkHit("zzz", "item", "9", 99)}})
	resp, err := Query(context.Background(), nil, "关键词", Options{Limit: 10})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if resp.Hits[0].Module != "zzz" {
		t.Fatalf("高分源必须排第一（慢源的对手不能因为先跑完而占位）: %+v", resp.Hits)
	}
	if resp.Total != 2 {
		t.Fatalf("Total 不对: %d", resp.Total)
	}
}

// 同分时按 模块 → 类型 → ID 稳定排序，两次调用结果必须一字不差。
func TestQueryTieBreakIsStable(t *testing.T) {
	resetRegistry(t)
	hits := []Hit{mkHit("memo", "note", "3", 1), mkHit("memo", "note", "1", 1), mkHit("memo", "note", "2", 1)}
	Register(&fakeSource{module: "memo", kind: "note", hits: hits})
	first, err := Query(context.Background(), nil, "关键词", Options{Limit: 10})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	second, err := Query(context.Background(), nil, "关键词", Options{Limit: 10})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if strings.Join(hitIDs(first.Hits), ",") != "memo:1,memo:2,memo:3" {
		t.Fatalf("同分未按 ID 升序: %+v", hitIDs(first.Hits))
	}
	if strings.Join(hitIDs(first.Hits), ",") != strings.Join(hitIDs(second.Hits), ",") {
		t.Fatal("两次结果不一致")
	}
}

// 总上限必须生效，截的是尾巴不是头部。
func TestQueryRespectsGlobalLimit(t *testing.T) {
	resetRegistry(t)
	many := make([]Hit, 0, 30)
	for i := 0; i < 30; i++ {
		many = append(many, mkHit("memo", "note", fmt.Sprintf("%02d", i), float64(30-i)))
	}
	Register(&fakeSource{module: "memo", kind: "note", hits: many})
	resp, err := Query(context.Background(), nil, "关键词", Options{Limit: 5})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(resp.Hits) != 5 || resp.Hits[0].ID != "00" || resp.Hits[4].ID != "04" {
		t.Fatalf("截断不对: %+v", hitIDs(resp.Hits))
	}
	if resp.Limit != 5 || resp.Total != 5 {
		t.Fatalf("Limit/Total 字段不对: %+v", resp)
	}
}

// recordingSource 只记录收到的请求，方便断言下发参数。
type recordingSource struct {
	module    string
	kind      string
	onRequest func(Request)
}

func (r *recordingSource) Module() string { return r.module }
func (r *recordingSource) Kind() string   { return r.kind }
func (r *recordingSource) Search(_ context.Context, q Request) ([]Hit, error) {
	r.onRequest(q)
	return nil, nil
}

// 只搜一类实体时，全局额度全额给这一个源。
func TestQueryKindFilterGivesFullBudget(t *testing.T) {
	resetRegistry(t)
	var seen []int
	var mu sync.Mutex
	Register(&recordingSource{module: "memo", kind: "note",
		onRequest: func(q Request) { mu.Lock(); seen = append(seen, q.Limit); mu.Unlock() }})
	if _, err := Query(context.Background(), nil, "关键词", Options{Limit: 20, Kind: "note"}); err != nil {
		t.Fatalf("Query: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 || seen[0] != 20 {
		t.Fatalf("单类检索每源额度应为 20，得到 %+v", seen)
	}
}

// 多源时每源额度要摊薄（保底 5 条、不超全局上限）。
func TestQuerySplitsBudgetAcrossSources(t *testing.T) {
	resetRegistry(t)
	var seen []int
	var mu sync.Mutex
	for i := 0; i < 8; i++ {
		Register(&recordingSource{module: fmt.Sprintf("m%d", i), kind: "item",
			onRequest: func(q Request) { mu.Lock(); seen = append(seen, q.Limit); mu.Unlock() }})
	}
	if _, err := Query(context.Background(), nil, "关键词", Options{Limit: 20}); err != nil {
		t.Fatalf("Query: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 8 {
		t.Fatalf("应有 8 次调用，得到 %d", len(seen))
	}
	for _, v := range seen {
		if v > 20 || v < 5 {
			t.Fatalf("每源额度越界: %d", v)
		}
	}
}

// module / kind 过滤：只打中该打的源。
func TestQueryModuleAndKindFilterSelection(t *testing.T) {
	resetRegistry(t)
	var called []string
	var mu sync.Mutex
	rec := func(module, kind string) Searcher {
		return &recordingSource{module: module, kind: kind,
			onRequest: func(Request) { mu.Lock(); called = append(called, module+"/"+kind); mu.Unlock() }}
	}
	Register(rec("memo", "note"))
	Register(rec("memo", "tag"))
	Register(rec("chores", "task"))

	if _, err := Query(context.Background(), nil, "关键词", Options{Module: "memo"}); err != nil {
		t.Fatalf("Query: %v", err)
	}
	mu.Lock()
	// 并发下命中顺序不保证，排序后必须正好是这两个源。
	sort.Strings(called)
	joined := strings.Join(called, ",")
	mu.Unlock()
	if joined != "memo/note,memo/tag" {
		t.Fatalf("module 过滤不对: %s", joined)
	}

	called = nil
	if _, err := Query(context.Background(), nil, "关键词", Options{Module: "memo", Kind: "tag"}); err != nil {
		t.Fatalf("Query: %v", err)
	}
	mu.Lock()
	if strings.Join(called, ",") != "memo/tag" {
		t.Fatalf("kind 过滤不对: %+v", called)
	}
	mu.Unlock()

	// 指定了没登记过的模块 → ErrNoSource。
	if _, err := Query(context.Background(), nil, "关键词", Options{Module: "ghost"}); !errors.Is(err, ErrNoSource) {
		t.Fatalf("未知模块应 ErrNoSource，得到 %v", err)
	}
}

// 身份上下文必须原样透传给源（底座不猜权限，但要如实上报）。
func TestQueryPassesIdentityContext(t *testing.T) {
	resetRegistry(t)
	var got Request
	var mu sync.Mutex
	Register(&fakeSource{module: "memo", kind: "note", got: &got, mu: &mu})
	if _, err := Query(context.Background(), nil, "  感冒   发烧  ", Options{
		SpaceID: 42, UserID: 9, Role: "member"}); err != nil {
		t.Fatalf("Query: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if got.SpaceID != 42 || got.UserID != 9 || got.Role != "member" {
		t.Fatalf("身份没透传: %+v", got)
	}
	if got.Term != "感冒 发烧" {
		t.Fatalf("检索词没归一化: %q", got.Term)
	}
}

// 超长检索词截断而不是报错（用户粘一大段文字进来是常态）。
func TestQueryTruncatesLongTerm(t *testing.T) {
	resetRegistry(t)
	var got Request
	var mu sync.Mutex
	Register(&fakeSource{module: "memo", kind: "note", got: &got, mu: &mu})
	if _, err := Query(context.Background(), nil, strings.Repeat("啊", MaxQueryRunes+50), Options{}); err != nil {
		t.Fatalf("Query: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if n := len([]rune(got.Term)); n != MaxQueryRunes {
		t.Fatalf("检索词应截到 %d rune，得到 %d", MaxQueryRunes, n)
	}
}

// 每源返回超额度时聚合层再夹一次（不许源越权多吐）。
func TestQueryClampsOverLimitSourceResult(t *testing.T) {
	resetRegistry(t)
	many := make([]Hit, 0, 50)
	for i := 0; i < 50; i++ {
		many = append(many, mkHit("memo", "note", fmt.Sprintf("%02d", i), float64(50-i)))
	}
	Register(&fakeSource{module: "memo", kind: "note", hits: many})
	resp, err := Query(context.Background(), nil, "关键词", Options{Limit: 3})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(resp.Hits) != 3 || resp.Hits[0].ID != "00" {
		t.Fatalf("全局上限没生效: %+v", hitIDs(resp.Hits))
	}
}

// 空的 Hits 序列化成 []，不是 null（前端不用判空指针）。
func TestQueryEmptyHitsIsNotNil(t *testing.T) {
	resetRegistry(t)
	Register(&fakeSource{module: "memo", kind: "note"})
	resp, err := Query(context.Background(), nil, "关键词", Options{})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if resp.Hits == nil {
		t.Fatal("Hits 不能是 nil")
	}
}

// 耗时字段要有（前端埋点与排障要看慢源）。
func TestQueryReportsTook(t *testing.T) {
	resetRegistry(t)
	Register(&fakeSource{module: "memo", kind: "note", sleep: 5 * time.Millisecond})
	resp, err := Query(context.Background(), nil, "关键词", Options{})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if resp.TookMS < 0 {
		t.Fatalf("tookMs 不能为负: %d", resp.TookMS)
	}
}

// --- 模块停用（设计硬要求：被 core/apps 停用的模块不得出现在结果里）---

// withDisabled 把停用判定换成固定集合，单独验聚合层的过滤行为；
// 生产默认值（ModuleUnavailable = apps.Unavailable）由下面的
// TestModuleUnavailableDefaultsToApps 用 apps 自己的注入点验，两层合起来才完整。
func withDisabled(t *testing.T, ids ...string) {
	t.Helper()
	set := map[string]bool{}
	for _, id := range ids {
		set[id] = true
	}
	ModuleUnavailable = func(moduleID string) bool { return set[moduleID] }
	t.Cleanup(func() { ModuleUnavailable = apps.Unavailable })
}

func TestQuerySkipsDisabledModules(t *testing.T) {
	resetRegistry(t)
	db := newTestDB(t)
	RegisterTable(memoSource())
	RegisterTable(choresSource())

	resp, err := Query(context.Background(), db, "豆腐", Options{SpaceID: 7})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(resp.Hits) == 0 {
		t.Fatal("启用时该有结果")
	}
	if resp.Skipped != nil {
		t.Fatalf("没人被停用不该有 skipped: %+v", resp.Skipped)
	}

	withDisabled(t, "memo")
	resp, err = Query(context.Background(), db, "豆腐", Options{SpaceID: 7})
	if err != nil {
		t.Fatalf("停用后仍应成功返回: %v", err)
	}
	for _, h := range resp.Hits {
		if h.Module == "memo" {
			t.Fatalf("停用模块的结果泄漏了: %+v", resp.Hits)
		}
	}
	if !containsStr(resp.Skipped, "memo") {
		t.Fatalf("响应要说明跳过了 memo: %+v", resp.Skipped)
	}
	if resp.Partial {
		t.Fatal("模块停用不是故障，不该标 partial")
	}
	// skipped 去重：一个模块两个源只报一次模块名。
	Register(&fakeSource{module: "memo", kind: "tag"})
	resp, err = Query(context.Background(), db, "豆腐", Options{SpaceID: 7})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(resp.Skipped) != 1 || resp.Skipped[0] != "memo" {
		t.Fatalf("skipped 应去重: %+v", resp.Skipped)
	}
}

// 全部源都被停用时按 ErrNoSource 返回（不是空结果，也不是 500）。
func TestQueryAllDisabledIsNoSource(t *testing.T) {
	resetRegistry(t)
	withDisabled(t, "memo")
	RegisterTable(memoSource())
	db := newTestDB(t)
	if _, err := Query(context.Background(), db, "豆腐", Options{SpaceID: 7}); !errors.Is(err, ErrNoSource) {
		t.Fatalf("应 ErrNoSource，得到 %v", err)
	}
}

// 依赖被停也要传下来（apps.Unavailable 沿依赖链上溯的语义）。
func TestQuerySkipsModulesWithUnavailableDependency(t *testing.T) {
	resetRegistry(t)
	db := newTestDB(t)
	// memo 依赖 space；space 停用 ⇒ memo 连带不可用，这里按同一规则注入。
	withDisabled(t, "space", "memo")
	RegisterTable(memoSource())
	if _, err := Query(context.Background(), db, "豆腐", Options{SpaceID: 7}); !errors.Is(err, ErrNoSource) {
		t.Fatalf("依赖链不可用时应无源可跑，得到 %v", err)
	}
}

// 默认停用钩子必须真的接到 core/apps：用 apps 自己的 DisabledLoader 注入停用清单，
// 再走 apps.RegisterRoutes 装载快照，验证 search 读到的是同一份内存快照
// （设计 3.1「导航、守卫、搜索读同一份快照」的单一真源口径）。
func TestModuleUnavailableDefaultsToApps(t *testing.T) {
	if ModuleUnavailable == nil {
		t.Fatal("默认停用钩子不能为空")
	}
	prevLoader := apps.DisabledLoader
	prevCheck := ModuleUnavailable
	// apps 的停用快照是进程级内存态：本用例装进去的 {"memo":true} 必须收尾清掉，
	// 否则同包后面的用例会以为 memo 停用了（测试互相污染是最难查的一类坑）。
	t.Cleanup(func() {
		ModuleUnavailable = prevCheck
		reloadAppsState(t, func(db *gorm.DB) (map[string]bool, error) { return map[string]bool{}, nil })
		reloadAppsState(t, prevLoader)
	})

	apps.Register(apps.App{Name: "memo", RoutePrefix: "/memo"})
	reloadAppsState(t, func(db *gorm.DB) (map[string]bool, error) {
		return map[string]bool{"memo": true}, nil
	})
	if !apps.Unavailable("memo") {
		t.Fatal("apps 停用清单没被读到")
	}
	if !ModuleUnavailable("memo") {
		t.Fatal("默认停用钩子没走 apps.Unavailable")
	}
	if ModuleUnavailable("chores") {
		t.Fatal("未停用的模块被误判")
	}
	if ModuleUnavailable("") {
		t.Fatal("空模块名必须判可用")
	}
}

// --- refuri 跳转地址补全 ---

func TestQueryFillsRouteFromRefuriRegistry(t *testing.T) {
	resetRegistry(t)
	refuri.RegisterEntityType(refuri.Type{
		Module: "memo", Entity: "note", DisplayName: "备忘", Route: "/memo/notes/{id}",
	})
	Register(&fakeSource{module: "memo", kind: "note", hits: []Hit{{ID: "7", Title: "标题"}}})
	resp, err := Query(context.Background(), nil, "关键词", Options{})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if resp.Hits[0].Route != "/memo/notes/7" {
		t.Fatalf("route 没按 refuri 注册表补全: %+v", resp.Hits[0])
	}
	if resp.Hits[0].Module != "memo" || resp.Hits[0].Kind != "note" {
		t.Fatalf("源漏填 module/kind 时聚合层要补上: %+v", resp.Hits[0])
	}
}

// 没登记类型时留空串：前端自己兜底，不许报错、更不许编造地址。
func TestQueryLeavesRouteEmptyWhenTypeUnknown(t *testing.T) {
	resetRegistry(t)
	Register(&fakeSource{module: "nomap", kind: "thing", hits: []Hit{{ID: "1"}}})
	resp, err := Query(context.Background(), nil, "关键词", Options{})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if resp.Hits[0].Route != "" {
		t.Fatalf("未登记类型不该编造 route: %q", resp.Hits[0].Route)
	}
}

// 源自己填了 route 时不许被覆盖。
func TestQueryKeepsExplicitRoute(t *testing.T) {
	resetRegistry(t)
	Register(&fakeSource{module: "keep", kind: "route",
		hits: []Hit{{ID: "1", Route: "/custom/1"}}})
	resp, err := Query(context.Background(), nil, "关键词", Options{})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if resp.Hits[0].Route != "/custom/1" {
		t.Fatalf("显式 route 被覆盖了: %q", resp.Hits[0].Route)
	}
}
