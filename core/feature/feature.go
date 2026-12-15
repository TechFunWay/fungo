// Package feature 是「可插拔件」的注册表，也是单仓按需装配的关键一环。

// 为什么要有它：一个 git 仓里放几十个包时，"按需使用"取决于 import 图。
// 如果装配件 core/server 直接 import 备份、时间线、搜索、通知……那么应用只要起服务
// 就全吃进来——实测 34 件里有 29 件被拖进最小示例，二进制 27MB。
// 改成注册制之后：core/server 只认这张表，谁被装配取决于**应用 import 了哪些件**
// （空白导入即开启）。要一行拿到全家桶，就空白导入 core/preset/standard。

// 生命周期钩子（由 core/server 按顺序调用）：
//
//	BeforeDatabase() 打开数据库之前跑（只拿 DataDir），用于恢复被中断的换库现场
//	Models()        建表登记，跑在 AutoMigrate 之前
//	AfterMigrate()  播种 / 回灌 / 校验，跑在 AutoMigrate 与分域迁移之后
//	Mount()         挂路由，跑在核心路由之后、静态与 SPA 兜底之前
//	Run()           启动期动作（订阅、心跳、清理任务注册）
package feature

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// Context 是一次装配的现场。件只从这里取自己需要的东西，
// 不许反过来 import core/server（那会把注册制拆回硬耦合）。
//
// 本包刻意不 import core/config：注册表被各层引用，它自己必须零内部依赖，
// 否则「依赖严格向下」这条会在这里断掉。装配件需要递给件的那几个字段直接摊平。
type Context struct {
	DB      *gorm.DB
	DataDir string
	// DisableStats / DeviceType 是统计与自更新这类件会读的两项部署形态信息。
	DisableStats bool
	DeviceType   string

	// 四个认证档次的分组，与各件自己的 RegisterRoutes 参数一一对应。
	Public       *gin.RouterGroup
	OptionalAuth *gin.RouterGroup
	Auth         *gin.RouterGroup
	Admin        *gin.RouterGroup
}

// Feature 是一个可插拔件。ID 与它的 core 包名保持一致（如 "timeline"），
// 因为日志、/api/features 与 sysconfig 开关都以它为准。
type Feature struct {
	ID   string
	Name string
	// Needs 是本件运行所必需的其它件 ID（如 timeline 需要 space 的空间守卫）。
	// 缺失时 core/server 启动即失败——静默少挂路由比直接报错难查得多。
	Needs []string

	// BeforeDatabase 在**打开数据库之前**跑：此时只有 DataDir 可用，DB 为 nil。
	// 备份件用它把上次被强杀留下的「换库换目录」现场归位——必须先于 database.Open，
	// 否则空库会先在目标路径上被创建，连接随后指向被 rename 换掉的旧 inode。
	// 返回错误会终止启动（宁可不起服务，也不要在半替换状态下继续写）。
	BeforeDatabase func(*Context) error
	// BeforeMigrate 在 AutoMigrate 与声明式迁移**之前**跑：备份守卫用它抢在结构变化前拍快照。
	// 返回错误会终止启动（宁可不起服务，也不要无回滚地改表）。
	BeforeMigrate func(*Context) error
	Models        func()
	AfterMigrate  func(*Context) error
	Mount         func(*Context)
	Run           func(*Context)
	// Shutdown 在进程退出前调用（心跳停止、连接释放这类）。按登记的逆序执行。
	Shutdown func(*Context)
}

var (
	mu         sync.RWMutex
	registry   = map[string]*Feature{}
	disabled   = map[string]bool{}
	orderIssue []string
)

// Register 登记一个件。同 ID 重复登记直接 panic：这是装配错误
// （两个件抢同一个身份，装配顺序会决定行为），必须当场炸。
//
// 调用时机：可插拔件自己的 init()。
func Register(f Feature) {
	if strings.TrimSpace(f.ID) == "" {
		panic("feature.Register: 件缺少 ID")
	}
	mu.Lock()
	defer mu.Unlock()
	if old, exists := registry[f.ID]; exists {
		panic(fmt.Sprintf("feature: 件 %q 重复登记（旧 %s，新 %s）", f.ID, old.Name, f.Name))
	}
	copied := f
	copied.Needs = append([]string(nil), f.Needs...)
	registry[f.ID] = &copied
}

// Disable 关掉某个已登记的件（不卸依赖、不改 import，只是不装配）。
// 用于"这个应用不需要匿名统计/自更新"这类部署期决定；未知 ID 会被记下来，
// Check 时报告，避免拼错开关名后静默无效。
func Disable(ids ...string) {
	mu.Lock()
	defer mu.Unlock()
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" {
			disabled[id] = true
		}
	}
}

// Enabled 报告件是否参与本次装配。
func Enabled(id string) bool {
	mu.RLock()
	defer mu.RUnlock()
	return !disabled[id]
}

// active 返回真正参与装配的件（按 ID 升序，稳定）。
//
// 停用会沿依赖链传递：Disable("space") 之后，Needs 里有 space 的 timeline/search
// 也一起不装配——与 core/apps 的 Unavailable 同一口径。理由很实际：只关掉被依赖件、
// 却照常装配依赖它的件，等于把一个明知缺零件的应用推起来，报错点会漂到运行期。
func active() []*Feature {
	mu.RLock()
	defer mu.RUnlock()
	blocked := blockedLocked()
	out := make([]*Feature, 0, len(registry))
	for id, f := range registry {
		if blocked[id] {
			continue
		}
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// blockedLocked 返回本次装配中不会挂载的件集合（显式停用 + 沿依赖链传递停用）。
// 调用方必须已持有 mu 读锁。
func blockedLocked() map[string]bool {
	blocked := map[string]bool{}
	for id := range disabled {
		blocked[id] = true
	}
	// 反复扫到收敛（件的数量是个位数，不必上图算法）
	for changed := true; changed; {
		changed = false
		for id, f := range registry {
			if blocked[id] {
				continue
			}
			for _, need := range f.Needs {
				if blocked[need] {
					blocked[id] = true
					changed = true
					break
				}
			}
		}
	}
	return blocked
}

// All 返回启用中的件，按 Needs 拓扑排序（被需要的排在前面）；
// 存在缺失依赖或环时退回 ID 序，由 Check 负责报错。
func All() []*Feature {
	items := active()
	if err := orderError(items); err != nil {
		return items
	}
	sorted := make([]*Feature, 0, len(items))
	byID := map[string]*Feature{}
	for _, f := range items {
		byID[f.ID] = f
	}
	visited := map[string]int{}
	var visit func(*Feature)
	visit = func(f *Feature) {
		if visited[f.ID] > 0 {
			return
		}
		visited[f.ID] = 1
		for _, need := range f.Needs {
			if dep, ok := byID[need]; ok {
				visit(dep)
			}
		}
		visited[f.ID] = 2
		sorted = append(sorted, f)
	}
	for _, f := range items {
		visit(f)
	}
	return sorted
}

// orderError 检查启用集合的依赖完整性：缺件或成环返回错误描述。
func orderError(items []*Feature) error {
	present := map[string]bool{}
	for _, f := range items {
		present[f.ID] = true
	}
	var missing []string
	for _, f := range items {
		for _, need := range f.Needs {
			if !present[need] {
				missing = append(missing, fmt.Sprintf("%s 需要 %s", f.ID, need))
			}
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("可插拔件依赖不完整：%s", strings.Join(missing, "；"))
	}
	return nil
}

// Check 在装配开始前跑一遍：未知件名、依赖缺失、成环都一次报全。
//
// 调用时机：core/server 在读配置之后、建表之前。返回非 nil 应当直接终止启动。
func Check() error {
	mu.RLock()
	var unknown []string
	for id := range disabled {
		if _, ok := registry[id]; !ok {
			unknown = append(unknown, id)
		}
	}
	mu.RUnlock()
	sort.Strings(unknown)
	if len(unknown) > 0 {
		return fmt.Errorf("feature.Disable 关掉了不存在的件：%s（拼错开关名不会有任何效果）", strings.Join(unknown, "、"))
	}
	items := active()
	var problems []string
	if err := orderError(items); err != nil {
		problems = append(problems, err.Error())
	}
	if cycle := cycleOf(items); cycle != "" {
		problems = append(problems, "可插拔件依赖成环："+cycle)
	}
	if len(problems) > 0 {
		return fmt.Errorf("可插拔件校验失败：\n  - %s", strings.Join(problems, "\n  - "))
	}
	return nil
}

// cycleOf 用三色标记找环，返回环上节点串（无环返回空串）。
func cycleOf(items []*Feature) string {
	byID := map[string]*Feature{}
	for _, f := range items {
		byID[f.ID] = f
	}
	state := map[string]int{}
	var stack []string
	var walk func(string) string
	walk = func(id string) string {
		if state[id] == 2 {
			return ""
		}
		if state[id] == 1 {
			return strings.Join(append(append([]string(nil), stack...), id), " → ")
		}
		state[id] = 1
		stack = append(stack, id)
		if f, ok := byID[id]; ok {
			for _, need := range f.Needs {
				if got := walk(need); got != "" {
					return got
				}
			}
		}
		stack = stack[:len(stack)-1]
		state[id] = 2
		return ""
	}
	for _, f := range items {
		if got := walk(f.ID); got != "" {
			return got
		}
	}
	return ""
}

// RunBeforeDatabase 在打开数据库之前依次执行各件的 BeforeDatabase 钩子。
// 顺序与其它钩子一致（按 Needs 拓扑序），第一个报错就返回。
func RunBeforeDatabase(ctx *Context) error {
	for _, f := range All() {
		if f.BeforeDatabase == nil {
			continue
		}
		if err := f.BeforeDatabase(ctx); err != nil {
			return fmt.Errorf("件 %s 的开库前准备失败: %w", f.ID, err)
		}
	}
	return nil
}

// RunBeforeMigrate 在结构变更前依次执行各件的 BeforeMigrate 钩子。
//
// 顺序与 AfterMigrate 一致（按 Needs 拓扑序）。第一个报错就返回——快照没拍成却继续
// 改表，等于把"可回滚"变成一句空话，所以这里不能像 RunMount 那样宽容。
func RunBeforeMigrate(ctx *Context) error {
	for _, f := range All() {
		if f.BeforeMigrate == nil {
			continue
		}
		if err := f.BeforeMigrate(ctx); err != nil {
			return fmt.Errorf("件 %s 的迁移前准备失败: %w", f.ID, err)
		}
	}
	return nil
}

// RunModels / RunAfterMigrate / RunMount / RunStart：按拓扑序依次执行各件的对应钩子。
func RunModels() {
	for _, f := range All() {
		if f.Models != nil {
			f.Models()
		}
	}
}

func RunAfterMigrate(ctx *Context) error {
	for _, f := range All() {
		if f.AfterMigrate == nil {
			continue
		}
		if err := f.AfterMigrate(ctx); err != nil {
			return fmt.Errorf("件 %s 的迁移后准备失败: %w", f.ID, err)
		}
	}
	return nil
}

func RunMount(ctx *Context) {
	for _, f := range All() {
		if f.Mount != nil {
			f.Mount(ctx)
		}
	}
}

func RunStart(ctx *Context) {
	for _, f := range All() {
		if f.Run != nil {
			f.Run(ctx)
		}
	}
}

// RunShutdown 按装配逆序执行各件的收尾钩子（后装先拆，与 apps 的关停口径一致）。
func RunShutdown(ctx *Context) {
	items := All()
	for i := len(items) - 1; i >= 0; i-- {
		if items[i].Shutdown != nil {
			items[i].Shutdown(ctx)
		}
	}
}

// View 是 /api/features 的单件视图。
type View struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Needs   []string `json:"needs,omitempty"`
	Enabled bool     `json:"enabled"`
	// Note 解释为什么没装（直接关掉 / 被依赖连带）。
	Note string `json:"note,omitempty"`
}

// Statuses 列出全部已登记件（含被 Disable 的），供管理页与 doctor 显示。
func Statuses() []View {
	mu.RLock()
	defer mu.RUnlock()
	blocked := blockedLocked()
	out := make([]View, 0, len(registry))
	for _, f := range registry {
		enabled := !blocked[f.ID]
		note := ""
		if disabled[f.ID] {
			note = "已被显式关闭"
		} else if !enabled {
			for _, need := range f.Needs {
				if blocked[need] {
					reason := "已停用"
					if !disabled[need] {
						reason = "不可用（依赖被停用）"
					}
					note = "依赖 " + need + " " + reason + "，本件一并不装配"
					break
				}
			}
		}
		out = append(out, View{ID: f.ID, Name: f.Name, Needs: append([]string(nil), f.Needs...), Enabled: enabled, Note: note})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Count 返回已登记件数（测试与预算用）。
// 注意：这是"登记了多少件"，不等于"装配了多少件"——后者看 All()。
func Count() int {
	mu.RLock()
	defer mu.RUnlock()
	return len(registry)
}
