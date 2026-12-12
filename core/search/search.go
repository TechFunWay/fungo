// search.go 是可搜索源注册表：Searcher 接口 + Register + 快照。
// 语义与 core/businessconfig / core/eventbus 一致——注册只发生在应用自己的 init()
// 或模块 Setup 里，底座启动完成后注册表就是只读快照。
package search

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"gorm.io/gorm"
)

// Request 是一次检索的输入。底座做完全局归一化（去空白、限长、判空）后传进来，
// Searcher 拿到的 Term 一定是非空、已修剪过的检索词，实现里不必再防御一次。
//
// 字段语义：
//   - Term    检索词（已归一化）；
//   - Kind    可选的实体类型过滤，空串表示不限；自定义 Searcher 也要认这个字段，
//     否则前端「只搜某类」的筛选项会失效；
//   - SpaceID 当前空间 ID，0 表示本应用没有空间概念（或没有可用空间）；
//   - UserID / Role 当前登录用户与其角色，可见性过滤回调要用；
//   - Limit   本源最多返回多少条（聚合层下发的每源额度，不是全局总数）；
//   - DB      检索用的库句柄。可能为 nil（例如纯内存源、外部索引源），
//     取用前必须判空。
type Request struct {
	Term    string
	Kind    string
	SpaceID uint
	UserID  uint
	Role    string
	Limit   int
	// Backend 是本次强制使用的后端名（空 = 用源登记时声明的后端）。
	// 排障时可以拿它在同一个库上对比 LIKE 与 FTS5 的结果与耗时。
	Backend string
	// DB 是检索用的库句柄，可能为 nil（纯内存源、外部索引源），取用前必须判空。
	DB *gorm.DB
}

// Hit 是一条统一的搜索结果。全部模块共用这一个形状，前端只认这六个字段（+ 可选 route）。
//
// ID 一律是字符串：库里是整数主键就写成 "42"，是令牌/UUID 就原样带出，
// 前端按 (module, kind, id) 三元组定位即可，等价于 core/refuri 的 module:kind:id。
//
// Score 是模块自己给的相关度，聚合层按它降序排序。各模块量级不同没关系，
// 聚合层只在「同一 Term 下的候选集合」内比较；但同一模块内必须单调
// （越相关越大），否则排序没有意义。
type Hit struct {
	Module   string  `json:"module"`
	Kind     string  `json:"kind"`
	ID       string  `json:"id"`
	Title    string  `json:"title"`
	Subtitle string  `json:"subtitle"`
	Score    float64 `json:"score"`
	// Route 是前端跳转地址。源没填时聚合层会用 core/refuri 的类型注册表补
	//（模块登记过 module:kind 就有），查不到就留空串，前端自己按 module+kind 兜底。
	Route string `json:"route,omitempty"`
}

// Searcher 是一个模块贡献给全局搜索的可搜索源。
//
// 用途：把「本模块哪些数据可以被搜、怎么搜、谁能搜到」封装成一个对象，
// 让底座不需要认识任何业务表就能聚合出全局搜索结果。
//
// 调用时机：模块在自己的 init()（只有静态声明）或 apps.App.SetupAuth（需要 db /
// 可见性上下文）里 search.Register 一次。多数模块用 NewTableSearcher 现造，
// 只有「搜索逻辑不在本库 SQL 里」的场景（外部索引、内存结构、跨库联邦）
// 才自己实现这个接口。
//
// 失败语义：
//   - Search 返回 error 不会让整个请求失败：聚合层只把这一源记进 failures 并标 partial；
//   - 必须尊重 ctx 的取消与超时，长时间不返回会被聚合层判超时（结果丢弃、计入 failures）；
//   - 不许 panic：聚合层有兜底恢复，但真 panic 了会污染日志并让本源结果丢失；
//   - 查不到结果返回空切片 + nil error，不要返回 error（空结果不是错误）。
type Searcher interface {
	// Module 返回模块 ID，必须与 core/apps 的 App.Name、表前缀同源（单一真源口径）。
	Module() string
	// Kind 返回实体类型标识（如 "task"、"note"），同一模块可以有多个 Searcher。
	Kind() string
	// Search 返回至多 q.Limit 条命中，按 Score 降序（模块自己保证本模块内单调）。
	Search(ctx context.Context, q Request) ([]Hit, error)
}

var (
	registryMu sync.RWMutex
	searchers  []Searcher
)

// key 返回 (module, kind) 组合键，用于查重。
func key(module, kind string) string { return strings.ToLower(module) + "/" + strings.ToLower(kind) }

// Register 登记一个可搜索源。
//
// 调用时机：模块 init() 或 SetupAuth（需要 db 句柄时在 SetupAuth 里调）。
//
// 失败语义：源为 nil、Module() / Kind() 为空、或同一 (module, kind) 重复登记
// 直接 panic —— 与 core/businessconfig、core/refuri 同一风格：装配错误当场炸在
// 开发脸上，绝不拖到运行期变成「搜索结果莫名少一半」。
func Register(s Searcher) {
	if s == nil {
		panic("search: Register 收到 nil 源")
	}
	module := strings.TrimSpace(s.Module())
	kind := strings.TrimSpace(s.Kind())
	if module == "" || kind == "" {
		panic(fmt.Sprintf("search: 源 %T 的 Module()/Kind() 不能为空", s))
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	k := key(module, kind)
	for _, old := range searchers {
		if key(old.Module(), old.Kind()) == k {
			panic(fmt.Sprintf("search: 可搜索源 %s 重复登记（旧的 %T，新的 %T）", k, old, s))
		}
	}
	searchers = append(searchers, s)
}

// Snapshot 返回全部已登记源的只读快照，按 模块 → 实体类型 字典序稳定排列。
// 聚合与自检都用它；调用方拿到的是切片副本，改不动注册表。
func Snapshot() []Searcher {
	registryMu.RLock()
	out := append([]Searcher(nil), searchers...)
	registryMu.RUnlock()
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Module() != out[j].Module() {
			return out[i].Module() < out[j].Module()
		}
		return out[i].Kind() < out[j].Kind()
	})
	return out
}

// SourceInfo 是一个已登记源对外可见的元数据（不含实现细节）。
type SourceInfo struct {
	Module  string `json:"module"`
	Kind    string `json:"kind"`
	Backend string `json:"backend"`
	// Enabled 是当前是否参与搜索（模块被 core/apps 停用后为 false）。
	Enabled bool `json:"enabled"`
}

// Sources 列出全部可搜索源及其后端与启停状态，给前端做「搜哪些模块」的筛选项。
// 停用模块也会列出来（enabled=false），方便界面显示「该模块已停用」而不是凭空消失。
func Sources() []SourceInfo {
	items := Snapshot()
	out := make([]SourceInfo, 0, len(items))
	for _, s := range items {
		out = append(out, SourceInfo{
			Module:  s.Module(),
			Kind:    s.Kind(),
			Backend: backendName(s),
			Enabled: !moduleUnavailable(s.Module()),
		})
	}
	return out
}

// ErrNoSource 是「没有任何可搜索源登记」的哨兵。聚合时全源都不可用就返回它，
// HTTP 层翻成空结果 + partial=false（不是错误，只是没东西可搜）。
var ErrNoSource = errors.New("search: 没有已登记的可搜索源")
