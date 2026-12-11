package server

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/TechFunWay/appforge/kit/apps"
	"github.com/TechFunWay/appforge/kit/audit"
	"github.com/TechFunWay/appforge/kit/authz"
	"github.com/TechFunWay/appforge/kit/backup"
	"github.com/TechFunWay/appforge/kit/businessconfig"
	"github.com/TechFunWay/appforge/kit/config"
	"github.com/TechFunWay/appforge/kit/database"
	"github.com/TechFunWay/appforge/kit/eventbus"
	"github.com/TechFunWay/appforge/kit/logger"
	"github.com/TechFunWay/appforge/kit/middleware"
	"github.com/TechFunWay/appforge/kit/notify"
	"github.com/TechFunWay/appforge/kit/realtime"
	"github.com/TechFunWay/appforge/kit/response"
	"github.com/TechFunWay/appforge/kit/scheduler"
	"github.com/TechFunWay/appforge/kit/search"
	"github.com/TechFunWay/appforge/kit/security"
	"github.com/TechFunWay/appforge/kit/space"
	"github.com/TechFunWay/appforge/kit/stats"
	"github.com/TechFunWay/appforge/kit/sysconfig"
	"github.com/TechFunWay/appforge/kit/timeline"
	"github.com/TechFunWay/appforge/kit/update"
	"github.com/TechFunWay/appforge/kit/upload"
	"github.com/TechFunWay/appforge/kit/user"
	"github.com/TechFunWay/appforge/kit/version"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func Start() {
	cfg := config.C

	if cfg.ShowHelp {
		config.PrintHelp()
		os.Exit(0)
	}

	if cfg.ShowVersion {
		version.PrintVersion()
		os.Exit(0)
	}

	if cfg.ResetAdminPassword {
		db, err := database.InitDB(cfg.DBPath)
		if err != nil {
			fmt.Printf("Failed to connect database: %v\n", err)
			os.Exit(1)
		}
		defer database.CloseDB(db)

		if err := user.ResetAdminPassword(db); err != nil {
			fmt.Printf("Failed to reset admin password: %v\n", err)
			os.Exit(1)
		}
		os.Exit(0)
	}

	if cfg.LogMode == "release" {
		gin.SetMode(gin.ReleaseMode)
	}

	if err := logger.Init(cfg.LogDir, cfg.LogRetentionDays, cfg.LogConsole); err != nil {
		fmt.Printf("Failed to init logger: %v\n", err)
		os.Exit(1)
	}
	defer logger.Close()

	db, err := database.InitDB(cfg.DBPath)
	if err != nil {
		fmt.Printf("Failed to connect database: %v\n", err)
		os.Exit(1)
	}
	defer database.CloseDB(db)

	// 业务配置（2026-12-10 全应用口径：差异化需求靠加一条配置，不是改代码或分叉版本）：
	// 表随底座一起建，应用只需在自己的 init() 里 RegisterDefaults，不必再手写建表迁移。
	businessconfig.RegisterModels()

	// 权限模板（M2+）：自定义模板可以落库，表随底座一起建，
	// 不打算用模板的应用只是多一张空表，行为完全不变（semver 只增不改）。
	authz.RegisterModels()

	if err := database.AutoMigrate(db); err != nil {
		fmt.Printf("Failed to migrate database: %v\n", err)
		os.Exit(1)
	}
	if err := businessconfig.Migrate(db); err != nil {
		fmt.Printf("Failed to seed business configs: %v\n", err)
		os.Exit(1)
	}

	// 把落库的权限模板回灌进内存注册表。这一步**刻意不拦启动**：
	// 表刚建时是空的，老库升级时也允许读失败（模板是管理页的便利件，
	// 读不到只是少几个可套用的名字，判定链路照旧按成员 permissions 走）。
	if loaded, err := authz.LoadTemplates(db); err != nil {
		logger.Warn("读取已保存的权限模板失败，本轮只用代码里登记的模板：%v", err)
	} else if loaded > 0 {
		logger.Info("已装载 %d 份权限模板", loaded)
	}
	// 业务配置表要进整目录数据包的必备表：缺了这张表的包不允许恢复，
	// 否则应用回来一看配置全没了，等于把「可回滚」变成「回滚到坏状态」。
	// 底座自己新增的表登记为「提示表」而不是硬必备：否则老版本打的数据包恢复不了。
	backup.RegisterBundleAdvisoryTable(businessconfig.TableName())
	backup.RegisterBundleAdvisoryTable("timeline_events")
	backup.RegisterBundleAdvisoryTable("authz_templates")

	if err := database.RunUpgrades(db, version.Version, database.Upgrades); err != nil {
		fmt.Printf("Failed to run upgrades: %v\n", err)
		os.Exit(1)
	}

	if err := apps.MigrateAll(db); err != nil {
		fmt.Printf("Failed to run app migrations: %v\n", err)
		os.Exit(1)
	}

	// 结算上一次自更新的结果（若存在 pending 标记）：版本一致记完成，不一致记失败。
	update.SettlePendingUpdate(db, cfg.DataDir)

	if err := sysconfig.InitDefaultConfigs(db); err != nil {
		fmt.Printf("Failed to init default configs: %v\n", err)
		os.Exit(1)
	}

	logger.SetRetentionFunc(func() int {
		val, err := sysconfig.GetConfig(db, "log_retention_days", 0)
		if err != nil || val == "" {
			return cfg.LogRetentionDays
		}
		if days, err := strconv.Atoi(val); err == nil {
			return days
		}
		return cfg.LogRetentionDays
	})
	// Keep database-backed operation history aligned with the administrator's
	// log retention policy. The job is registered before scheduler.Start.
	audit.RegisterCleanup(db)
	// 时间线保留期清理（M2+）：sync.Once 幂等；不看开关——停用只是不再新增，
	// 已有历史行照样按 timeline_retention_days 收，避免「关了就永远不清」。
	timeline.RegisterCleanup(db)

	jwtSecret, err := sysconfig.GetConfig(db, "jwt_secret", 0)
	if err != nil || jwtSecret == "" {
		fmt.Println("Failed to get JWT secret")
		os.Exit(1)
	}

	// 飞牛双入口（2026-12-07 全应用口径）：显式给出与直连不同的 -gateway-web-dir
	// 时，直连 TCP 与网关 socket 各用一套路由与前端——直连只提供 /api/* 与直连前端、
	// 走应用自身账号；网关只提供 <前缀>/api/* 与网关前端、走飞牛注入身份。
	// 只给一套前端时保持旧的单路由行为（直连端口把 / 重定向到网关前缀），
	// 存量应用升级底座不会改变既有访问方式。
	directRouter, gatewayRouter, dualEntry := entryRouters(cfg, db, jwtSecret)

	// 匿名使用统计：即使启动级退出也初始化身份，确保赞赏端点不会空名上报。
	// 启动禁用时不起心跳；运行时每次心跳都检查 stats_enabled。
	stats.OptOut(cfg.DisableStats)
	stats.Init(version.AppName, version.Version, cfg.DeviceType, cfg.DataDir)
	if !cfg.DisableStats {
		stats.StartWithDB(version.AppName, version.Version, cfg.DeviceType, cfg.DataDir, db)
		defer stats.Stop()
	}

	// Start background jobs registered by the framework or apps.
	sched := scheduler.Start()
	defer sched.Stop()

	logger.Info("========================================")
	logger.Info("  %s %s", version.AppName, version.Version)
	logger.Info("========================================")
	logger.Info("  Listen:      %s", ListenAddress(cfg.Host, cfg.Port))
	logger.Info("  Data Dir:    %s", cfg.DataDir)
	logger.Info("  Database:    %s", cfg.DBPath)
	if dualEntry {
		logger.Info("  Web Dir:     %s（直连） / %s（网关）", cfg.WebDir, cfg.GatewayWebDir)
	} else {
		logger.Info("  Web Dir:     %s", cfg.WebDir)
	}
	logger.Info("  Upload Dir:  %s", cfg.UploadDir)
	if cfg.FnOSApp {
		logger.Info("  Gateway:     %s", cfg.GatewayPrefix)
		logger.Info("  Socket:      %s", cfg.GatewaySocket)
		logger.Info("  Access URL:  http://localhost:%d", cfg.Port)
	} else {
		logger.Info("  Access URL:  http://localhost:%d", cfg.Port)
	}
	if cfg.RateLimit > 0 {
		logger.Info("  Rate Limit:  %d req/min per IP", cfg.RateLimit)
	}
	logger.Info("========================================")

	listeners, err := listen(cfg)
	if err != nil {
		logger.Error("Failed to listen: %v", err)
		os.Exit(1)
	}
	for _, listener := range listeners {
		defer listener.Listener.Close()
	}
	if cfg.FnOSApp {
		defer func() {
			if err := removeGatewaySocket(cfg.GatewaySocket); err != nil {
				logger.Error("清理网关 socket 失败: %v", err)
			}
		}()
	}

	servers := make([]*http.Server, 0, len(listeners))
	for _, listener := range listeners {
		var handler http.Handler
		if listener.IsFnOSGateway {
			handler = gatewayRouter
		} else if dualEntry {
			handler = newDualDirectHandler(directRouter, cfg)
		} else {
			handler = newDirectHandler(directRouter, cfg)
		}
		srv := newHTTPServer(handler, listener.IsFnOSGateway)
		servers = append(servers, srv)
		go func(srv *http.Server, listener net.Listener) {
			if err := srv.Serve(listener); err != nil && err != http.ErrServerClosed {
				logger.Error("Server error: %v", err)
				os.Exit(1)
			}
		}(srv, listener.Listener)
	}

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	logger.Info("Shutting down server...")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	for _, srv := range servers {
		if err := srv.Shutdown(ctx); err != nil {
			logger.Error("Server forced to shutdown: %v", err)
		}
	}

	apps.ShutdownAll()

	logger.Info("Server exited")
}

// newDirectHandler keeps the configured TCP port useful in fnOS mode while
// preserving the single canonical gateway-prefixed SPA URL. The browser is
// redirected before loading assets, so Vite's /app/<appname>/ base is intact.
// A registered apps.RootFallback may take over direct-listener paths first;
// the callback must leave gateway-prefixed paths to the application's own UI.
func newDirectHandler(handler http.Handler, cfg config.Config) http.Handler {
	if !cfg.FnOSApp {
		return handler
	}
	prefix := strings.TrimSuffix(cfg.GatewayPrefix, "/") + "/"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stripGatewayHeaders(r)
		if apps.RootFallback != nil && apps.RootFallback(w, r) {
			return
		}
		if r.URL.Path == "/" {
			http.Redirect(w, r, prefix, http.StatusTemporaryRedirect)
			return
		}
		handler.ServeHTTP(w, r)
	})
}

// ListenAddress 把「监听地址 + 端口」拼成 net.Listen 要用的形式：
// 空值与 0.0.0.0 / :: / * 一律按全部网卡（":端口"，与底座历史行为完全一致），
// 其余按具体地址绑定（填 127.0.0.1 就只允许本机访问）。
// 调用时机：listen() 绑端口；应用侧要打印访问地址时也可以复用。
func ListenAddress(host string, port int) string {
	h := strings.TrimSpace(host)
	if h == "" || h == "0.0.0.0" || h == "::" || h == "*" {
		return fmt.Sprintf(":%d", port)
	}
	return net.JoinHostPort(h, strconv.Itoa(port))
}

// entryRouters builds the routers for both fnOS entries.
// In dual-entry mode the
// direct listener gets its own router (own frontend, /api/* only) and the
// gateway listener gets a gateway-scoped router; otherwise a single router
// serves both, exactly as before.
func entryRouters(cfg config.Config, db *gorm.DB, jwtSecret string) (direct, gateway *gin.Engine, dual bool) {
	directCfg, gatewayCfg, dual := entryConfigs(cfg)
	direct = NewRouterWithOptions(directCfg, db, jwtSecret, RouterOptions{FnOSDirectSide: dual})
	if !dual {
		return direct, direct, false
	}
	return direct, NewRouter(gatewayCfg, db, jwtSecret), true
}

// entryConfigs 按双入口口径拆出两套配置。dual 为 false 时两个返回值都等于入参，
// 调用方继续用同一路由服务两个监听器（旧行为）。
func entryConfigs(cfg config.Config) (direct, gateway config.Config, dual bool) {
	if !cfg.DualEntry() {
		return cfg, cfg, false
	}
	direct = cfg
	direct.FnOSApp = false
	direct.GatewaySocket = ""
	direct.GatewayWebDir = ""
	// 前缀本身留着：一是让直连侧能认出并拒绝网关命名空间，二是登出时要按
	// 同一路径清掉网关注入的会话 Cookie（Cookie 不分端口）。
	gateway = cfg
	gateway.WebDir = cfg.GatewayWebDir
	return direct, gateway, true
}

// newDualDirectHandler serves the direct TCP listener in dual-entry mode: the
// gateway-prefixed namespace is not mounted here at all, so the listener only
// exposes /api/* plus the direct frontend build. fnOS identity headers are
// stripped because the direct port authenticates with the application's own
// accounts (JWT / API key), never with injected gateway identity.
func newDualDirectHandler(handler http.Handler, cfg config.Config) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stripGatewayHeaders(r)
		if apps.RootFallback != nil && apps.RootFallback(w, r) {
			return
		}
		handler.ServeHTTP(w, r)
	})
}

// stripGatewayHeaders removes every fnOS gateway identity header from a
// direct-port request. The gateway socket marks its connections server-side
// (see newHTTPServer), so a client that forges X-Trim-* on the TCP listener
// must never reach the identity resolution code.
func stripGatewayHeaders(r *http.Request) {
	for name := range r.Header {
		if strings.HasPrefix(strings.ToLower(name), "x-trim-") {
			delete(r.Header, name)
		}
	}
}

type listenerBinding struct {
	Listener      net.Listener
	IsFnOSGateway bool
}

func newHTTPServer(handler http.Handler, fnOSGateway bool) *http.Server {
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	if fnOSGateway {
		srv.ConnContext = func(ctx context.Context, _ net.Conn) context.Context {
			return user.MarkFnOSGateway(ctx)
		}
	}
	return srv
}

func listen(cfg config.Config) ([]listenerBinding, error) {
	tcpListener, err := net.Listen("tcp", ListenAddress(cfg.Host, cfg.Port))
	if err != nil {
		return nil, err
	}
	listeners := []listenerBinding{{Listener: tcpListener}}
	if !cfg.FnOSApp {
		return listeners, nil
	}
	if cfg.GatewaySocket == "" {
		tcpListener.Close()
		return nil, fmt.Errorf("-fnos-app requires -gateway-socket")
	}
	if !strings.HasPrefix(cfg.GatewayPrefix, "/app/") {
		tcpListener.Close()
		return nil, fmt.Errorf("-gateway-prefix must begin with /app/")
	}
	if err := os.MkdirAll(filepath.Dir(cfg.GatewaySocket), 0755); err != nil {
		tcpListener.Close()
		return nil, fmt.Errorf("create gateway socket directory: %w", err)
	}
	if err := removeGatewaySocket(cfg.GatewaySocket); err != nil {
		tcpListener.Close()
		return nil, fmt.Errorf("remove stale gateway socket: %w", err)
	}
	listener, err := net.Listen("unix", cfg.GatewaySocket)
	if err != nil {
		tcpListener.Close()
		return nil, fmt.Errorf("listen on gateway socket: %w", err)
	}
	return append(listeners, listenerBinding{Listener: listener, IsFnOSGateway: true}), nil
}

func removeGatewaySocket(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	// Never let a configuration typo or path replacement delete an ordinary
	// user file. Symlinks are rejected too; only an actual Unix socket is stale.
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("%s is not a Unix socket", path)
	}
	return os.Remove(path)
}

// RouterOptions contains opt-in HTTP response policies for NewRouterWithOptions.
// The zero value preserves NewRouter's behavior: web assets are compressed, but
// API JSON responses keep their existing identity encoding.
type RouterOptions struct {
	CompressAPIJSON bool
	// FnOSDirectSide marks the direct-listener half of the fnOS dual-entry
	// split (2026-12-07 family rule). Such a router must not expose anything
	// that belongs to the gateway: neither the login trampoline page nor the
	// gateway-prefixed namespace. Only entryRouters sets it; applications
	// building a single router leave it false and keep the old behavior.
	FnOSDirectSide bool
}

// NewRouter builds the full API router (all middleware, routes and registered
// apps) without starting an HTTP listener. Start uses it in production; tests
// use it to exercise the API against an in-memory database.
func NewRouter(cfg config.Config, db *gorm.DB, jwtSecret string) *gin.Engine {
	return NewRouterWithOptions(cfg, db, jwtSecret, RouterOptions{})
}

// NewRouterWithOptions is NewRouter with explicit optional response policies.
func NewRouterWithOptions(cfg config.Config, db *gorm.DB, jwtSecret string, opts RouterOptions) *gin.Engine {
	r := gin.New()
	// Gin trusts proxy headers from every remote address by default. Only a
	// loopback reverse proxy may supply the public client IP; direct clients
	// cannot rotate X-Forwarded-For to evade rate limits or falsify audit logs.
	if err := r.SetTrustedProxies([]string{"127.0.0.1", "::1"}); err != nil {
		panic(fmt.Errorf("configure trusted proxies: %w", err))
	}
	r.Use(middleware.Logger())
	r.Use(gin.Recovery())
	r.Use(middleware.CORS(cfg.CORSOrigin))
	r.Use(middleware.LimitJSONBody(1 << 20))

	// 双入口的直连侧不挂网关命名空间：带着 /app/<包名>/ 前缀打直连端口一律 404，
	// 既不回落 SPA，也不与网关侧路由重叠（2026-12-07 双入口验收项）。
	if opts.FnOSDirectSide && cfg.GatewayPrefix != "" {
		namespace := strings.TrimSuffix(cfg.GatewayPrefix, "/")
		r.Use(func(c *gin.Context) {
			path := c.Request.URL.Path
			if path == namespace || strings.HasPrefix(path, namespace+"/") {
				response.ErrorNotFound(c, "接口不存在")
				c.Abort()
				return
			}
			c.Next()
		})
	}

	apiPrefix := "/api"
	if cfg.FnOSApp {
		apiPrefix = strings.TrimSuffix(cfg.GatewayPrefix, "/") + "/api"
	}
	isAPIRequest := func(c *gin.Context) bool {
		requestPath := c.Request.URL.Path
		return requestPath == apiPrefix || strings.HasPrefix(requestPath, apiPrefix+"/")
	}
	if cfg.WebDir != "" {
		gatewayPrefix := ""
		if cfg.FnOSApp {
			gatewayPrefix = cfg.GatewayPrefix
		}
		// These are engine-level middleware so the SPA NoRoute fallback receives
		// the same cache and compression policy as registered static routes.
		r.Use(middleware.StaticCacheHeaders(middleware.StaticCacheOptions{
			GatewayPrefix: gatewayPrefix,
			Skip:          isAPIRequest,
		}))
		r.Use(middleware.Compress(middleware.CompressOptions{Skip: isAPIRequest}))
	}
	if opts.CompressAPIJSON {
		// API compression is deliberately opt-in and JSON-only. The complementary
		// Skip keeps this wrapper away from web assets when both policies are on.
		r.Use(middleware.Compress(middleware.CompressOptions{
			ContentTypes: []string{"application/json", "application/*+json"},
			Skip:         func(c *gin.Context) bool { return !isAPIRequest(c) },
		}))
	}

	appGroup := r.Group("")
	if cfg.FnOSApp {
		appGroup = r.Group(strings.TrimSuffix(cfg.GatewayPrefix, "/"))
	}
	api := appGroup.Group("/api")

	api.GET("/version", func(c *gin.Context) {
		info := version.GetVersion()
		// Embedded fnOS gateway entries need the real service port so the SPA
		// opened on the gateway origin (a stale bookmark, a hidden login entry)
		// can hand off to the direct listener. Zero means "not applicable".
		info["servicePort"] = strconv.Itoa(cfg.Port)
		response.Success(c, info)
	})

	// Liveness/readiness probe for Docker, NAS health checks, uptime monitors.
	api.GET("/health", func(c *gin.Context) {
		response.Success(c, gin.H{
			"status":  "ok",
			"version": version.Version,
			"time":    time.Now().Format(time.RFC3339),
		})
	})

	// Rate limiter for public endpoints
	var publicLimiter gin.HandlerFunc
	if cfg.RateLimit > 0 {
		rl := middleware.NewRateLimiter(cfg.RateLimit, 1*time.Minute)
		publicLimiter = middleware.LimitRequests(rl)
	} else {
		publicLimiter = middleware.LimitRequests(nil)
	}

	// Auth route groups shared by all features.
	publicGroup := api.Group("", publicLimiter)
	optionalAuthGroup := api.Group("")
	optionalAuthGroup.Use(middleware.OptionalAuth(jwtSecret, db))
	authGroup := api.Group("")
	authGroup.Use(middleware.RequireAuth(jwtSecret, db))
	authGroup.Use(audit.MutationLogger(db))
	adminGroup := api.Group("")
	adminGroup.Use(middleware.RequireAuth(jwtSecret, db))
	adminGroup.Use(middleware.RequireAdmin())
	adminGroup.Use(audit.MutationLogger(db))

	// Config: public read is rate-limited; user config read & write require
	// auth; system config read & metadata require admin.
	sysconfig.RegisterRoutes(publicGroup, authGroup, adminGroup, db)

	// 业务配置管理面：GET 给登录用户读渲染元数据，PUT 只给管理员改值（键与类型不可改）。
	businessconfig.RegisterRoutes(authGroup, adminGroup, db)

	// Security questions: forgot-password flow is public (rate limited); managing
	// one's own questions requires auth.
	security.RegisterRoutes(publicGroup, authGroup, db)

	// File upload requires authentication; uploaded content is still readable by
	// URL so it can be embedded in public pages.
	authGroup.POST("/upload", upload.HandleUpload(cfg.UploadDir))
	appGroup.GET("/uploads/*filepath", upload.ServeUpload(cfg.UploadDir))

	user.RegisterRoutes(publicGroup, optionalAuthGroup, authGroup, adminGroup, db, cfg.FnOSApp, cfg.GatewayPrefix)
	// 首屏引导：公开配置、初始化状态与可选会话一次返回。旧的分立接口继续保留。
	optionalAuthGroup.GET("/bootstrap", user.HandleBootstrap(db, cfg.FnOSApp, strconv.Itoa(cfg.Port)))

	// Server-Sent Events stream for the default realtime broker. Apps push
	// live updates via realtime.Publish; browsers subscribe at /api/realtime.
	authGroup.GET("/realtime", realtime.Handler())

	// 空间域：建空间、成员管理（业务模块在各自路由上挂 space.SpaceScope）。
	space.RegisterRoutes(authGroup, db)
	// 当前空间（M2+）：/api/spaces/current 的读、切、清三件事。
	// 必须挂在 space.RegisterRoutes 之后——两组路由在 /spaces 下
	// 一个用静态段 current、一个用参数段 :spaceId，gin 1.7+ 支持这种同层混合；
	// 顺序本身不影响匹配，但换 gin 大版本时要回来验一次（有冒烟用例兜着）。
	space.RegisterCurrentSpaceRoutes(authGroup, db)
	// 家庭时间线（M2+）：默认只挂查询端点；是否落库由 sysconfig 的 timeline_enabled
	// 控制（默认关闭，存量应用零变化），事件镜像要应用把自己那条 bus 交给
	// timeline.Install(db, bus) 才生效——底座不自造 bus，避免与应用自己的总线分裂成两条。
	// 事件镜像：把底座默认事件总线（eventbus.Default，应用用 eventbus.Publish 就是它）
	// 上的领域事件镜像成时间线行。开关 timeline_enabled 默认关闭，所以这一步对
	// 存量应用是纯空转；Install 幂等，重复装配不会装出两份订阅。
	timeline.Install(db, eventbus.Default)
	timeline.RegisterRoutes(authGroup, db)

	// 全局搜索（M2+）：一个输入框搜遍全部启用模块。挂在自己的子组上并串
	// space.CurrentSpaceOptional —— 用「尽力解析」而不是 CurrentSpaceScope：
	// 后者在用户不属于任何空间时 404，会打掉不用空间语义的应用的搜索入口。
	// 解不出空间时搜索照旧可用，只是带空间语义的源返回空（失败关闭）。
	searchGroup := authGroup.Group("")
	searchGroup.Use(space.CurrentSpaceOptional(db))
	search.RegisterRoutes(searchGroup, db)

	// 通知中心：站内 + Webhook 渠道、偏好与重试任务（medcare 模式下沉）。
	notify.RegisterRoutes(authGroup, adminGroup, db)

	// 版本检查（升级提示条）：需要登录，检查失败优雅降级。
	update.RegisterRoutes(authGroup)

	// 赞赏支持计数：需要登录（前端入口仅对管理员显示）。
	stats.RegisterRoutes(authGroup, db)

	// 数据库备份管理：仅管理员。
	backup.RegisterRoutes(adminGroup, db, cfg.DataDir)

	// 应用自更新（检查 / 下载 fpk / 原子替换 / 原地重启）：仅管理员；
	// 定时自动应用只在飞牛形态生效。
	update.RegisterAdminRoutes(adminGroup, db, cfg.DataDir)

	// Admin operation log (browse + CSV export).
	audit.RegisterRoutes(adminGroup, db)

	// Admin upgrade history: every applied one-off data migration, newest first.
	adminGroup.GET("/upgrade-history", func(c *gin.Context) {
		records, err := database.ListUpgradeRecords(db)
		if err != nil {
			response.ErrorInternal(c, "读取升级历史失败")
			return
		}
		response.Success(c, records)
	})

	// 模块装配：导航元数据端点、管理员启停端点与禁用守卫读同一份内存快照
	// （设计 3.1）。守卫只挂在本批路由之后注册的模块路由上——框架自身端点
	// （/api/user、/api/configs、/api/backup 等）不受影响。
	apps.RegisterRoutes(publicGroup, authGroup, adminGroup, db)
	moduleGuard := apps.DisableGuard()
	publicGroup.Use(moduleGuard)
	authGroup.Use(moduleGuard)
	adminGroup.Use(moduleGuard)

	// Register apps from the registry (includes the qrcode example app).
	apps.SetupAll(publicGroup, db)
	apps.SetupProtectedAll(authGroup, adminGroup, db)

	if cfg.WebDir != "" {
		appGroup.Static("/assets", cfg.WebDir+"/assets")
		appGroup.StaticFile("/favicon.ico", cfg.WebDir+"/favicon.ico")
		appGroup.StaticFile("/favicon.svg", cfg.WebDir+"/favicon.svg")
		appGroup.StaticFile("/favicon-16.png", cfg.WebDir+"/favicon-16.png")
		appGroup.StaticFile("/favicon-32.png", cfg.WebDir+"/favicon-32.png")
		appGroup.StaticFile("/favicon-192.png", cfg.WebDir+"/favicon-192.png")
		appGroup.StaticFile("/favicon-512.png", cfg.WebDir+"/favicon-512.png")
		appGroup.StaticFile("/apple-touch-icon.png", cfg.WebDir+"/apple-touch-icon.png")
		appGroup.GET("/manifest.webmanifest", func(c *gin.Context) {
			c.Header("Content-Type", "application/manifest+json")
			c.File(cfg.WebDir + "/manifest.webmanifest")
		})
		// Gateway trampoline: the fnOS desktop entry lands on the gateway origin,
		// which intercepts the application's own Authorization credentials. This
		// page exchanges the gateway session for a one-time ticket and hands the
		// browser to the direct listener, injected here with the real service
		// port, so every later API call stays authenticated.
		// 双入口的直连侧不得暴露 /fnos-entry.html（2026-12-07 双入口口径）；
		// 单路由形态（普通部署与旧飞牛包）保持原样可访问。
		if !opts.FnOSDirectSide {
			appGroup.GET("/fnos-entry.html", func(c *gin.Context) {
				data, err := os.ReadFile(filepath.Join(cfg.WebDir, "fnos-entry.html"))
				if err != nil {
					c.String(http.StatusNotFound, "未找到飞牛登录跳板页")
					return
				}
				page := strings.ReplaceAll(string(data), "__APP_PORT__", strconv.Itoa(cfg.Port))
				c.Header("Cache-Control", "no-store")
				c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(page))
			})
		}
		r.NoRoute(func(c *gin.Context) {
			// 未知接口一律 404，绝不回落 SPA：前端 fetch 拿到 HTML 只会解析失败，
			// 网关侧还会把不存在的路径当成页面暴露（2026-12-07 双入口验收项）。
			if isAPIRequest(c) {
				response.ErrorNotFound(c, "接口不存在")
				return
			}
			if !cfg.FnOSApp || c.Request.URL.Path == strings.TrimSuffix(cfg.GatewayPrefix, "/") || strings.HasPrefix(c.Request.URL.Path, strings.TrimSuffix(cfg.GatewayPrefix, "/")+"/") {
				// 带扩展名的路径只可能对应静态资源：缺失必须 404，不能把 SPA 壳
				// 回给 JS/CSS 请求，让浏览器把 HTML 当脚本执行（存量应用升级白屏教训）。
				if path.Ext(c.Request.URL.Path) != "" {
					c.Status(http.StatusNotFound)
					return
				}
				// The SPA shell must never be cached: a stale bundle keeps talking
				// to the gateway after an upgrade and breaks fnOS login again.
				c.Header("Cache-Control", "no-store")
				if user.IsFnOSGatewayRequest(c.Request) {
					// 网关域标志由服务端注入（记忆 fnos-packaging 2026-09-17 的口径）：
					// 前端据此跳过 Authorization 头（网关会拦截应用自己的凭证），
					// 会话走 HttpOnly Cookie，并就地直接调用 /auth/fnos/*。
					data, err := os.ReadFile(cfg.WebDir + "/index.html")
					if err != nil {
						c.String(http.StatusNotFound, "未找到前端入口")
						return
					}
					flag := []byte("<script>window.__FNOS_GATEWAY__=true</script>")
					html := string(data)
					if idx := strings.Index(strings.ToLower(html), "<head>"); idx >= 0 {
						insert := idx + len("<head>")
						html = html[:insert] + string(flag) + html[insert:]
					} else {
						html = string(flag) + html
					}
					c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(html))
					return
				}
				c.File(cfg.WebDir + "/index.html")
				return
			}
			c.Status(http.StatusNotFound)
		})
	}

	return r
}
