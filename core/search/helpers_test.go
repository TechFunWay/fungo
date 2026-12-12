// helpers_test.go：测试内部工具——重置注册表、临时库、样例源。
// 与生产代码无关，只在 _test.go 里可见。
package search

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/TechFunWay/appforge/core/apps"
	"github.com/gin-gonic/gin"

	"github.com/TechFunWay/appforge/core/database"

	"gorm.io/gorm"
)

// resetRegistry 清空源与后端注册表，测试结束自动恢复，避免用例互相串。
func resetRegistry(t testing.TB) {
	t.Helper()
	registryMu.Lock()
	old := searchers
	searchers = nil
	registryMu.Unlock()
	backendsMu.Lock()
	oldBackends := backends
	backends = map[string]Backend{BackendLike: likeBackend{}}
	backendsMu.Unlock()
	ResetDegradeLog()
	t.Cleanup(func() {
		registryMu.Lock()
		searchers = old
		registryMu.Unlock()
		backendsMu.Lock()
		backends = oldBackends
		backendsMu.Unlock()
		ResetDegradeLog()
	})
}

// newTestDB 建一个临时 SQLite 库：一张备忘表（空间 + 回收站）+ 一张家务表。
// 表结构与业务模块同构，够验可见性、通配符与注入。
func newTestDB(t testing.TB) *gorm.DB {
	t.Helper()
	db, err := database.InitDB(filepath.Join(t.TempDir(), "search.db"))
	if err != nil {
		t.Fatalf("init db: %v", err)
	}
	stmts := []string{
		"CREATE TABLE memo_items (id INTEGER PRIMARY KEY, space_id INTEGER, title TEXT, body TEXT, deleted TEXT)",
		"CREATE TABLE chores_items (id INTEGER PRIMARY KEY, space_id INTEGER, title TEXT, note TEXT)",
		"CREATE INDEX idx_memo_space ON memo_items (space_id, id DESC)",
	}
	for _, s := range stmts {
		if err := db.Exec(s).Error; err != nil {
			t.Fatalf("migrate %v for %s", err, s)
		}
	}
	seed := [][4]interface{}{
		{7, "买豆腐", "菜市场", ""},
		{7, "感冒发烧记录", "需要吃药", ""},
		{7, "已删除的秘密", "不该被搜到", "2026-01-01"},
		{8, "别人家的豆腐", "越权样本", ""},
		{7, "100% 纯牛奶", "百分号必须按字面量匹配", ""},
		{7, "a_b 下划线", "下划线必须按字面量匹配", ""},
		{7, "[方括号] 测试", "中括号必须按字面量匹配", ""},
		{7, "反斜杠" + string(chr(92)) + "测试", "转义符本身", ""},
		{7, `x'; DROP TABLE memo_items; --y`, "注入样本必须原样当文本", ""},
		{7, "单引号" + string(chr(39)) + "样本", "闭合引号必须只当文本", ""},
	}
	for _, row := range seed {
		if err := db.Exec("INSERT INTO memo_items (space_id,title,body,deleted) VALUES (?,?,?,?)",
			row[0], row[1], row[2], row[3]).Error; err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	if err := db.Exec("INSERT INTO chores_items (space_id,title,note) VALUES (?,?,?)",
		7, "倒垃圾", "每周三").Error; err != nil {
		t.Fatalf("seed chores: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB(db) })
	return db
}

// chr 只是为了让种子数据里的反斜杠 / 单引号不依赖 Go 源码转义，读起来更直白。
func chr(c int32) rune { return rune(c) }

// memoSource 是一个「本空间 + 未进回收站」的备忘源，覆盖最常见的接法。
func memoSource() Spec {
	return Spec{
		Module: "memo", Kind: "note", Table: "memo_items",
		Title: "title", Subtitle: "body",
		Columns: []Column{
			{Name: "title", Weight: 4},
			{Name: "body", Weight: 1},
		},
		Visible: func(tx *gorm.DB, q Request) *gorm.DB {
			return tx.Where("space_id = ? AND deleted = ?", q.SpaceID, "")
		},
	}
}

// choresSource 是第二个模块的源，用来验跨模块聚合与停用过滤。
func choresSource() Spec {
	return Spec{
		Module: "chores", Kind: "task", Table: "chores_items",
		Title: "title", Subtitle: "note",
		Columns: []Column{{Name: "title", Weight: 3}},
		Visible: func(tx *gorm.DB, q Request) *gorm.DB {
			return tx.Where("space_id = ?", q.SpaceID)
		},
	}
}

// hitIDs 抽出 "module:id" 列表，方便断言。
func hitIDs(hits []Hit) []string {
	out := make([]string, 0, len(hits))
	for _, h := range hits {
		out = append(out, fmt.Sprintf("%s:%s", h.Module, h.ID))
	}
	return out
}

// titleOf 返回某个 (module,id) 命中的标题，找不到返回空串。
func titleOf(resp *Response, module, id string) string {
	for _, h := range resp.Hits {
		if h.Module == module && h.ID == id {
			return h.Title
		}
	}
	return ""
}

// containsStr 判断切片里有没有某个字符串。
func containsStr(items []string, want string) bool {
	for _, it := range items {
		if it == want {
			return true
		}
	}
	return false
}

// reloadAppsState 用给定的停用清单走一遍 core/apps 的正式装载路径
// （apps.RegisterRoutes 会把 db 与停用快照装进它的进程级状态）。
// 只在本件需要验证「默认停用钩子确实接到 apps」时用。
func reloadAppsState(t *testing.T, loader func(*gorm.DB) (map[string]bool, error)) {
	t.Helper()
	apps.DisabledLoader = loader
	engine := gin.New()
	group := engine.Group("/api")
	apps.RegisterRoutes(group, group, group, newTestDB(t))
}
