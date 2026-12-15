// like_test.go：LIKE 后端的安全与语义——注入、通配符、空白归一、长度上限、
// 参数绑定、可见性过滤、相关度打分、截断。这一块最容易被改坏，
// 每条断言都对应一个真会出的事故，不要为了跑绿放宽。
package search

import (
	"context"
	"strings"
	"testing"

	"gorm.io/gorm"
)

// bs 是单个反斜杠。测试里用拼接而不是字面量，避免多层转义把断言写错。
var bs = string(chr(92))

func TestEscapeLikeCoversWildcards(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"普通中文", "倒垃圾", "倒垃圾"},
		{"百分号", "100%", "100" + bs + "%"},
		{"下划线", "a_b", "a" + bs + "_b"},
		{"转义符本身", "a" + bs + "b", "a" + bs + bs + "b"},
		{"中括号", "[abc]", bs + "[abc" + bs + "]"},
		{"全通配", "%_%", bs + "%" + bs + "_" + bs + "%"},
		{"空串", "", ""},
		{"转义符先替换再换通配", bs + "%", bs + bs + bs + "%"},
		{"引号不动", "a'b\"c", "a'b\"c"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := EscapeLike(tc.in); got != tc.want {
				t.Fatalf("EscapeLike(%q) = %q, 期望 %q", tc.in, got, tc.want)
			}
		})
	}
}

// NormalizeQuery：空白折叠 + 控制字符剔除 + 不吞 emoji 与中日韩。
func TestNormalizeQueryCollapsesWhitespace(t *testing.T) {
	cases := []struct{ in, want string }{
		{"  倒垃圾  ", "倒垃圾"},
		{"感冒\t\n发烧", "感冒 发烧"},
		{"全角　空格", "全角 空格"},
		{"\u00a0不换行空格\u0000", "不换行空格"},
		{"", ""},
		{"   \t\n  ", ""},
		{"emoji 😀 保留", "emoji 😀 保留"},
		{"带\u0007铃", "带铃"},
	}
	for _, tc := range cases {
		if got := NormalizeQuery(tc.in); got != tc.want {
			t.Errorf("NormalizeQuery(%q) = %q, 期望 %q", tc.in, got, tc.want)
		}
	}
}

// Tokenize 限词数 + 限长：不能让用户用一句话拼出上千个 LIKE 条件。
func TestTokenizeBoundsTokensAndLength(t *testing.T) {
	long := strings.Repeat("词", MaxQueryRunes+40)
	toks := Tokenize(long, MaxTokens)
	if len(toks) != 1 {
		t.Fatalf("单词应该只切出一个，得到 %d", len(toks))
	}
	if n := len([]rune(toks[0])); n != MaxQueryRunes {
		t.Fatalf("超长单词必须截断到 %d，得到 %d", MaxQueryRunes, n)
	}
	many := Tokenize(strings.Repeat("a ", MaxTokens+6), MaxTokens)
	if len(many) != MaxTokens {
		t.Fatalf("词数必须夹在 MaxTokens=%d，得到 %d", MaxTokens, len(many))
	}
	if Tokenize("   ", MaxTokens) != nil {
		t.Error("全空白必须切出 nil")
	}
	if Tokenize("a b", 0) != nil {
		t.Error("max<=0 必须返回 nil")
	}
}

// buildWhere 的硬约束：标识符出现在 SQL 文本里，检索词一律走 ? 参数绑定。
func TestBuildWhereBindsValuesNotIdentifiers(t *testing.T) {
	cols := []Column{{Name: "title"}, {Name: "body"}}
	where, args := buildWhere(cols, []string{"感冒", "发烧"}, "sqlite")
	if strings.Contains(where, "感冒") || strings.Contains(where, "发烧") {
		t.Fatalf("检索词绝不能出现在 SQL 文本里: %s", where)
	}
	if n := strings.Count(where, "?"); n != 4 {
		t.Fatalf("2 词 × 2 列应有 4 个占位符，得到 %d: %s", n, where)
	}
	if len(args) != 4 {
		t.Fatalf("参数个数应为 4，得到 %d", len(args))
	}
	if !strings.Contains(where, "ESCAPE") {
		t.Fatalf("必须带 ESCAPE 子句: %s", where)
	}
	if !strings.Contains(where, " AND ") || !strings.Contains(where, " OR ") {
		t.Fatalf("词间 AND、列间 OR 的结构不对: %s", where)
	}
	if !strings.Contains(where, `"title"`) || !strings.Contains(where, `"body"`) {
		t.Fatalf("列名必须加引号: %s", where)
	}
	for _, a := range args {
		p, ok := a.(string)
		if !ok || !strings.HasPrefix(p, "%") || !strings.HasSuffix(p, "%") {
			t.Fatalf("绑定值必须是 %% 包裹的模式，得到 %#v", a)
		}
	}
}

// MySQL 的字符串字面量里反斜杠是转义符，ESCAPE 必须写成双反斜杠；
// SQLite / PostgreSQL 写单个反斜杠。写错在 MySQL 上是整条语句语法错误。
func TestLikeClauseSuffixPerDialect(t *testing.T) {
	cases := map[string]string{
		"mysql":    ` LIKE ? ESCAPE '\\'`,
		"sqlite":   ` LIKE ? ESCAPE '\'`,
		"postgres": ` ILIKE ? ESCAPE '\'`,
	}
	for driver, want := range cases {
		if got := likeClauseSuffixFor(driver); got != want {
			t.Fatalf("%s 的 ESCAPE 片段 = %q，期望 %q", driver, got, want)
		}
	}
}

// 标识符引号必须按方言：MySQL 双引号是字符串字面量（默认 sql_mode），只能用反引号。
func TestQuoteIdentAndBuildWherePerDialect(t *testing.T) {
	if got := quoteIdentFor("mysql", "memo_items"); got != "`memo_items`" {
		t.Fatalf("mysql quoteIdent = %q", got)
	}
	for _, driver := range []string{"sqlite", "postgres", ""} {
		if got := quoteIdentFor(driver, "memo_items"); got != `"memo_items"` {
			t.Fatalf("%s quoteIdent = %q", driver, got)
		}
	}
	cols := []Column{{Name: "title"}}
	mysqlWhere, _ := buildWhere(cols, []string{"豆腐"}, "mysql")
	if !strings.Contains(mysqlWhere, "`title` LIKE") || strings.Contains(mysqlWhere, `"title"`) {
		t.Fatalf("mysql buildWhere = %s", mysqlWhere)
	}
	pgWhere, _ := buildWhere(cols, []string{"豆腐"}, "postgres")
	if !strings.Contains(pgWhere, `"title" ILIKE`) {
		t.Fatalf("postgres buildWhere = %s", pgWhere)
	}
	if got := selectColumns("t", "id", cols, "mysql"); !strings.HasPrefix(got[0], "`t`.`id` AS id") || !strings.Contains(got[1], "`title`") {
		t.Fatalf("mysql selectColumns = %v", got)
	}
}

// isIdent 白名单：挡掉一切带引号、空格、分号、注释符的标识符。
func TestIsIdentWhitelist(t *testing.T) {
	ok := []string{"memo_items", "title", "_x", "A1", strings.Repeat("a", 63)}
	for _, s := range ok {
		if !isIdent(s) {
			t.Errorf("%q 应判合法", s)
		}
	}
	bad := []string{
		"", "a b", "a;b", `"t"`, "1abc", "a-b", "a.b", "中文", "select *",
		"a--", "a/*x*/", strings.Repeat("a", 64), "%", "a\nb", "a" + bs,
	}
	for _, s := range bad {
		if isIdent(s) {
			t.Errorf("%q 应判非法标识符", s)
		}
	}
}

// NewTableSearcher 必须拒掉一切不合法声明——装配期炸掉比运行期漏权好。
func TestNewTableSearcherValidationPanics(t *testing.T) {
	mustPanic := func(name string, spec Spec) {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatalf("%s 应该 panic", name)
				}
			}()
			NewTableSearcher(spec)
		})
	}
	mustPanic("缺模块", Spec{Kind: "note", Table: "t", Public: true, Columns: []Column{{Name: "a"}}})
	mustPanic("缺类型", Spec{Module: "m", Table: "t", Public: true, Columns: []Column{{Name: "a"}}})
	mustPanic("缺表名", Spec{Module: "m", Kind: "k", Public: true, Columns: []Column{{Name: "a"}}})
	mustPanic("无检索列", Spec{Module: "m", Kind: "k", Table: "t", Public: true})
	mustPanic("表名非法", Spec{Module: "m", Kind: "k", Table: "t; DROP", Public: true, Columns: []Column{{Name: "a"}}})
	mustPanic("列名非法", Spec{Module: "m", Kind: "k", Table: "t", Public: true, Columns: []Column{{Name: "a b"}}})
	mustPanic("主键非法", Spec{Module: "m", Kind: "k", Table: "t", ID: "a-b", Public: true, Columns: []Column{{Name: "a"}}})
	mustPanic("排序非法", Spec{Module: "m", Kind: "k", Table: "t", OrderBy: "id DESC;--", Public: true, Columns: []Column{{Name: "a"}}})
	mustPanic("副标题非法", Spec{Module: "m", Kind: "k", Table: "t", Subtitle: "b c", Public: true, Columns: []Column{{Name: "a"}}})
	mustPanic("标题列非法", Spec{Module: "m", Kind: "k", Table: "t", Title: "t;--", Public: true, Columns: []Column{{Name: "a"}}})
	mustPanic("FTS虚表名非法", Spec{Module: "m", Kind: "k", Table: "t", Public: true, Columns: []Column{{Name: "a"}}, FTS5: FTS5Spec{Table: "x y"}})
	mustPanic("FTS虚表列名非法", Spec{Module: "m", Kind: "k", Table: "t", Public: true, Columns: []Column{{Name: "a"}}, FTS5: FTS5Spec{Table: "ok_fts", Columns: []string{"a b"}}})
	mustPanic("没给可见性又没声明公开", Spec{Module: "m", Kind: "k", Table: "t", Columns: []Column{{Name: "a"}}})
	mustPanic("Visible 与 Public 同时给", Spec{Module: "m", Kind: "k", Table: "t", Public: true,
		Columns: []Column{{Name: "a"}}, Visible: func(tx *gorm.DB, q Request) *gorm.DB { return tx }})
}

// 合法声明不该 panic，并且默认值要补齐（主键、候选上限、标题列自动进检索列）。
func TestNewTableSearcherDefaults(t *testing.T) {
	spec := Spec{Module: " memo ", Kind: " note ", Table: "memo_items", Title: "title", Subtitle: "body",
		Columns: []Column{{Name: "body"}}, Public: true}
	s := NewTableSearcher(spec)
	if s.Module() != "memo" || s.Kind() != "note" {
		t.Fatalf("模块/类型没修剪: %s/%s", s.Module(), s.Kind())
	}
	if s.Spec().ID != "id" {
		t.Fatalf("主键默认值不对: %s", s.Spec().ID)
	}
	if s.Spec().CandidateLimit != 200 {
		t.Fatalf("候选上限默认不对: %d", s.Spec().CandidateLimit)
	}
	if !s.Spec().declares("title") {
		t.Fatal("标题列没被自动加进检索列")
	}
	if s.Spec().Backend != BackendLike {
		t.Fatalf("默认后端应是 like，得到 %s", s.Spec().Backend)
	}
	for _, c := range s.Spec().Columns {
		if c.Weight <= 0 || c.MaxRunes <= 0 {
			t.Fatalf("列的权重/长度没补默认值: %+v", c)
		}
	}
	// 超上限要夹住而不是拒绝。
	big := memoSource()
	big.CandidateLimit = 999999
	if got := NewTableSearcher(big).Spec().CandidateLimit; got != 1000 {
		t.Fatalf("候选上限没夹到 1000，得到 %d", got)
	}
}

// 端到端：LIKE 把注入串与通配符当字面量处理，表结构毫发无损。
func TestLikeTreatsInjectionAsLiteral(t *testing.T) {
	resetRegistry(t)
	db := newTestDB(t)
	RegisterTable(memoSource())

	cases := []struct {
		name  string
		query string
		want  []string
	}{
		{"SQL注入分号", "x'; DROP TABLE memo_items; --y", []string{"memo:9"}},
		{"单引号闭合", "单引号'样本", []string{"memo:10"}},
		{"永真条件", "' OR '1'='1", nil},
		{"百分号字面量", "100%", []string{"memo:5"}},
		{"下划线字面量", "a_b", []string{"memo:6"}},
		{"中括号字面量", "[方括号]", []string{"memo:7"}},
		{"反斜杠字面量", "反斜杠" + bs + "测试", []string{"memo:8"}},
		{"多词与", "感冒 发烧", []string{"memo:2"}},
		{"多词不共现", "感冒 豆腐", nil},
		{"大小写不敏感", "A_B", []string{"memo:6"}},
		{"跨字段注入式引号", `"title" LIKE '%z`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := Query(context.Background(), db, tc.query, Options{SpaceID: 7})
			if err != nil {
				t.Fatalf("Query 失败: %v", err)
			}
			if resp.Partial || len(resp.Failures) > 0 {
				t.Fatalf("不该有降级: %+v", resp.Failures)
			}
			got := hitIDs(resp.Hits)
			if len(got) != len(tc.want) {
				t.Fatalf("命中 %+v，期望 %+v", got, tc.want)
			}
			for _, want := range tc.want {
				if !containsStr(got, want) {
					t.Fatalf("缺少命中 %s，实际 %+v", want, got)
				}
			}
		})
	}

	// 通配符攻击必须退化成字面量：搜 % 与 _ 不许命中「全部行」或「任意单字符」。
	for _, pattern := range []string{"%", "_", "__", "%_%", "[abc]"} {
		resp, err := Query(context.Background(), db, pattern, Options{SpaceID: 7})
		if err != nil {
			t.Fatalf("Query(%q): %v", pattern, err)
		}
		for _, h := range resp.Hits {
			if !strings.Contains(h.Title, pattern) && !strings.Contains(h.Subtitle, pattern) {
				t.Errorf("搜 %q 命中了不含该字面量的行 %q（%s）——通配符没被转义", pattern, h.Title, h.ID)
			}
		}
	}

	// 注入样本跑完之后表必须还在（真被拼接执行就会掉表）。
	var count int64
	if err := db.Table("memo_items").Count(&count).Error; err != nil || count != 10 {
		t.Fatalf("memo_items 应完好（%d 行），err=%v", count, err)
	}
}

// 可见性：跨空间与回收站的数据一条都不许出现（这条挂了就是越权事故）。
func TestLikeVisibilityFilterIsEnforced(t *testing.T) {
	resetRegistry(t)
	db := newTestDB(t)
	RegisterTable(memoSource())

	resp, err := Query(context.Background(), db, "豆腐", Options{SpaceID: 7})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(resp.Hits) != 1 || resp.Hits[0].ID != "1" {
		t.Fatalf("只该看到本空间的 1 号，实际 %+v", resp.Hits)
	}

	resp, err = Query(context.Background(), db, "豆腐", Options{SpaceID: 8})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(resp.Hits) != 1 || resp.Hits[0].ID != "4" {
		t.Fatalf("8 号空间应看到 4 号，实际 %+v", resp.Hits)
	}

	if resp, err = Query(context.Background(), db, "秘密", Options{SpaceID: 7}); err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(resp.Hits) != 0 {
		t.Fatalf("回收站条目不该被搜到: %+v", resp.Hits)
	}

	if resp, err = Query(context.Background(), db, "豆腐", Options{}); err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(resp.Hits) != 0 {
		t.Fatalf("没有空间上下文不该搜到任何东西: %+v", resp.Hits)
	}
}

// Public 源不接 Visible 也要能搜（全库公开的数据，例如系统配置）。
func TestPublicSourceWithoutVisibleWorks(t *testing.T) {
	resetRegistry(t)
	db := newTestDB(t)
	spec := memoSource()
	spec.Visible = nil
	spec.Public = true
	spec.Module = "public"
	RegisterTable(spec)
	resp, err := Query(context.Background(), db, "豆腐", Options{})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	// 公开源没有空间过滤，两个空间的豆腐都要出来。
	if len(resp.Hits) != 2 {
		t.Fatalf("公开源应搜到两条豆腐，实际 %+v", resp.Hits)
	}
}

// 表名运行时现算：Spec 用 TableFunc 时每次检索取当时的值，
// 这样身份在 init() 之后才 Configure 也不会拿错表名（底座硬规矩）。
func TestTableFuncResolvedPerQuery(t *testing.T) {
	resetRegistry(t)
	db := newTestDB(t)
	which := "memo_items"
	spec := memoSource()
	spec.Table = ""
	spec.TableFunc = func() string { return which }
	spec.Subtitle = "body"
	spec.Module = "dyn"
	RegisterTable(spec)

	which = "memo_items"
	if resp, err := Query(context.Background(), db, "豆腐", Options{SpaceID: 7}); err != nil {
		t.Fatalf("Query: %v", err)
	} else if len(resp.Hits) != 1 {
		t.Fatalf("固定表名时应命中 1 条: %+v", resp.Hits)
	}

	// 换成另一张表：列名不存在 → 该源失败并 partial，绝不 500、也不拼 SQL。
	which = "chores_items"
	resp, err := Query(context.Background(), db, "豆腐", Options{SpaceID: 7})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if !resp.Partial || len(resp.Failures) != 1 || len(resp.Hits) != 0 {
		t.Fatalf("表结构不匹配应降级成 failure: %+v", resp)
	}

	// 现算出非法表名：同样降级成 failure（表名不进 SQL）。
	which = "memo_items; DROP"
	if resp, err = Query(context.Background(), db, "豆腐", Options{SpaceID: 7}); err != nil {
		t.Fatalf("Query: %v", err)
	}
	if !resp.Partial || !strings.Contains(resp.Failures[0].Reason, "表名非法") {
		t.Fatalf("非法表名应报「表名非法」: %+v", resp.Failures)
	}

	// 空表名同理。
	which = "  "
	if resp, err = Query(context.Background(), db, "豆腐", Options{SpaceID: 7}); err != nil {
		t.Fatalf("Query: %v", err)
	}
	if resp.Partial == false {
		t.Fatalf("空表名也应记 failure: %+v", resp)
	}
}

// 相关度：完全相等 > 前缀 > 任意位置；权重高的列优先。
func TestScoringOrdersByRelevance(t *testing.T) {
	if got := scoreField("豆腐", []string{"豆腐"}); got <= scoreField("买豆腐啊", []string{"豆腐"}) {
		t.Fatalf("完全相等应最高分，得到 %v", got)
	}
	if got := scoreField("豆腐煲", []string{"豆腐"}); got <= scoreField("炖豆腐", []string{"豆腐"}) {
		t.Fatalf("前缀应高于任意位置命中，得到 %v", got)
	}
	if got := scoreField("没有这个词", []string{"豆腐"}); got != 0 {
		t.Fatalf("不命中应为 0 分，得到 %v", got)
	}
	if got := scoreField("感冒 发烧", []string{"感冒", "发烧"}); got <= scoreField("感冒记录", []string{"感冒", "发烧"}) {
		t.Fatalf("命中更多词应该分更高: %v", got)
	}

	resetRegistry(t)
	db := newTestDB(t)
	spec := memoSource()
	RegisterTable(spec)
	resp, err := Query(context.Background(), db, "豆腐", Options{SpaceID: 7})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(resp.Hits) != 1 || resp.Hits[0].Title != "买豆腐" || resp.Hits[0].Subtitle != "菜市场" {
		t.Fatalf("标题/副标题映射不对: %+v", resp.Hits)
	}
}

// 只搜正文命中的那条也要出来，但分数必须低于标题命中。
func TestBodyOnlyMatchRanksBelowTitleMatch(t *testing.T) {
	resetRegistry(t)
	db := newTestDB(t)
	if err := db.Exec("INSERT INTO memo_items (space_id,title,body,deleted) VALUES (?,?,?,?)",
		7, "买菜清单", "记得买豆腐", "").Error; err != nil {
		t.Fatal(err)
	}
	RegisterTable(memoSource())
	resp, err := Query(context.Background(), db, "豆腐", Options{SpaceID: 7})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(resp.Hits) != 2 {
		t.Fatalf("标题命中与正文命中都该出来: %+v", resp.Hits)
	}
	if resp.Hits[0].Title != "买豆腐" {
		t.Fatalf("标题命中必须排在正文命中前面: %+v", resp.Hits)
	}
}

// 关键词落在 MaxRunes 之后的长字段里：SQL 命中后必须用完整原值打分，
// 否则会被截断后的展示值判成 0 分而静默丢弃。
func TestLongFieldMatchBeyondDisplayLimitStillHits(t *testing.T) {
	resetRegistry(t)
	db := newTestDB(t)
	longBody := strings.Repeat("前", 200) + "关键词在很后面"
	if err := db.Exec("INSERT INTO memo_items (space_id,title,body,deleted) VALUES (?,?,?,?)",
		7, "长正文笔记", longBody, "").Error; err != nil {
		t.Fatal(err)
	}
	spec := memoSource()
	spec.Columns = []Column{
		{Name: "title", Weight: 4, MaxRunes: 120},
		{Name: "body", Weight: 1, MaxRunes: 10},
	}
	RegisterTable(spec)
	resp, err := Query(context.Background(), db, "关键词在很后面", Options{SpaceID: 7})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if resp.Partial || len(resp.Failures) > 0 {
		t.Fatalf("不该有失败: %+v", resp.Failures)
	}
	if len(resp.Hits) != 1 || resp.Hits[0].ID != "11" {
		t.Fatalf("长字段里靠后的关键词也必须命中: %+v", resp.Hits)
	}
	if !strings.HasSuffix(resp.Hits[0].Subtitle, "…") || len([]rune(resp.Hits[0].Subtitle)) != 11 {
		t.Fatalf("副标题仍应按 MaxRunes 截断展示: %q", resp.Hits[0].Subtitle)
	}
}

// 超长字段必须截断：整篇正文当标题返回会撑爆响应体、也会把手机端刷成一片。
func TestFieldStringTruncatesAndCasts(t *testing.T) {
	if got := FieldString(strings.Repeat("啊", 30), 10); got != strings.Repeat("啊", 10)+"…" {
		t.Fatalf("截断不对: %s", got)
	}
	if got := FieldString(nil, 10); got != "" {
		t.Fatalf("nil 应为空串: %q", got)
	}
	if got := FieldString([]byte("字节切片"), 0); got != "字节切片" {
		t.Fatalf("[]byte 没转成字符串: %q", got)
	}
	if got := FieldString(int64(42), 0); got != "42" {
		t.Fatalf("整数没转好: %q", got)
	}
	if got := FieldString(true, 0); got != "true" {
		t.Fatalf("布尔没转好: %q", got)
	}
	if got := FieldString(1.5, 0); got != "1.5" {
		t.Fatalf("浮点没转好: %q", got)
	}
	if got := FieldString("第一行\n\n第二行", 0); got != "第一行 第二行" {
		t.Fatalf("空白没折叠: %q", got)
	}
	// 超长检索列在结果里被压短（Spec 的 MaxRunes 生效）。
	res := NewTableSearcher(Spec{Module: "memo", Kind: "note", Table: "memo_items", Title: "title",
		Columns: []Column{{Name: "title", MaxRunes: 4}}, Public: true})
	if got := FieldString(res.Spec().Columns[0].Name, res.Spec().Columns[0].MaxRunes); got != "titl…" {
		t.Fatalf("MaxRunes 没传到取值环节: %q", got)
	}
}

// NULL 列、未命中列不能把打分环节搞崩。
func TestLikeSkipsNullColumns(t *testing.T) {
	resetRegistry(t)
	db := newTestDB(t)
	if err := db.Exec("INSERT INTO chores_items (space_id,title,note) VALUES (?,?,?)", 7, "空笔记", nil).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}
	spec := choresSource()
	spec.Columns = []Column{{Name: "title", Weight: 3}, {Name: "note", Weight: 1}}
	RegisterTable(spec)
	resp, err := Query(context.Background(), db, "空笔记", Options{SpaceID: 7})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(resp.Hits) != 1 || resp.Hits[0].Subtitle != "" {
		t.Fatalf("NULL 副标题应留空而不是崩: %+v", resp.Hits)
	}
}

// 检索列不存在 → 该源报 failure（暴露给排障），不静默返回空。
func TestLikeMissingColumnReportsFailure(t *testing.T) {
	resetRegistry(t)
	db := newTestDB(t)
	spec := memoSource()
	spec.Columns = append(spec.Columns, Column{Name: "not_a_column", Weight: 1})
	RegisterTable(spec)
	resp, err := Query(context.Background(), db, "豆腐", Options{SpaceID: 7})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if !resp.Partial || len(resp.Failures) != 1 || len(resp.Hits) != 0 {
		t.Fatalf("缺列应报 failure: %+v", resp)
	}
	if !strings.Contains(resp.Failures[0].Reason, "memo/note") {
		t.Fatalf("failure 原因要带模块/类型: %s", resp.Failures[0].Reason)
	}
}

// 没有库句柄时不能崩，要按源失败处理。
func TestLikeWithoutDBFailsGracefully(t *testing.T) {
	resetRegistry(t)
	RegisterTable(memoSource())
	resp, err := Query(context.Background(), nil, "豆腐", Options{SpaceID: 7})
	if err != nil {
		t.Fatalf("不该整体报错: %v", err)
	}
	if !resp.Partial || resp.Failures[0].Reason == "" {
		t.Fatalf("应记 failure: %+v", resp)
	}
}
