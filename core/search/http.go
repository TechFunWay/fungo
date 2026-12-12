// http.go 是全局搜索的 HTTP 面：GET /api/search。
//
// 路由形状（设计 1.5 定稿）：
//
//	GET /api/search?q=倒垃圾&module=chores&limit=20
//	→ 200 {code:0,data:{query,total,limit,partial,tookMs,hits:[{module,kind,id,title,subtitle,score,route}],
//	                                            failures:[{module,kind,reason}],skippedModules:["memo"]}}
//
// 权限口径：路由挂在登录组（RequireAuth），不做角色判定——全局搜索的可见范围
// 由各 Searcher 的 Visible 回调决定，比在底座写「谁能搜什么」更不容易漏。
// 被 core/apps 停用的模块压根不会被调用（query.go 的 selectSources 负责），
// 但**显式**指名要搜一个停用模块时按设计返回 404 + 业务码 1004，
// 让前端能区分「这个模块停着」与「这个模块没有可搜内容」，与模块守卫同一口径。
package search

import (
	"errors"
	"net/http"
	"strings"
	"sync"

	"github.com/TechFunWay/appforge/core/logger"
	"github.com/TechFunWay/appforge/core/response"
	"github.com/TechFunWay/appforge/core/utils"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// RoutePath 是本件注册的路径（挂在登录组下）。集成方核对路由时用得上。
const RoutePath = "/search"

// RegisterRoutes 把全局搜索端点挂到已登录路由组。
//
// 调用时机：应用自己的 SetupAuth，或（推荐）由 core/server 在装配阶段统一挂，
// 让所有新应用默认就有搜索框——集成点见 README/报告，本包不改 core/server。
//
// 参数：auth 必须是已经过了 RequireAuth 的组（否则拿不到 userID，一律 401）；
// db 是查询句柄，可以传 nil（此时只搜不依赖库的源，一般会返回 partial）。
//
// 失败语义：本函数只做注册，不报错；未挂空间上下文的请求 SpaceID 为 0，
// 带空间语义的模块自然搜不到数据（由各模块的 Visible 把关，不是底座兜底）。
func RegisterRoutes(auth *gin.RouterGroup, db *gorm.DB) {
	if auth == nil {
		return
	}
	// 空间上下文由装配层注入（本包不 import core/space，见 doc.go 的分层口径）。
	// 没注入就用原组：SpaceID 恒为 0，带空间语义的源搜不到东西——失败关闭，
	// 不是"全库都能搜到"。
	group := auth
	if factory := SpaceMiddlewareFactory(); factory != nil && db != nil {
		group = auth.Group("", factory(db))
	}
	group.GET(RoutePath, HandleSearch(db))
	// 元数据端点：前端渲染「可搜模块」筛选器用，省得它自己硬编码模块清单。
	group.GET(RoutePath+"/sources", handleSources)
}

// spaceMiddleware 保存装配层注入的「空间中间件工厂」，用锁保护
// （裸读包级变量是数据竞争，本轮已在别处踩过一次）。
//
// 为什么是工厂而不是中间件本体：init() 阶段还没有数据库句柄，而解析当前空间
// 必须查库；由本件在挂路由时把 *gorm.DB 递给工厂。
var (
	spaceMiddlewareMu sync.RWMutex
	spaceMiddleware   func(db *gorm.DB) gin.HandlerFunc
)

// SetSpaceMiddleware 注入「用给定库句柄造一个解析当前空间的中间件」的工厂。
//
// 调用时机：装配层在 core/server 挂路由之前（core/preset/standard 已代做，
// 递的是 space.CurrentSpaceOptional）。传 nil 表示撤销注入，此后 SpaceID 恒为 0。
//
// 为什么不由本包直接 import core/space：同层不互相依赖（见 doc.go 与 layering_test.go）。
func SetSpaceMiddleware(factory func(db *gorm.DB) gin.HandlerFunc) {
	spaceMiddlewareMu.Lock()
	defer spaceMiddlewareMu.Unlock()
	spaceMiddleware = factory
}

// SpaceMiddlewareFactory 返回当前注入的工厂（未注入返回 nil）。
func SpaceMiddlewareFactory() func(db *gorm.DB) gin.HandlerFunc {
	spaceMiddlewareMu.RLock()
	defer spaceMiddlewareMu.RUnlock()
	return spaceMiddleware
}

// Handle 返回裸的 gin.HandlerFunc，供想把 /api/search 挂在自己组（或加额外中间件）
// 的应用直接使用。db 传 nil 时改从 gin 上下文取（见 DBFromContext）。
func Handle(db *gorm.DB) gin.HandlerFunc { return HandleSearch(db) }

// HandleSearch 是端点实现。导出是为了应用在自己的组上挂（例如加限流中间件）。
//
// 查询参数：
//   - q      必填，检索词（服务端会归一化：折叠空白、限长 64 rune）；
//   - module 选填，只搜某个模块；填了停用模块 → 404 + 1004；填了没登记的模块 → 空结果；
//   - kind   选填，只搜某个实体类型（与 module 可同用）；
//   - limit  选填，1..100，默认 20。
func HandleSearch(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		raw := strings.TrimSpace(c.Query("q"))
		if raw == "" {
			response.ErrorBadRequest(c, "请输入搜索关键词")
			return
		}
		opts := Options{
			Module:  strings.TrimSpace(c.Query("module")),
			Kind:    strings.TrimSpace(c.Query("kind")),
			Limit:   utils.Atoi(c.Query("limit"), DefaultLimit),
			Backend: strings.TrimSpace(c.Query("backend")),
			SpaceID: SpaceIDOf(c),
			UserID:  c.GetUint("userID"),
			Role:    c.GetString("role"),
		}
		if opts.Limit < 1 {
			opts.Limit = DefaultLimit
		}
		if opts.Limit > MaxLimit {
			opts.Limit = MaxLimit
		}
		if opts.Backend != "" {
			if _, ok := LookupBackend(opts.Backend); !ok {
				response.ErrorBadRequest(c, "未知的检索后端："+opts.Backend)
				return
			}
		}

		// 显式指名停用模块 → 与模块守卫同一口径（404 + 1004），不让前端猜。
		// 注意判据是「停用」本身，不是「有没有源」：源没登记是空结果，停用了就该明确告知。
		if opts.Module != "" && moduleUnavailable(opts.Module) {
			response.Error(c, http.StatusNotFound, response.CodeModuleDisabled,
				"该模块已被管理员停用，需要的话请到系统设置里开启")
			return
		}

		handle := db
		if handle == nil {
			handle = DBFromContext(c)
		}
		resp, err := Query(c.Request.Context(), handle, raw, opts)
		if err != nil {
			if errors.Is(err, ErrNoSource) {
				// 没有可搜的源（一个都没登记，或登记了但都被停用）：空状态，不是故障。
				if resp == nil {
					resp = &Response{Query: NormalizeQuery(raw), Limit: opts.Limit, Hits: []Hit{}}
				}
				if resp.Hits == nil {
					resp.Hits = []Hit{}
				}
				response.Success(c, resp)
				return
			}
			logger.Warn("search: 全局搜索失败: %v", err)
			response.ErrorBadRequest(c, err.Error())
			return
		}
		response.Success(c, resp)
	}
}

// handleSources 返回可搜索源清单（含被停用的，enabled=false）。
func handleSources(c *gin.Context) {
	response.Success(c, gin.H{"items": Sources()})
}

// SpaceIDOf 取当前请求的空间 ID。
//
// 本件不 import core/space（同层不互相依赖），所以这里只认上下文里已有的值：
// 由调用方在路由上挂 space.SpaceScope / space.CurrentSpaceScope，或应用自己
// 调 SetSpaceResolver 注入解析方式（家庭管家接这里）。
func SpaceIDOf(c *gin.Context) uint {
	spaceResolverMu.RLock()
	f := spaceResolver
	spaceResolverMu.RUnlock()
	return f(c)
}

// SetSpaceResolver 注入空间解析方式。
//
// 调用时机：应用 main / init（启动期一次性设置，不做并发写）。
// 传 nil 恢复默认（只读上下文里的 "spaceID" 键）。
func SetSpaceResolver(f func(*gin.Context) uint) {
	spaceResolverMu.Lock()
	defer spaceResolverMu.Unlock()
	if f == nil {
		spaceResolver = defaultSpaceResolver
		return
	}
	spaceResolver = f
}

// ctxSpaceID 是 core/space 写入上下文的空间 ID 键名（space.CtxSpaceID 的镜像）。
// 写成字面量而不是 import core/space，是为了守住「同层不互相 import」的分层规矩。
const ctxSpaceID = "spaceID"

// defaultSpaceResolver 只认空间中间件已经写进上下文的值；没挂中间件就是 0
// （没有空间概念的应用本来就该是 0，业务模块的 Visible 自己决定怎么处理）。
func defaultSpaceResolver(c *gin.Context) uint {
	if v, ok := c.Get(ctxSpaceID); ok {
		if id, ok := v.(uint); ok {
			return id
		}
	}
	return 0
}

var (
	spaceResolver   = defaultSpaceResolver
	dbResolver      = func(*gin.Context) *gorm.DB { return nil }
	spaceResolverMu sync.RWMutex
	dbResolverMu    sync.RWMutex
)

// SetDBResolver 注入「从请求上下文取库句柄」的方式，供 Handle 不传 db 时用。
//
// 调用时机：应用 main / init 一次性设置。默认实现返回 nil（即必须显式传 db）。
func SetDBResolver(f func(*gin.Context) *gorm.DB) {
	dbResolverMu.Lock()
	defer dbResolverMu.Unlock()
	if f == nil {
		dbResolver = func(*gin.Context) *gorm.DB { return nil }
		return
	}
	dbResolver = f
}

// DBFromContext 按注入的解析器取库句柄。
func DBFromContext(c *gin.Context) *gorm.DB {
	dbResolverMu.RLock()
	f := dbResolver
	dbResolverMu.RUnlock()
	return f(c)
}
