// query.go 是底座的聚合器 Query(...)：按注册表并发调用各 Searcher，
// 单源失败/超时只降级不整单失败，最后合并成一个按相关度排序的结果集。
package search

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/TechFunWay/appforge/core/logger"
	"github.com/TechFunWay/appforge/core/refuri"

	"gorm.io/gorm"
)

// 聚合层的默认尺度。为什么是这个量级：家用 / 个人系统的模块数量在 5~15 之间，
// 一次检索最多也就 15 个并发 SQL；SQLite 侧 database.InitDB 已经把连接数限成 1
// （写串行、读也走同一池），并发开太高只会把连接池排队变成超时，不会更快。
const (
	// DefaultLimit 是一次全局搜索默认返回的总条数。
	DefaultLimit = 20
	// MaxLimit 是单次请求能要到的上限，超过就夹住（防止有人拿 limit=1e6 打库）。
	MaxLimit = 100
	// DefaultConcurrency 是同时最多几个 Searcher 在跑。
	DefaultConcurrency = 4
	// MaxConcurrency 是配置能上调到的硬上限。
	MaxConcurrency = 16
	// DefaultTimeout 是**单个** Searcher 的超时（不是整次请求的总超时）。
	DefaultTimeout = 1500 * time.Millisecond
	// MaxTimeout 是单源超时的硬上限。
	MaxTimeout = 5 * time.Second
)

// Failure 是一个源这次没查成的记录。
type Failure struct {
	Module string `json:"module"`
	Kind   string `json:"kind"`
	Reason string `json:"reason"`
	// Degraded 为 true 表示后端不可用、已按 LIKE 出结果（不是失败，只是提示）；
	// 目前只在返回体里保留字段位，降级信息走日志，避免把正常搜索标成一堆黄条。
	Degraded bool `json:"degraded,omitempty"`
}

// Response 是 GET /api/search 与 Query(...) 的统一返回体。
//
// partial 语义（设计要求的「响应带 partial 与原因」）：只要有一个源失败或被跳过，
// partial 就是 true，failures 里逐条给原因；partial=false 才代表「全模块都查完了」。
// 前端要在结果区顶部提示「部分模块没查到」而不是静默少结果。
type Response struct {
	Query    string    `json:"query"`
	Total    int       `json:"total"`
	Limit    int       `json:"limit"`
	Partial  bool      `json:"partial"`
	TookMS   int64     `json:"tookMs"`
	Hits     []Hit     `json:"hits"`
	Failures []Failure `json:"failures,omitempty"`
	Skipped  []string  `json:"skippedModules,omitempty"` // 因模块停用被跳过的模块 ID
}

// Options 是聚合调用的可选参数。零值可用 = 全部默认。
type Options struct {
	// Module 只搜这个模块（空 = 全部启用模块）。
	Module string
	// Kind 只搜这个实体类型（空 = 不限）。
	Kind string
	// Limit 总返回条数上限；<=0 用 DefaultLimit，>MaxLimit 夹到 MaxLimit。
	Limit int
	// Concurrency 同时跑几个源；<=0 用 DefaultConcurrency。
	Concurrency int
	// Timeout 单源超时；<=0 用 DefaultTimeout。
	Timeout time.Duration
	// Backend 强制指定后端（排障时对比 LIKE 与 FTS5 用；空 = 尊重各源登记值）。
	Backend string
	// SpaceID / UserID / Role 是当前请求的身份上下文，原样透给各 Searcher。
	// 底座**不用**它们做任何判定——可见性由各源的 Visible 回调负责（设计口径：
	// 底座不猜权限）。没空间概念的应用留 0 即可。
	SpaceID uint
	UserID  uint
	Role    string
}

// clampedLimit 单独收一次总条数上限（无源可跑的分支也要如实回报 limit）。
func clampedLimit(raw int) int {
	if raw <= 0 {
		return DefaultLimit
	}
	if raw > MaxLimit {
		return MaxLimit
	}
	return raw
}

// normalize 把用户传的 Options 收进安全区间，返回（每源额度, 并发度, 超时）。
func (o Options) normalize(sources int) (limit, concurrency int, timeout time.Duration) {
	limit = o.Limit
	if limit <= 0 {
		limit = DefaultLimit
	}
	if limit > MaxLimit {
		limit = MaxLimit
	}
	concurrency = o.Concurrency
	if concurrency <= 0 {
		concurrency = DefaultConcurrency
	}
	if concurrency > MaxConcurrency {
		concurrency = MaxConcurrency
	}
	if concurrency > sources && sources > 0 {
		concurrency = sources
	}
	timeout = o.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	if timeout > MaxTimeout {
		timeout = MaxTimeout
	}
	return limit, concurrency, timeout
}

// Query 是底座的聚合检索入口。
//
// 用途：拿一句检索词，问遍全部启用模块，返回统一形状的命中集合。
// 这是唯一允许调用第三方 Searcher 实现的地方——业务代码不要自己去遍历 Snapshot()。
//
// 调用时机：HTTP handler、以及未来「今日面板 / 时间线」之类要跨模块取数的内核件。
//
// 失败语义：
//   - 返回的 error 只描述「这次检索连跑都没跑起来」（检索词为空、句柄缺失、
//     一个源都没登记）；
//   - 单源失败（报错 / 超时 / panic）一律降级成 Response.Failures 里的一条，
//     整次请求仍然成功返回，Partial=true；
//   - ctx 取消（客户端关页面）不记失败，直接返回已拿到的部分结果。
func Query(ctx context.Context, db *gorm.DB, query string, o Options) (*Response, error) {
	started := time.Now()
	term := NormalizeQuery(query)
	if term == "" {
		return nil, errors.New("search: 检索词为空")
	}
	if len([]rune(term)) > MaxQueryRunes {
		term = string([]rune(term)[:MaxQueryRunes])
	}

	selected := selectSources(o)
	if len(selected) == 0 {
		// 一个源都没挑出来。仍然回一份带 skipped 的空结果：调用方要能分清
		//「压根没登记源」与「登记了但都被停用」，前端提示完全不同。
		return &Response{
			Query:   term,
			Limit:   clampedLimit(o.Limit),
			Hits:    []Hit{},
			Skipped: skippedModules(o, nil),
		}, ErrNoSource
	}

	limit, concurrency, timeout := o.normalize(len(selected))
	// 每源额度：全局上限按源数摊，但保底 5 条、封顶全局上限。
	// 为什么不是「每源都要满」：15 个模块各返回 20 条 = 300 条再截断，白扫 15 倍。
	perSource := limit
	if len(selected) > 1 {
		perSource = limit/len(selected) + 2
		if perSource < 5 {
			perSource = 5
		}
		if perSource > limit {
			perSource = limit
		}
	}
	if o.Kind != "" {
		perSource = limit // 只搜一类实体时没有别家抢额度，全额给
	}

	req := Request{
		Term:    term,
		Kind:    o.Kind,
		SpaceID: o.SpaceID,
		UserID:  o.UserID,
		Role:    o.Role,
		Limit:   perSource,
		Backend: o.Backend,
		DB:      db,
	}

	type outcome struct {
		hits []Hit
		err  error
	}
	results := make([]outcome, len(selected))
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	for i, s := range selected {
		wg.Add(1)
		go func(i int, s Searcher) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i].hits, results[i].err = runOne(ctx, s, req, o.Backend, timeout)
		}(i, s)
	}
	wg.Wait()

	resp := &Response{Query: term, Limit: limit, TookMS: time.Since(started).Milliseconds()}
	var merged []Hit
	for i, s := range selected {
		got := results[i]
		if got.err != nil {
			if errors.Is(got.err, context.Canceled) {
				// 调用方主动取消，不是这个源的错，不记失败。
				continue
			}
			resp.Partial = true
			resp.Failures = append(resp.Failures, Failure{
				Module: s.Module(), Kind: s.Kind(), Reason: got.err.Error(),
			})
			logger.Warn("search: 源 %s/%s 检索失败（已降级）: %v", s.Module(), s.Kind(), got.err)
			continue
		}
		merged = append(merged, got.hits...)
	}

	// 先统一排序再截断：反过来会留下「先跑完的源」而不是「最相关的源」。
	// 截断本身不算 partial——每个源都老老实实查完了，只是总条数上限到了。
	SortHits(merged)
	if limit > 0 && len(merged) > limit {
		merged = merged[:limit]
	}
	fillRoutes(merged)
	resp.Hits = merged
	resp.Total = len(merged)
	if resp.Hits == nil {
		resp.Hits = []Hit{}
	}
	resp.Skipped = skippedModules(o, selected)
	return resp, nil
}

// selectSources 按 Options 从注册表里挑出这次要跑的源，并滤掉被停用的模块。
//
// 「停用模块不得出现在结果里」这条设计硬要求就落在这里：每次检索现查 apps 快照，
// 管理员改了启停配置下一个请求就生效，不需要重启、也不要求各模块自己防。
func selectSources(o Options) []Searcher {
	all := Snapshot()
	out := make([]Searcher, 0, len(all))
	for _, s := range all {
		if o.Module != "" && s.Module() != o.Module {
			continue
		}
		if o.Kind != "" && s.Kind() != o.Kind {
			continue
		}
		if moduleUnavailable(s.Module()) {
			continue // 设计硬要求：被 core/apps 停用的模块不得出现在结果里
		}
		out = append(out, s)
	}
	return out
}

// runOne 跑单个源：加超时、恢复 panic、把 panic 转成 error。
// 一个模块的实现炸了不能带崩整个搜索（同 core/eventbus 的 panic 隔离口径）。
func runOne(ctx context.Context, s Searcher, req Request, backend string, timeout time.Duration) (hits []Hit, err error) {
	defer func() {
		if r := recover(); r != nil {
			hits = nil
			err = fmt.Errorf("搜索源 panic: %v", r)
			logger.Error("search: 源 %s/%s panic: %v", s.Module(), s.Kind(), r)
		}
	}()

	q := req
	if backend != "" {
		q.Backend = backend // 排障用：整次强制走某个后端，空则尊重各源登记值
	}
	if s.Kind() != "" && q.Kind != "" && q.Kind != s.Kind() {
		return nil, nil // selectSources 已过滤，这里只是防住自定义实现的漏判
	}

	sctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	type outcome struct {
		hits []Hit
		err  error
	}
	done := make(chan outcome, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- outcome{nil, fmt.Errorf("搜索源 panic: %v", r)}
			}
		}()
		h, e := s.Search(sctx, q)
		done <- outcome{h, e}
	}()

	select {
	case got := <-done:
		if got.err != nil {
			return nil, got.err
		}
		if len(got.hits) > q.Limit && q.Limit > 0 {
			got.hits = got.hits[:q.Limit]
		}
		for i := range got.hits {
			if got.hits[i].Module == "" {
				got.hits[i].Module = s.Module()
			}
			if got.hits[i].Kind == "" {
				got.hits[i].Kind = s.Kind()
			}
		}
		return got.hits, nil
	case <-sctx.Done():
		// 超时的源不能继续占着 SQLite 连接：让 goroutine 自己跑完回收，
		// 这里先按失败返回，别把整次请求拖死。
		// 超时的源不能继续占着 SQLite 连接：让里面那个 goroutine 自己跑完回收
		// （done 带缓冲，不会永久阻塞），这里先按失败返回，别把整次请求拖死。
		if errors.Is(sctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("检索超时（单源上限 %s）: %w", timeout, sctx.Err())
		}
		return nil, sctx.Err()
	}
}

// fillRoutes 用 core/refuri 的类型注册表补上前端跳转地址。
//
// 为什么值得多这一步：模块已经为了引用关系登记过 refuri.Type{Module, Entity, Route}，
// 搜索结果直接带 route 就不需要前端再硬编码「哪个模块跳哪儿」（设计 3.4 的单一真源口径）。
// 查不到类型就留空串，前端自己按 module+kind 兜底，绝不报错。
func fillRoutes(hits []Hit) {
	for i := range hits {
		if hits[i].Route != "" {
			continue
		}
		ref := refuri.Ref{Module: hits[i].Module, Entity: hits[i].Kind, ID: hits[i].ID}
		if !ref.Valid() {
			continue
		}
		hits[i].Route = ref.Route()
	}
}

// skippedModules 列出「这个模块本来可搜、但因为被停用而没参与」的模块 ID，
// 让前端能老实告诉用户「家务模块已停用，结果里没有它」，而不是让人以为没搜。
func skippedModules(o Options, selected []Searcher) []string {
	inUse := map[string]bool{}
	for _, s := range selected {
		inUse[s.Module()] = true
	}
	var out []string
	seen := map[string]bool{}
	for _, s := range Snapshot() {
		m := s.Module()
		if inUse[m] || seen[m] {
			continue
		}
		if o.Module != "" && m != o.Module {
			continue
		}
		if !moduleUnavailable(m) {
			continue
		}
		seen[m] = true
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}
