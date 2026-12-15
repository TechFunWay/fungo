// backend_test.go：后端选择与 FTS5 预留——注册表、逐源降级、虚表探测、
// MATCH 表达式转义、建表 SQL、以及真启用 FTS5 时（-tags sqlite_fts5）的端到端。
package search

import (
	"context"
	"errors"
	"strings"
	"testing"

	"gorm.io/gorm"
)

// stubBackend 是一个可编程后端桩，用来验证选择与降级逻辑（不依赖真 fts5）。
type stubBackend struct {
	name    string
	ok      bool
	reason  string
	called  *int
	returns []Hit
}

func (s *stubBackend) Name() string { return s.name }

func (s *stubBackend) Available(db *gorm.DB, t *TableSearcher) (bool, string) {
	return s.ok, s.reason
}

func (s *stubBackend) Search(ctx context.Context, q Request, t *TableSearcher, table string) ([]Hit, error) {
	if s.called != nil {
		*s.called++
	}
	if s.returns != nil {
		return s.returns, nil
	}
	return nil, errors.New("桩后端不查库")
}

func TestBackendRegistry(t *testing.T) {
	resetRegistry(t)
	if _, ok := LookupBackend(BackendLike); !ok {
		t.Fatal("默认 LIKE 后端必须始终在册")
	}
	if _, ok := LookupBackend("NOPE"); ok {
		t.Fatal("未登记后端不该查得到")
	}
	if _, ok := LookupBackend("LIKE"); !ok {
		t.Fatal("后端名要大小写不敏感")
	}
	var called int
	RegisterBackend(&stubBackend{name: "stub", ok: true, called: &called})
	if _, ok := LookupBackend("stub"); !ok {
		t.Fatal("登记后应查得到")
	}
	// 同名重复登记允许覆盖（应用要在 init 里换实现细节时用得着）。
	RegisterBackend(&stubBackend{name: "stub", ok: true, called: &called})
	for _, bad := range []Backend{nil, &stubBackend{name: ""}, &stubBackend{name: BackendLike}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("非法后端 %#v 应 panic", bad)
				}
			}()
			RegisterBackend(bad)
		}()
	}
}

// 默认后端选择：Spec 没填 → LIKE；填了未登记的名字 → 不报错，退回 LIKE。
func TestBackendFallbackOnUnknownName(t *testing.T) {
	resetRegistry(t)
	spec := memoSource()
	spec.Backend = "ghost"
	s := RegisterTable(spec)
	if got := backendFor(s, Request{}).Name(); got != BackendLike {
		t.Fatalf("未登记后端名应退回 like，得到 %s", got)
	}
	// Sources 里仍如实报告登记的名字（便于发现「以为在用 fts5 其实在用 like」）。
	items := Sources()
	if items[0].Backend != "ghost" {
		t.Fatalf("Sources 要如实反映 Spec.Backend: %+v", items[0])
	}
}

// 可用后端优先使用；声明不可用时逐源降级 LIKE 且结果照常返回。
func TestBackendAvailabilityDegradesPerSource(t *testing.T) {
	resetRegistry(t)
	db := newTestDB(t)
	var called int
	RegisterBackend(&stubBackend{name: "fts5", ok: true, called: &called,
		returns: []Hit{mkHit("memo", "note", "stub", 1)}})
	spec := memoSource()
	spec.Backend = "fts5"
	spec.FTS5 = FTS5Spec{Table: "memo_items_fts"}
	RegisterTable(spec)

	resp, err := Query(context.Background(), db, "豆腐", Options{SpaceID: 7})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if called != 1 || resp.Hits[0].ID != "stub" {
		t.Fatalf("可用时应走登记后端: called=%d hits=%+v", called, resp.Hits)
	}

	// 换成「不可用」的桩：必须自动降级到 LIKE 并真查出数据。
	resetRegistry(t)
	RegisterBackend(&stubBackend{name: "fts5", ok: false, reason: "虚表不存在"})
	spec2 := memoSource()
	spec2.Backend = "fts5"
	spec2.FTS5 = FTS5Spec{Table: "memo_items_fts"}
	RegisterTable(spec2)
	if DegradeCount() != 0 {
		t.Fatal("resetRegistry 没清降级计数")
	}
	resp, err = Query(context.Background(), db, "豆腐", Options{SpaceID: 7})
	if err != nil {
		t.Fatalf("降级不该报错: %v", err)
	}
	if len(resp.Hits) != 1 || resp.Hits[0].ID != "1" {
		t.Fatalf("降级后 LIKE 要照常出结果: %+v", resp.Hits)
	}
	if resp.Partial {
		t.Fatal("降级不算 partial")
	}
	if DegradeCount() != 1 {
		t.Fatalf("降级应记一次，得到 %d", DegradeCount())
	}
	// 再搜一次不许重复计数（否则日志会被每次搜索刷满）。
	if _, err := Query(context.Background(), db, "豆腐", Options{SpaceID: 7}); err != nil {
		t.Fatalf("Query: %v", err)
	}
	if DegradeCount() != 1 {
		t.Fatalf("同一源同一后端的降级日志要去重，得到 %d", DegradeCount())
	}
}

// 强制后端（Options.Backend / Request.Backend）优先于源登记值——排障要能对比。
func TestRequestBackendOverridesSpec(t *testing.T) {
	resetRegistry(t)
	db := newTestDB(t)
	var stubCalls int
	RegisterBackend(&stubBackend{name: "probe", ok: true, called: &stubCalls,
		returns: []Hit{mkHit("memo", "note", "probe", 1)}})
	RegisterTable(memoSource()) // 源登记的是 LIKE

	resp, err := Query(context.Background(), db, "豆腐", Options{SpaceID: 7, Backend: "probe"})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if stubCalls != 1 || resp.Hits[0].ID != "probe" {
		t.Fatalf("请求级后端没生效: calls=%d %+v", stubCalls, resp.Hits)
	}
}

// --- FTS5 表达式与建表 SQL ---

func TestFTS5MatchExprQuotesLiterals(t *testing.T) {
	cases := []struct {
		name  string
		query string
		want  string
	}{
		{"普通三字词", "倒垃圾", `"倒垃圾"`},
		{"多词 AND", "倒垃圾 买豆腐", `"倒垃圾" AND "买豆腐"`},
		{"引号必须翻倍", `他说"好"的`, `"他说""好""的"`},
		{"FTS 语法字符不能生效", "abc: ORXY def", `"abc:" AND "ORXY" AND "def"`},
		{"星号不能变成前缀语法", "abc*", `"abc*"`},
		{"百分号下划线原样保留", "100%_ab", `"100%_ab"`},
		{"短词返回空串", "ab", ""},
		{"混合里有短词就整体返空", "倒垃圾 ab", ""},
		{"两字词返回空串（trigram 命中不了）", "感冒", ""},
		{"空检索", "   ", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := FTS5MatchExpr(tc.query, nil); got != tc.want {
				t.Fatalf("FTS5MatchExpr(%q) = %s, 期望 %s", tc.query, got, tc.want)
			}
		})
	}

	// 列过滤模式：每词只在声明过的列里找。
	if got := FTS5MatchExpr("倒垃圾", []string{"title", "note"}); got != `(title:"倒垃圾" OR note:"倒垃圾")` {
		t.Fatalf("列过滤表达式不对: %s", got)
	}
	// 非法列名要拒绝生成表达式（宁可降级也别拼进 SQL）。
	if got := FTS5MatchExpr("倒垃圾", []string{"title; DROP"}); got != "" {
		t.Fatalf("非法列名必须返回空串，得到 %s", got)
	}
}

// LIKE 与 FTS5 对同一句检索必须给出同样的「词都要命中」语义，
// 否则换后端会让用户觉得搜索结果变了。这里锁住多词切分这一层。
func TestFTS5AndLIKEShareTokenizer(t *testing.T) {
	query := "倒垃圾   买豆腐"
	likeTokens := Tokenize(query, MaxTokens)
	expr := FTS5MatchExpr(query, nil)
	for _, tk := range likeTokens {
		if !strings.Contains(expr, `"`+tk+`"`) {
			t.Fatalf("两个后端用词不一致：token=%q expr=%s", tk, expr)
		}
	}
}

func TestFTS5CreateSQLShape(t *testing.T) {
	sqls := FTS5CreateSQL("memo_items", "memo_items_fts", []string{"title", "body"})
	if len(sqls) == 0 {
		t.Fatal("至少要给出建表语句")
	}
	joined := strings.Join(sqls, "\n")
	for _, want := range []string{
		`CREATE VIRTUAL TABLE IF NOT EXISTS "memo_items_fts" USING fts5("title", "body", content="memo_items"`,
		"content_rowid=id",
		"tokenize='trigram'",
		"CREATE TRIGGER IF NOT EXISTS memo_items_fts_ai AFTER INSERT ON memo_items",
		"CREATE TRIGGER IF NOT EXISTS memo_items_fts_ad AFTER DELETE ON memo_items",
		"CREATE TRIGGER IF NOT EXISTS memo_items_fts_au AFTER UPDATE ON memo_items",
		"'delete'",
		"'rebuild'",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("建表 SQL 缺片段 %q，实际：\n%s", want, joined)
		}
	}
	// UPDATE 触发器不能再用 DELETE FROM 虚表（external content 表上会丢旧词或直接报错）。
	if strings.Contains(joined, "DELETE FROM") {
		t.Fatalf("UPDATE 触发器不应出现 DELETE FROM 虚表：\n%s", joined)
	}
	// 参数不全时必须返回 nil（别让迁移跑到一半建出错表）。
	if got := FTS5CreateSQL("", "x", []string{"a"}); got != nil {
		t.Fatalf("缺基表名应返回 nil: %v", got)
	}
	if got := FTS5CreateSQL("t", "x", nil); got != nil {
		t.Fatalf("无列应返回 nil: %v", got)
	}
}

// 当前驱动没编译 fts5：NewFTS5Backend 必须老实报不可用，而不是让搜索炸掉。
// （带 -tags sqlite_fts5 跑测试时这条会自动跳过——两种构建都要绿。）
func TestFTS5BackendUnavailableWithoutDriverSupport(t *testing.T) {
	if hasFTS5(t) {
		t.Skip("当前构建已编译进 fts5，改跑 TestFTS5BackendEndToEnd")
	}
	db := newTestDB(t)
	b := NewFTS5Backend()
	if b.Name() != BackendFTS5 {
		t.Fatalf("后端名不对: %s", b.Name())
	}
	spec := memoSource()
	spec.Backend = BackendFTS5
	spec.FTS5 = FTS5Spec{Table: "memo_items_fts"}
	s := NewTableSearcher(spec)
	ok, reason := b.Available(db, s)
	if ok {
		t.Fatal("没编译 fts5 时不该报可用")
	}
	if reason == "" {
		t.Fatal("不可用必须给人话原因")
	}
	// 整链路：该源自动降级 LIKE，结果照常返回。
	resetRegistry(t)
	RegisterBackend(b)
	RegisterTable(spec)
	resp, err := Query(context.Background(), db, "豆腐", Options{SpaceID: 7})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(resp.Hits) != 1 || resp.Partial {
		t.Fatalf("应降级出结果且不标 partial: %+v", resp)
	}
}

// 没声明 FTS5.Table 时用 fts5 后端必须判不可用（而不是 panic 或搜不到还装没事）。
func TestFTS5BackendWithoutSpec(t *testing.T) {
	db := newTestDB(t)
	b := NewFTS5Backend()
	spec := memoSource()
	spec.Backend = BackendFTS5
	if ok, reason := b.Available(db, NewTableSearcher(spec)); ok || reason == "" {
		t.Fatalf("缺虚表声明要判不可用并给原因: ok=%v reason=%q", ok, reason)
	}
	if ok, _ := b.Available(nil, NewTableSearcher(spec)); ok {
		t.Fatal("没有库句柄时必须不可用")
	}
}

// hasFTS5 查当前测试构建有没有 fts5 模块（独立于生产代码的探测缓存，直接问 sqlite）。
func hasFTS5(t testing.TB) bool {
	t.Helper()
	var n int
	if err := newTestDB(t).Raw("SELECT count(*) FROM pragma_module_list WHERE name = 'fts5'").Scan(&n).Error; err != nil {
		t.Fatalf("探测 fts5 失败: %v", err)
	}
	return n > 0
}

// 真启用 FTS5（go test -tags sqlite_fts5）时的端到端：建虚表、回填、MATCH 命中、
// 相关度排序、可见性仍生效。默认构建下这条会跳过。
func TestFTS5BackendEndToEnd(t *testing.T) {
	if !hasFTS5(t) {
		t.Skip("当前构建没编译 fts5（要 -tags sqlite_fts5），跳过真索引端到端")
	}
	db := newTestDB(t)
	for _, stmt := range FTS5CreateSQL("memo_items", "memo_items_fts", []string{"title", "body"}) {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatalf("建 FTS5 索引失败: %v\n%v", err, stmt)
		}
	}
	resetRegistry(t)
	RegisterBackend(NewFTS5Backend())
	spec := memoSource()
	spec.Backend = BackendFTS5
	spec.FTS5 = FTS5Spec{Table: "memo_items_fts", Columns: []string{"title", "body"}}
	RegisterTable(spec)

	resp, err := Query(context.Background(), db, "感冒", Options{SpaceID: 7})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(resp.Failures) > 0 {
		t.Fatalf("fts5 端到端不该有失败: %+v", resp.Failures)
	}
	if len(resp.Hits) != 1 || !strings.Contains(resp.Hits[0].Title, "感冒") {
		t.Fatalf("应命中感冒那条: %+v", resp.Hits)
	}
	// 回收站与别人的空间仍然搜不到（可见性回调在 fts5 路径下同样生效）。
	if resp, err = Query(context.Background(), db, "秘密", Options{SpaceID: 7}); err != nil || len(resp.Hits) != 0 {
		t.Fatalf("fts5 路径的可见性过滤失效了: %+v %v", resp, err)
	}
	if resp, err = Query(context.Background(), db, "豆腐", Options{SpaceID: 8}); err != nil || len(resp.Hits) != 1 || resp.Hits[0].ID != "4" {
		t.Fatalf("fts5 跨空间过滤不对: %+v %v", resp, err)
	}
}

// FTS5CreateSQL 的 UPDATE 触发器必须在真 SQLite 上把旧词移出索引、新词写进去，
// 且 integrity-check 通过。默认构建没编 fts5 时跳过；-tags sqlite_fts5 下实跑。
func TestFTS5CreateSQLUpdateTriggerSyncsIndex(t *testing.T) {
	if !hasFTS5(t) {
		t.Skip("当前构建没编译 fts5（要 -tags sqlite_fts5），跳过触发器实跑")
	}
	db := newTestDB(t)
	for _, stmt := range FTS5CreateSQL("memo_items", "memo_items_fts", []string{"title", "body"}) {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatalf("建 FTS5 索引失败: %v\n%v", err, stmt)
		}
	}
	count := func(match string) int {
		t.Helper()
		var n int
		if err := db.Raw("SELECT count(*) FROM memo_items_fts WHERE memo_items_fts MATCH ?", match).Scan(&n).Error; err != nil {
			t.Fatalf("MATCH %q 查询失败: %v", match, err)
		}
		return n
	}
	if got := count("买豆腐"); got != 1 {
		t.Fatalf("回填后应命中旧标题 1 条，得到 %d", got)
	}
	if err := db.Exec("UPDATE memo_items SET title = ?, body = ? WHERE id = 1", "新标题", "新内容").Error; err != nil {
		t.Fatalf("更新基表失败: %v", err)
	}
	if got := count("买豆腐"); got != 0 {
		t.Fatalf("更新后旧标题不能留在索引里，MATCH 买豆腐=%d", got)
	}
	if got := count("菜市场"); got != 0 {
		t.Fatalf("更新后旧正文不能留在索引里，MATCH 菜市场=%d", got)
	}
	if got := count("新标题"); got != 1 {
		t.Fatalf("更新后新标题应命中 1 条，得到 %d", got)
	}
	if got := count("新内容"); got != 1 {
		t.Fatalf("更新后新正文应命中 1 条，得到 %d", got)
	}
	if err := db.Exec("INSERT INTO memo_items_fts(memo_items_fts) VALUES('integrity-check')").Error; err != nil {
		t.Fatalf("更新后 FTS5 索引完整性校验失败: %v", err)
	}
}
