// backends.go 是后端选择层与检索词预处理。
//
// 为什么要有这一层：设计文档口径是「v1 LIKE、后续统一 FTS5」。换后端不该让
// 每个业务模块改一遍自己的注册代码，所以把「怎么查」抽成 Backend，Spec 只声明
// 「查哪张表的哪些列、谁能看」。上线 FTS5 时只改一处：把默认后端换掉，
// 或给单个源填 Spec.Backend = "fts5"。
package search

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/TechFunWay/appforge/core/apps"
	"github.com/TechFunWay/appforge/core/logger"

	"gorm.io/gorm"
)

// Backend 是一个可搜索源的执行后端。实现必须只读、不写库、不猜权限。
//
// 用途：把「怎么检索」从「检索什么」里拆出来，让 LIKE 平滑换成 FTS5。
//
// 调用时机：每次聚合检索时被 TableSearcher 选一次。
//
// 失败语义：
//   - Available 返回 false 表示当前库上这个后端跑不了（虚表没建、驱动没编译 FTS5），
//     调用方会逐源降级到 LIKE 并记一次 WARN 日志，不报错；
//   - Search 返回 error 表示这一源这次没查到，聚合层记进 failures 并标 partial。
type Backend interface {
	// Name 是后端名（"like" / "fts5"），出现在 SourceInfo.backend 与降级日志里。
	Name() string
	// Available 报告后端在当前库上、对这个源能否工作；第二个返回值是不可用的原因。
	Available(db *gorm.DB, t *TableSearcher) (bool, string)
	// Search 执行一次单源检索，返回至多 q.Limit 条命中。
	Search(ctx context.Context, q Request, t *TableSearcher, table string) ([]Hit, error)
}

// 后端注册表。默认只挂 LIKE；FTS5 实现注册进来即可切换，调用方代码不动。
var (
	backendsMu sync.RWMutex
	backends   = map[string]Backend{BackendLike: likeBackend{}}
)

// RegisterBackend 登记一个检索后端。同名重复登记会覆盖旧的（方便应用在自己的
// init 里换掉 FTS5 的实现细节），但绝不允许覆盖默认 LIKE。
//
// 调用时机：应用或后续版本的 init()。
//
// 失败语义：nil、无名、名为 "like" 时 panic（后端都注册不上还搜什么）。
func RegisterBackend(b Backend) {
	if b == nil {
		panic("search: RegisterBackend 收到 nil")
	}
	name := strings.TrimSpace(strings.ToLower(b.Name()))
	if name == "" {
		panic("search: 检索后端必须有名字")
	}
	if name == BackendLike {
		panic("search: 默认后端 like 不允许被覆盖")
	}
	backendsMu.Lock()
	defer backendsMu.Unlock()
	backends[name] = b
}

// LookupBackend 按名取后端。第二个返回值是是否登记过。
func LookupBackend(name string) (Backend, bool) {
	backendsMu.RLock()
	defer backendsMu.RUnlock()
	b, ok := backends[strings.TrimSpace(strings.ToLower(name))]
	return b, ok
}

// backendFor 决定这次检索实际用哪个后端：请求显式指定优先，其次源登记时指定的，
// 最后落到默认 LIKE。未知名字不报错，退成 LIKE——前端传了个不存在的 backend
// 只该少点性能，不该 500。
func backendFor(t *TableSearcher, q Request) Backend {
	name := q.Backend
	if name == "" {
		name = t.spec.Backend
	}
	if name == "" {
		name = BackendLike
	}
	if b, ok := LookupBackend(name); ok {
		return b
	}
	b, _ := LookupBackend(BackendLike)
	return b
}

// backendName 返回一个源当前会用到的后端名（给 Sources 列表用）。
func backendName(s Searcher) string {
	if ts, ok := s.(*TableSearcher); ok {
		if ts.spec.Backend == "" {
			return BackendLike
		}
		return ts.spec.Backend
	}
	return BackendLike
}

// degradeLog 记一次「后端不可用、已逐源降级 LIKE」的 WARN。
// 同一个 源+后端 只记一次：SQLite 没编译 fts5 时每次搜索都刷一遍会把日志淹掉。
var (
	degradeMu sync.Mutex
	degraded  = map[string]bool{}
)

func degradeLog(t *TableSearcher, backend string) {
	key := t.spec.Module + "/" + t.spec.Kind + "@" + backend
	degradeMu.Lock()
	seen := degraded[key]
	degraded[key] = true
	degradeMu.Unlock()
	if seen {
		return
	}
	logger.Warn("search: 源 %s/%s 的后端 %s 在当前库不可用，已降级为 %s（结果仍然返回，只是更慢）",
		t.spec.Module, t.spec.Kind, backend, BackendLike)
}

// ResetDegradeLog 清掉「只记一次」的去重表，让测试能重新观察降级日志。
// 正常业务代码不需要调它。
func ResetDegradeLog() {
	degradeMu.Lock()
	defer degradeMu.Unlock()
	degraded = map[string]bool{}
}

// DegradeCount 返回到目前为止被降级过的 源+后端 组合数（排障与测试用）。
func DegradeCount() int {
	degradeMu.Lock()
	defer degradeMu.Unlock()
	return len(degraded)
}

// moduleUnavailable 报告一个模块当前是否不该出现在搜索结果里：
// 自己被 core/apps 停用，或它依赖的模块不可用（停用沿依赖链传递）。
//
// 为什么用 apps.Unavailable 而不是只调 apps.IsDisabled：Unavailable 第一件事就是查
// IsDisabled，额外把「依赖被停 → 本模块也跑不了」一起算进来。全局搜索直接读业务表，
// 依赖模块被停时它的表可能正处于不一致状态，只判 IsDisabled 会漏掉这一层。
//
// 这里是设计文档「被禁用的模块不得出现在结果里」的落点：聚合层每次检索都现查
// 停用快照，改配置的下一个请求就生效，不需要重启、也不需要各模块自己防。
// ModuleUnavailable 是可替换的停用判定钩子，默认走 core/apps 的依赖感知判定。
//
// 为什么留钩子：单测要能模拟「某模块被停用」而不必先起一遍 sysconfig 与
// apps.RegisterRoutes 的装载链路（apps 自己的测试也是同一种注入手法）。
// 生产代码不要动它。
var ModuleUnavailable = apps.Unavailable

func moduleUnavailable(moduleID string) bool {
	if moduleID == "" {
		return false
	}
	// 先查 IsDisabled（设计文档点名的那个入口，也是最直接的情况），再查依赖链。
	// 两句都留着是有意的：只依赖 Unavailable 的话，一旦上游改了它的传递语义，
	// 「停用模块不得出现在结果里」这条硬要求会静默失效。
	if apps.IsDisabled(moduleID) {
		return true
	}
	return ModuleUnavailable(moduleID)
}

// ErrNoDB 是「检索时没有数据库句柄」。聚合层会把它记进 failures，不会 500。
var ErrNoDB = errors.New("search: 没有可用的数据库句柄")

// 检索词的硬性上限。家用规模下没人会搜超过 8 个词，
// 超出的部分是垃圾输入或注入尝试，直接砍掉。
const (
	// MaxQueryRunes 是检索词的长度上限（rune），超长截断。
	MaxQueryRunes = 64
	// MaxTokens 是一次检索最多拆成几个词（每词都是一次全表 LIKE 条件，不能再放）。
	MaxTokens = 8
)

// NormalizeQuery 把用户输入压成可检索的字符串：
// 去掉控制字符 → 折叠连续空白（含全角空格）为单个半角空格 → 去首尾空白 → 限长。
//
// 用途：所有进入本件的检索词都先过它。LIKE 里带换行/制表/连续空格的输入
// 几乎不可能命中，留着只会放大扫描成本与响应体。
//
// 调用时机：HTTP 层进聚合前；模块自己的搜索接口也建议复用，保证两处行为一致。
//
// 失败语义：不报错。全空白/全控制字符的输入返回空串，调用方按「空检索」处理
// （聚合层直接返回空结果，不打库）。
func NormalizeQuery(raw string) string {
	return collapseSpaces(stripControl(raw))
}

// collapseSpaces 把连续空白（含全角空格 U+3000、不换行空格 U+00A0）压成单个半角空格。
func collapseSpaces(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	prevSpace := false
	for _, r := range s {
		if isSpaceRune(r) {
			if !prevSpace {
				b.WriteRune(' ')
			}
			prevSpace = true
			continue
		}
		prevSpace = false
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// isSpaceRune 认半角/全角/NBSP/制表等一切空白。
func isSpaceRune(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\r', '\v', '\f', '\u00a0', '\u3000':
		return true
	}
	return false
}

// stripControl 去掉控制字符（防把换行/退格/零宽字符带进 SQL 与前端界面）。
// 注意：只删控制字符，不动 emoji 与中日韩文字。
func stripControl(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == 0 {
			continue // NUL 会让 C 层 SQLite 截断字符串，必须无条件去掉
		}
		if isSpaceRune(r) {
			b.WriteRune(r)
			continue
		}
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Tokenize 把检索词按空白拆成最多 max 个词（超出的丢掉）。
// 空串返回 nil。每个词都是原样文本，转义在拼 SQL 时由 EscapeLike 统一处理。
func Tokenize(query string, max int) []string {
	if max <= 0 {
		return nil
	}
	fields := strings.Fields(NormalizeQuery(query))
	if len(fields) == 0 {
		return nil
	}
	if len(fields) > max {
		fields = fields[:max]
	}
	for i := range fields {
		if len([]rune(fields[i])) > MaxQueryRunes {
			fields[i] = string([]rune(fields[i])[:MaxQueryRunes])
		}
	}
	return fields
}
