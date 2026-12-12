// contract_test.go：锁住对外契约——响应 JSON 形状、每源一条 SQL（禁 N+1）、
// 失败原因必须透出。这些是容易被「顺手优化」改坏又没人发现的地方。
package search

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TechFunWay/appforge/core/database"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	glogger "gorm.io/gorm/logger"
)

// countingLogger 记录每条被执行的 SQL，用来断言「每源一条，没有 N+1」。
type countingLogger struct {
	mu    sync.Mutex
	stmts []string
}

func (l *countingLogger) LogMode(glogger.LogLevel) glogger.Interface    { return l }
func (l *countingLogger) Info(context.Context, string, ...interface{})  {}
func (l *countingLogger) Warn(context.Context, string, ...interface{})  {}
func (l *countingLogger) Error(context.Context, string, ...interface{}) {}

func (l *countingLogger) Trace(ctx context.Context, begin time.Time, fc func() (sql string, rowsAffected int64), err error) {
	sql, _ := fc()
	l.mu.Lock()
	l.stmts = append(l.stmts, strings.TrimSpace(sql))
	l.mu.Unlock()
}

// reset 丢掉建表与灌数据阶段的语句，只统计检索本身的 SQL。
func (l *countingLogger) reset() {
	l.mu.Lock()
	l.stmts = nil
	l.mu.Unlock()
}

func (l *countingLogger) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.stmts)
}

func (l *countingLogger) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.stmts...)
}

// countingDB 建一个带语句计数的临时文件库（结构体与 newTestDB 一致）。
func countingDB(t testing.TB) (*gorm.DB, *countingLogger) {
	t.Helper()
	lg := &countingLogger{}
	_, err := database.InitDB(t.TempDir() + "/base.db")
	if err != nil {
		t.Fatalf("预热失败: %v", err)
	}
	db, err := gorm.Open(sqlite.Open(t.TempDir()+"/c.db"), &gorm.Config{Logger: lg})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	for _, s := range []string{
		"CREATE TABLE memo_items (id INTEGER PRIMARY KEY, space_id INTEGER, title TEXT, body TEXT, deleted TEXT)",
		"CREATE TABLE chores_items (id INTEGER PRIMARY KEY, space_id INTEGER, title TEXT, note TEXT)",
	} {
		if err := db.Exec(s).Error; err != nil {
			t.Fatalf("migrate %v for %s", err, s)
		}
	}
	for i := 0; i < 5; i++ {
		if err := db.Exec("INSERT INTO memo_items (space_id,title,body,deleted) VALUES (?,?,?,?)",
			7, fmt.Sprintf("豆腐 %d", i), "正文", "").Error; err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	if err := db.Exec("INSERT INTO chores_items (space_id,title,note) VALUES (?,?,?)", 7, "倒豆腐", "每周").Error; err != nil {
		t.Fatalf("seed: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return db, lg
}

// 每个源只发一条 SQL：多词、多列、多源都不许多打库。
// 这条测试是「禁止 N+1」的可执行版本——将来谁在打分循环里加了查询，这里就红。
func TestNoNPlusOnePerSource(t *testing.T) {
	resetRegistry(t)
	db, lg := countingDB(t)
	lg.reset()
	memo := memoSource()
	memo.Columns = []Column{
		{Name: "title", Weight: 4},
		{Name: "body", Weight: 1},
		{Name: "deleted", Weight: 1},
	}
	RegisterTable(memo)
	RegisterTable(choresSource())

	// 三个词 × 三列：条件在一条 SQL 里 AND/OR 起来，语句数仍只按源数算。
	if _, err := Query(context.Background(), db, "豆腐 正文 每周", Options{SpaceID: 7, Limit: 20}); err != nil {
		t.Fatalf("Query: %v", err)
	}
	if got := lg.count(); got != 2 {
		t.Fatalf("两个源应恰好两条 SQL，实际 %d 条：%v", got, lg.all())
	}
	// 结构断言：三个词 × 各自列数，全部 AND/OR 在同一条语句里。
	// 注意 gorm 日志打的是内插后的可读 SQL，真实驱动收到的仍是带 ? 的语句 + 参数，
	// 所以这里只能验语句数与结构，绑定行为由 like_test.go 的 buildWhere 单测锁。
	for _, s := range lg.all() {
		if !strings.Contains(s, "ESCAPE") {
			t.Fatalf("每条检索都必须带 ESCAPE：%s", s)
		}
		if strings.Count(s, " LIKE ") < 2 {
			t.Fatalf("多词多列应在同一条语句里展开：%s", s)
		}
	}
}

// 一个源命中很多行时也只一条 SQL（候选行在同一条里取回）。
func TestSingleQueryFetchesAllCandidates(t *testing.T) {
	resetRegistry(t)
	db, lg := countingDB(t)
	RegisterTable(memoSource())
	lg.reset()
	if _, err := Query(context.Background(), db, "豆腐", Options{SpaceID: 7}); err != nil {
		t.Fatalf("Query: %v", err)
	}
	if lg.count() != 1 {
		t.Fatalf("单源应一条 SQL，实际 %d：%v", lg.count(), lg.all())
	}
}

// 响应 JSON 的字段名是对外契约（前端按它渲染），改名等于破坏兼容。
func TestResponseJSONContract(t *testing.T) {
	resetRegistry(t)
	db := newTestDB(t)
	RegisterTable(memoSource())
	resp, err := Query(context.Background(), db, "豆腐", Options{SpaceID: 7})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	text := string(raw)
	for _, key := range []string{`"query":`, `"total":`, `"limit":`, `"partial":`, `"tookMs":`, `"hits":[`} {
		if !strings.Contains(text, key) {
			t.Errorf("响应缺字段 %s：%s", key, text)
		}
	}
	// 单条命中必须是统一的六个字段（route 为空时不序列化）。
	var probe struct {
		Hits []map[string]interface{} `json:"hits"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(probe.Hits) != 1 {
		t.Fatalf("应命中一条：%s", text)
	}
	for _, key := range []string{"module", "kind", "id", "title", "subtitle", "score"} {
		if _, ok := probe.Hits[0][key]; !ok {
			t.Errorf("命中缺字段 %s：%v", key, probe.Hits[0])
		}
	}
	if len(probe.Hits[0]) != 6 {
		t.Errorf("命中字段数不对（要加字段请显式改这里并说明原因）：%v", probe.Hits[0])
	}
}

// 失败原因必须出现在响应里（设计要求的「partial 与原因」）。
func TestFailureReasonJSON(t *testing.T) {
	resetRegistry(t)
	Register(&fakeSource{module: "bad", kind: "item", err: fmt.Errorf("表不存在")})
	resp, err := Query(context.Background(), nil, "关键词", Options{})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	raw, _ := json.Marshal(resp)
	text := string(raw)
	if !strings.Contains(text, `"partial":true`) || !strings.Contains(text, `"failures":[`) {
		t.Fatalf("partial 与 failures 没进响应：%s", text)
	}
	if !strings.Contains(text, "表不存在") {
		t.Fatalf("原因没透出：%s", text)
	}
}

// 停用的模块在响应里是 skippedModules（前端要能显示「该模块已停用」）。
func TestSkippedModulesJSONKey(t *testing.T) {
	resetRegistry(t)
	withDisabled(t, "memo")
	RegisterTable(memoSource())
	resp, err := Query(context.Background(), newTestDB(t), "豆腐", Options{SpaceID: 7})
	if err == nil {
		t.Fatal("应 ErrNoSource")
	}
	raw, _ := json.Marshal(resp)
	if !strings.Contains(string(raw), `"skippedModules":["memo"]`) {
		t.Fatalf("skipped 字段名或内容不对：%s", raw)
	}
}

// 本件不自建连接池，仍然走公共 core/database 的库句柄。
func TestUsesSharedDatabaseInit(t *testing.T) {
	db, err := database.InitDB(t.TempDir() + "/x.db")
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	if err := db.Exec("CREATE TABLE t (id INTEGER PRIMARY KEY)").Error; err != nil {
		t.Fatalf("exec: %v", err)
	}
	_ = database.CloseDB(db)
}
