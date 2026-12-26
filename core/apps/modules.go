// modules.go 实现模块装配的运行面：导航元数据端点、管理员启停端点与
// 禁用守卫，三者读同一份内存快照（apps 注册表 × modules.disabled），
// 保证「前端导航、路由守卫、定时任务空转检查」看到的启停状态永远一致。
//
// 启停语义（设计 3.1）：禁用 = 停止生效，不是真摘除——gin 路由表启动后
// 不可增删，守卫对被禁用模块的路径返回 HTTP 404 + 业务码 1004；定时任务
// 与事件 handler 由模块在 Run/handler 首行调用 IsDisabled 自行空转。
package apps

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/TechFunWay/fungo/core/response"
	"github.com/TechFunWay/fungo/core/sysconfig"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// cloneMap 复制禁用集合（map 不能用 append 浅拷贝）。
func cloneMap(in map[string]bool) map[string]bool {
	out := make(map[string]bool, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// sysconfigDisabledKey 存「被禁用模块 ID 的 JSON 数组」，系统作用域。
const sysconfigDisabledKey = "modules.disabled"

// CodeModuleDisabled 是被禁用模块的业务码（与 1001/1002/1003 同段）：
// HTTP 仍是 404，但前端能据此区分「功能不存在」与「模块被停用，去设置里开」。
// 码值唯一真源在 core/response，这里保留别名兼容既有引用。
const CodeModuleDisabled = response.CodeModuleDisabled

type moduleState struct {
	mu       sync.RWMutex
	db       *gorm.DB
	disabled map[string]bool
}

var state = &moduleState{disabled: map[string]bool{}}

// DisabledLoader 返回被禁用模块 ID 的集合。可注入替换以便单测脱库；
// 默认实现读 sysconfig 的 modules.disabled 键。
var DisabledLoader = func(db *gorm.DB) (map[string]bool, error) {
	raw, err := sysconfig.GetConfig(db, sysconfigDisabledKey, 0)
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return map[string]bool{}, nil
		}
		return nil, err
	}
	return decodeDisabled(raw), nil
}

func decodeDisabled(raw string) map[string]bool {
	out := map[string]bool{}
	if strings.TrimSpace(raw) == "" {
		return out
	}
	var ids []string
	if err := json.Unmarshal([]byte(raw), &ids); err != nil {
		// 脏数据按「全启用」处理——绝不让一条坏配置把整个应用锁死。
		return out
	}
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" {
			out[id] = true
		}
	}
	return out
}

func encodeDisabled(set map[string]bool) string {
	ids := make([]string, 0, len(set))
	for id := range set {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	b, _ := json.Marshal(ids)
	return string(b)
}

// loadDisabled 从配置库装载禁用清单进内存快照。启动时调用一次；
// 装载失败只记日志不拦启动（守卫随后按全启用处理，失败关闭由具体守卫语义保证——
// 这里选择可用性优先：模块启停是管理功能，读不出来不应挡住整个应用）。
func (s *moduleState) load() {
	set, err := DisabledLoader(s.db)
	if err != nil {
		return
	}
	s.mu.Lock()
	s.disabled = set
	s.mu.Unlock()
}

func (s *moduleState) snapshot() map[string]bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneMap(s.disabled)
}

// IsDisabled 报告模块当前是否被禁用。定时任务与事件 handler 在 Run/handler
// 首行调用它实现空转（设计 3.1：M0 不做真摘除）。
func IsDisabled(moduleID string) bool {
	return state.snapshot()[moduleID]
}

// modulePrefix 返回模块的路由前缀段（不含前导斜杠），供守卫做路径匹配。
func modulePrefix(a App) string {
	if a.RoutePrefix != "" {
		return strings.Trim(a.RoutePrefix, "/")
	}
	return a.Name
}

// firstAPISegment 提取请求路径里 /api/ 之后的第一段（网关前缀已被跳过）。
func firstAPISegment(path string) string {
	idx := strings.Index(path, "/api/")
	if idx < 0 {
		return ""
	}
	rest := path[idx+len("/api/"):]
	if i := strings.Index(rest, "/"); i >= 0 {
		return rest[:i]
	}
	return rest
}

// secondAPISegment 提取请求路径里 /api/ 之后的第二段（子模块路由段），没有则返回空串。
func secondAPISegment(path string) string {
	idx := strings.Index(path, "/api/")
	if idx < 0 {
		return ""
	}
	rest := path[idx+len("/api/"):]
	i := strings.Index(rest, "/")
	if i < 0 {
		return ""
	}
	rest = rest[i+1:]
	if j := strings.Index(rest, "/"); j >= 0 {
		rest = rest[:j]
	}
	return rest
}

// findSubModule 在已注册应用里按路由段找子模块；同应用内 Key 唯一，不同应用
// 互不干扰（调用方先按第一段定位应用名）。
func findSubModule(appName, key string) (SubModule, bool) {
	a, ok := lookupApp(appName)
	if !ok || key == "" {
		return SubModule{}, false
	}
	for _, sub := range a.SubModules {
		if sub.Key == key {
			return sub, true
		}
	}
	return SubModule{}, false
}

// DisableGuard 返回模块禁用守卫：被禁用模块的 API 一律 HTTP 404 + 业务码 1004。
// 只匹配已注册模块的前缀段——框架自身端点（/api/user、/api/configs 等）不受影响。
func DisableGuard() gin.HandlerFunc {
	return func(c *gin.Context) {
		// 模块启停端点自身永远放行（全局 admin 组的 /api/modules/:id/enable|disable
		// 与各应用挂的空间管理出口 /api/<app>/admin/modules/:id/...）：否则停用
		// 后连「重新启用」的入口也被拦死，只能改库救回来（2026-11-30 浏览器
		// 全链路测试发现的自锁死）。只按匹配到的路由模式精确豁免，
		// 不能对任意含 /modules/ 且以 /enable|/disable 结尾的业务路径放行。
		p := c.Request.URL.Path
		if isModuleToggleEndpoint(c.FullPath()) {
			c.Next()
			return
		}
		segment := firstAPISegment(p)
		if segment == "" {
			c.Next()
			return
		}
		// Unavailable 而不是只看自身：依赖被停用时，本模块同样不可用
		// （只判自身会放行到业务层，得到一串「依赖没装配」的内部错误）。
		if Unavailable(segment) {
			reason := "该模块已被管理员停用，需要的话请到系统设置里开启"
			if !IsDisabled(segment) {
				if missing := MissingDependencies(segment); len(missing) > 0 {
					reason = "该模块依赖的功能未启用或缺失：" + strings.Join(missing, "、") + "；请到系统设置里开启后重试"
				}
			}
			response.Error(c, http.StatusNotFound, CodeModuleDisabled, reason)
			c.Abort()
			return
		}
		// 第二段子模块守卫：/api/<应用前缀>/<子模块段>/* 被停用时同样 404+1004。
		// 只对声明了 SubModules 的应用生效，未声明子模块的应用行为完全不变。
		if sub, ok := findSubModule(segment, secondAPISegment(p)); ok && IsDisabled(sub.SubID(segment)) {
			response.Error(c, http.StatusNotFound, CodeModuleDisabled,
				"「"+sub.DisplayName+"」模块已被管理员停用，需要的话请到系统设置里开启")
			c.Abort()
			return
		}
		c.Next()
	}
}

// isModuleToggleEndpoint 只豁免真正的模块启停端点路由模式：
// 全局 /api/modules/:id/(enable|disable) 或 /api/<app>/admin/modules/:id/(enable|disable)。
func isModuleToggleEndpoint(fullPath string) bool {
	for _, action := range []string{"enable", "disable"} {
		if strings.HasSuffix(fullPath, "/api/modules/:id/"+action) ||
			strings.HasSuffix(fullPath, "/admin/modules/:id/"+action) {
			return true
		}
	}
	return false
}

// ModuleView 是 GET /api/modules 的单模块元数据，前端导航与权限界面共用。
type ModuleView struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	Icon        string `json:"icon"`
	RoutePrefix string `json:"route_prefix"`
	NavPosition int    `json:"nav_position"`
	// Enabled 只表示「自身未被停用」；Available 才是前端该不该显示入口——
	// 依赖被停用时 Enabled 仍为 true、Available 为 false，界面可以提示原因，
	// 而不是点进去吃一个 404。
	Enabled   bool `json:"enabled"`
	Available bool `json:"available"`
	// Missing 是当下缺失或已停用的依赖模块 ID；前端据此提示「需要先开启 X」。
	Missing []string `json:"missing,omitempty"`
	// Summary / Requires / Events / Jobs 来自模块声明，供模块管理页解释「这个模块是什么、
	// 依赖谁、会发哪些事件、跑哪些定时任务」，不用翻代码。
	Summary  string      `json:"summary,omitempty"`
	Requires []string    `json:"requires,omitempty"`
	Events   []EventView `json:"events,omitempty"`
	Jobs     []JobView   `json:"jobs,omitempty"`
	// Locked 表示核心模块不可停用（前端置灰开关并显示「核心」）。
	Locked bool `json:"locked,omitempty"`
	// SubModules 是应用内可独立启停的业务子模块。
	SubModules []SubModuleView `json:"sub_modules,omitempty"`
}

// SubModuleView 是子模块的对外视图：ID 是启停端点要传的完整 ID。
type SubModuleView struct {
	ID          string `json:"id"`
	Key         string `json:"key"`
	DisplayName string `json:"display_name"`
	Icon        string `json:"icon,omitempty"`
	Summary     string `json:"summary,omitempty"`
	Enabled     bool   `json:"enabled"`
	Locked      bool   `json:"locked,omitempty"`
}

// EventView 是事件声明的对外视图（结构体而不是原始 EventSpec，避免把内部字段外泄）。
type EventView struct {
	Topic       string `json:"topic"`
	Publish     bool   `json:"publish"`
	Description string `json:"description,omitempty"`
}

// JobView 是定时任务声明的对外视图。
type JobView struct {
	Name        string `json:"name"`
	Schedule    string `json:"schedule,omitempty"`
	Description string `json:"description,omitempty"`
}

func listModuleViews() []ModuleView {
	disabled := state.snapshot()
	out := make([]ModuleView, 0, len(registered))
	for _, a := range registered {
		view := ModuleView{
			ID:          a.Name,
			DisplayName: a.DisplayName,
			Icon:        a.Icon,
			RoutePrefix: a.RoutePrefix,
			NavPosition: a.NavPosition,
			Enabled:     !disabled[a.Name],
			Available:   !Unavailable(a.Name),
			Summary:     a.Summary,
			Requires:    normalizeDeps(a.Name, a.Requires),
			Locked:      a.Locked,
		}
		for _, sub := range a.SubModules {
			if strings.TrimSpace(sub.Key) == "" {
				continue
			}
			view.SubModules = append(view.SubModules, SubModuleView{
				ID:          sub.SubID(a.Name),
				Key:         sub.Key,
				DisplayName: sub.DisplayName,
				Icon:        sub.Icon,
				Summary:     sub.Summary,
				Enabled:     !disabled[sub.SubID(a.Name)],
				Locked:      sub.Locked,
			})
		}
		for _, e := range a.Events {
			view.Events = append(view.Events, EventView{Topic: e.Topic, Publish: e.Publish, Description: e.Description})
		}
		for _, j := range a.Jobs {
			view.Jobs = append(view.Jobs, JobView{Name: j.Name, Schedule: j.Schedule, Description: j.Description})
		}
		// Missing 依赖链解析要走一遍注册表，放在最后算一次就够（模块数量级很小）。
		view.Missing = MissingDependencies(a.Name)
		out = append(out, view)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].NavPosition != out[j].NavPosition {
			return out[i].NavPosition < out[j].NavPosition
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// RegisterRoutes 注册模块装配端点并装载内存快照。由 core/server 在应用路由
// 注册之前调用；守卫（DisableGuard）由调用方挂在同一批路由组上。
func RegisterRoutes(public *gin.RouterGroup, auth *gin.RouterGroup, admin *gin.RouterGroup, db *gorm.DB) {
	state.mu.Lock()
	state.db = db
	state.mu.Unlock()
	state.load()

	// 模块元数据：登录即可读（导航按它渲染，禁用模块不出现在导航里）。
	auth.GET("/modules", func(c *gin.Context) {
		response.Success(c, listModuleViews())
	})

	// 启停：仅管理员。改内存快照 + 落库，下一请求即生效。
	admin.POST("/modules/:id/enable", handleToggleModule(true))
	admin.POST("/modules/:id/disable", handleToggleModule(false))
}

// RegisterSpaceRoutes 把模块启停端点挂到调用方给定门槛的路由组（不强制全局
// admin）。用途：空间型应用把「模块启停」交给空间管理员（2026-11-30
// 浏览器全链路测试发现第二注册用户 403 后增设，与 backup.RegisterSpaceRoutes
// 同一动机）。元数据端点仍走 auth 组的 /modules，这里只补启停。
func RegisterSpaceRoutes(g *gin.RouterGroup) {
	g.POST("/modules/:id/enable", handleToggleModule(true))
	g.POST("/modules/:id/disable", handleToggleModule(false))
}

func handleToggleModule(enable bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.Param("id")
		// 启停 ID 有两种：应用名（"demo"）与子模块完整 ID（"family-system:chore"）。
		// 子模块同样落进 modules.disabled 集合，守卫按第二段匹配读同一份快照。
		var target *App
		locked := false
		lockedName := ""
		for i := range registered {
			if registered[i].Name == id {
				target = &registered[i]
				locked, lockedName = target.Locked, target.DisplayName
				break
			}
			for _, sub := range registered[i].SubModules {
				if sub.SubID(registered[i].Name) == id {
					target = &registered[i]
					locked, lockedName = sub.Locked, sub.DisplayName
					break
				}
			}
			if target != nil {
				break
			}
		}
		if target == nil {
			response.ErrorNotFound(c, "没有这个模块："+id)
			return
		}
		if !enable && locked {
			response.Error(c, http.StatusBadRequest, response.CodeBadRequest,
				"「"+lockedName+"」是核心模块，不能停用")
			return
		}

		state.mu.Lock()
		previous := cloneMap(state.disabled)
		next := cloneMap(state.disabled)
		if enable {
			delete(next, id)
		} else {
			next[id] = true
		}
		state.disabled = next
		state.mu.Unlock()

		if err := sysconfig.UpdateConfig(state.db, sysconfigDisabledKey, encodeDisabled(next), 0); err != nil {
			// 落库失败：回滚内存快照，避免重启后启停状态跳变。
			// 这里直接还原上一份快照，不能再调 state.load()：它内部会拿同一把
			// 写锁，锁外再套一层 Lock 会自死锁，整站请求随后全部挂住。
			state.mu.Lock()
			state.disabled = previous
			state.mu.Unlock()
			response.ErrorInternal(c, "保存模块启停状态失败，已还原本次操作")
			return
		}
		response.Success(c, listModuleViews())
	}
}
