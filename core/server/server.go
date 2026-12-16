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
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/TechFunWay/fungo/core/apps"
	"github.com/TechFunWay/fungo/core/audit"
	"github.com/TechFunWay/fungo/core/config"
	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/feature"
	"github.com/TechFunWay/fungo/core/logger"
	"github.com/TechFunWay/fungo/core/menu"
	"github.com/TechFunWay/fungo/core/middleware"
	"github.com/TechFunWay/fungo/core/model"
	"github.com/TechFunWay/fungo/core/realtime"
	"github.com/TechFunWay/fungo/core/response"
	"github.com/TechFunWay/fungo/core/scheduler"
	"github.com/TechFunWay/fungo/core/security"
	"github.com/TechFunWay/fungo/core/sysconfig"
	"github.com/TechFunWay/fungo/core/upload"
	"github.com/TechFunWay/fungo/core/user"
	"github.com/TechFunWay/fungo/core/version"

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

	if cfg.LogMode == "release" {
		gin.SetMode(gin.ReleaseMode)
	}

	if err := logger.Init(cfg.LogDir, cfg.LogRetentionDays, cfg.LogConsole); err != nil {
		fmt.Printf("Failed to init logger: %v\n", err)
		os.Exit(1)
	}
	defer logger.Close()

	// 打开数据库之前先把上次被强杀留下的换库现场归位：目标路径上此刻可能缺库，
	// 一旦先 OpenWith，SQLite 会在原路径新建空库并拿到连接；随后回滚把旧库
	// rename 回来，这条连接仍指向被替换掉的 inode，后续写入会落进已删除的文件。
	// -reset-admin-password 也必须走这一步，并且它的连接在返回前显式关闭。
	if err := runPreDatabaseStep(cfg, feature.RunBeforeDatabase, func() error {
		return resetAdminPassword(cfg)
	}); err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	if cfg.ResetAdminPassword {
		return
	}

	// 可插拔件（按需装配）：先校验注册表，再让各件登记自己的表；模块装配关系也在
	// 打开数据库/挂路由之前一次性校验，问题一次报全并直接终止启动。
	//
	// 为什么 core/server 不再直接 import 备份/时间线/搜索/通知：那样"按需"是假的——
	// 应用只要起服务就被拖着链接全部件（实测 34 件里 29 件进了最小示例，27MB）。
	// 现在装什么完全取决于应用 import 了哪些件；想要全家桶就空白导入 core/preset/standard。
	if err := checkAssembly(); err != nil {
		fmt.Println(err)
		os.Exit(1)
	}

	db, err := database.OpenWith(cfg.DBDriver, cfg.DBPath, cfg.DBDSN)
	if err != nil {
		fmt.Printf("Failed to connect database: %v\n", err)
		os.Exit(1)
	}
	defer database.CloseDB(db)

	feature.RunModels()

	// 结构变更前的准备（目前是用备件事件钩子抢在改表之前拍快照）。
	// 这里失败会直接终止启动：无回滚地改表比服务起不来危险得多。
	if err := feature.RunBeforeMigrate(&feature.Context{DB: db, DataDir: cfg.DataDir,
		DisableStats: cfg.DisableStats, DeviceType: cfg.DeviceType}); err != nil {
		fmt.Printf("Failed to prepare before migration: %v\n", err)
		os.Exit(1)
	}

	if err := database.AutoMigrate(db); err != nil {
		fmt.Printf("Failed to migrate database: %v\n", err)
		os.Exit(1)
	}
	// 各件的迁移后准备：播种业务配置、回灌权限模板、登记数据包提示表、
	// 收尾上一次被中断的数据包恢复。顺序按件的 Needs 拓扑序，失败即终止启动。
	if err := feature.RunAfterMigrate(&feature.Context{DB: db, DataDir: cfg.DataDir, DisableStats: cfg.DisableStats, DeviceType: cfg.DeviceType}); err != nil {
		fmt.Printf("Failed to prepare features: %v\n", err)
		os.Exit(1)
	}

	if err := database.RunUpgrades(db, version.Version, database.Upgrades); err != nil {
		fmt.Printf("Failed to run upgrades: %v\n", err)
		os.Exit(1)
	}

	if err := apps.MigrateAll(db); err != nil {
		fmt.Printf("Failed to run app migrations: %v\n", err)
		os.Exit(1)
	}

	// 超级管理员唯一：老库里可能有多名管理员，所有升级跑完后归一为一名
	// （只记日志，不阻断启动）。
	if err := user.NormalizeSuperAdmin(db); err != nil {
		logger.Warn("归一超级管理员失败（继续启动）: %v", err)
	}
	// 登录失败计数的定期清理；必须在 scheduler.Start 之前注册。
	user.RegisterLoginCleanupJob(db)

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

	// 各件的启动期动作（时间线镜像与清理任务、匿名统计心跳等）。
	// 必须排在 scheduler.Start() 之前：定时任务只有在调度器起来之前注册才算挂上。
	featureCtx := &feature.Context{DB: db, DataDir: cfg.DataDir, DisableStats: cfg.DisableStats, DeviceType: cfg.DeviceType}
	feature.RunStart(featureCtx)
	defer feature.RunShutdown(featureCtx)

	// Start background jobs registered by the framework or apps.
	sched := scheduler.Start()
	// defer 是 LIFO：sched.Stop 先于 feature.RunShutdown 与 database.CloseDB 执行，
	// 且 Stop 会等待正在执行的任务退出，避免任务在已关闭的数据库上继续写入。
	defer sched.Stop()

	logger.Info("========================================")
	logger.Info("  %s %s", version.AppName, version.Version)
	logger.Info("========================================")
	logger.Info("  Listen:      %s", listenSummary(cfg.Host, cfg.Port))
	logger.Info("  Data Dir:    %s", cfg.DataDir)
	logger.Info("  Database:    %s（驱动 %s）", databaseLabel(cfg), cfg.DBDriver)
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

// appsCheck 是模块装配校验的注入点，便于单测覆盖启动校验失败路径。
var appsCheck = apps.Check

// checkAssembly 校验可插拔件与模块的装配关系；任何问题都必须在建表、挂路由前终止启动。
func checkAssembly() error {
	if err := feature.Check(); err != nil {
		return fmt.Errorf("Failed to validate features: %w", err)
	}
	if err := appsCheck(); err != nil {
		return fmt.Errorf("Failed to validate modules: %w", err)
	}
	return nil
}

// runPreDatabaseStep 在打开数据库之前执行需要磁盘现场的准备工作：先归位上次被强杀
// 留下的换库现场，再按需执行重置管理员密码（它的实现同样必须在本步之后才开库）。
func runPreDatabaseStep(cfg config.Config, before func(*feature.Context) error, reset func() error) error {
	if err := before(&feature.Context{DataDir: cfg.DataDir,
		DisableStats: cfg.DisableStats, DeviceType: cfg.DeviceType}); err != nil {
		return fmt.Errorf("Failed to recover before opening database: %w", err)
	}
	if cfg.ResetAdminPassword {
		return reset()
	}
	return nil
}

// resetAdminPassword 打开数据库、重置管理员密码，并在返回前显式关闭连接。
func resetAdminPassword(cfg config.Config) error {
	return resetAdminPasswordWith(func() (*gorm.DB, error) {
		return database.OpenWith(cfg.DBDriver, cfg.DBPath, cfg.DBDSN)
	})
}

func resetAdminPasswordWith(open func() (*gorm.DB, error)) error {
	db, err := open()
	if err != nil {
		return fmt.Errorf("Failed to connect database: %w", err)
	}
	defer database.CloseDB(db)
	if err := user.ResetAdminPassword(db); err != nil {
		return fmt.Errorf("Failed to reset admin password: %w", err)
	}
	return nil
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

// ListenAddress 把「监听地址 + 端口」拼成单个展示用地址（历史兼容）。
// 实际绑定已经由 tcpListenTargets 决定：默认（空 / *）绑多个本机回环 + 局域网 IPv4 地址，
// 0.0.0.0 是原双栈全部地址（含 IPv6）的开关，127.0.0.1 只允许本机。
// 不要拿这个函数的结果反推 listen() 实际绑在哪。
func ListenAddress(host string, port int) string {
	h := strings.TrimSpace(host)
	if h == "" || h == "0.0.0.0" || h == "::" || h == "*" {
		return fmt.Sprintf(":%d", port)
	}
	return net.JoinHostPort(h, strconv.Itoa(port))
}

// defaultTCPListenHosts 返回默认直连端口允许监听的 IPv4 地址：本机回环
// 127.0.0.1 + 各网卡上的局域网 IPv4（RFC1918 私有地址、链路本地地址、
// 100.64.0.0/10 运营商级共享地址）。
//
// 飞牛应用中心审核指出：net.Listen("tcp", ":端口") 在 Linux 上会绑到 IPv6
// 全地址 [::]:端口（双栈），设备带公网 IPv6 时端口直接暴露。所以默认不用
// 通配地址、也不监听任何 IPv6 地址，只绑上述具体地址。
func defaultTCPListenHosts() []string {
	hosts := []string{"127.0.0.1"}
	seen := map[string]bool{"127.0.0.1": true}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return hosts
	}
	for _, a := range addrs {
		ipnet, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip4 := ipnet.IP.To4()
		if ip4 == nil || !isLANIPv4(ip4) {
			continue
		}
		s := ip4.String()
		if seen[s] {
			continue
		}
		seen[s] = true
		hosts = append(hosts, s)
	}
	sort.Strings(hosts[1:])
	return hosts
}

// isLANIPv4 判断一个 IPv4 地址是否属于对局域网可见的范围：回环、私有地址、
// 链路本地地址与 100.64.0.0/10（运营商级 NAT 共享地址）。公网 IPv4 不算，
// 避免把直连端口暴露到公网地址上。
func isLANIPv4(ip net.IP) bool {
	ip4 := ip.To4()
	if ip4 == nil {
		return false
	}
	if ip4.IsLoopback() || ip4.IsPrivate() || ip4.IsLinkLocalUnicast() {
		return true
	}
	return ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127
}

type tcpListenTarget struct {
	network string
	addr    string
}

// normalizeHost 去掉方括号，兼容 "[::]" 这种 IPv6 写法。
func normalizeHost(host string) string {
	h := strings.TrimSpace(host)
	if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		h = h[1 : len(h)-1]
	}
	return h
}

// tcpListenTargets 返回直连端口本次要绑定的 network/addr 列表。
//
//   - 空值 / *（默认）：只绑 127.0.0.1 与各网卡局域网 IPv4（tcp4），
//     不监听 IPv6 全地址；这是飞牛应用中心审核要求的默认口径。
//   - 0.0.0.0：全部地址开关。按原口径 net.Listen("tcp", "0.0.0.0:端口") 绑定，
//     Go 在 Linux 上是 [::]:端口 IPv6 双栈监听（IPv4 也能连），公网 IPv6 可达。
//     用户口径是「IPv6 用 0.0.0.0，不用 ::」。
//   - ::：仅保留兼容，不再推荐；建议统一用 0.0.0.0 表达全部地址。
//   - 其它 IP / localhost：按该地址绑定。
func tcpListenTargets(host string, port int) []tcpListenTarget {
	h := normalizeHost(host)
	p := strconv.Itoa(port)
	switch h {
	case "", "*":
		hosts := defaultTCPListenHosts()
		targets := make([]tcpListenTarget, 0, len(hosts))
		for _, ip := range hosts {
			targets = append(targets, tcpListenTarget{network: "tcp4", addr: net.JoinHostPort(ip, p)})
		}
		return targets
	case "0.0.0.0":
		return []tcpListenTarget{{network: "tcp", addr: net.JoinHostPort("0.0.0.0", p)}}
	case "::":
		return []tcpListenTarget{{network: "tcp6", addr: net.JoinHostPort("::", p)}}
	}
	return []tcpListenTarget{{network: "tcp", addr: net.JoinHostPort(h, p)}}
}

// listenSummary 是启动日志里的监听地址清单，与 tcpListenTargets 同一口径。
func listenSummary(host string, port int) string {
	targets := tcpListenTargets(host, port)
	addrs := make([]string, 0, len(targets))
	for _, t := range targets {
		addrs = append(addrs, t.addr)
	}
	return strings.Join(addrs, ", ")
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

// databaseLabel 给启动日志一个能看懂的库位置：服务型库只显示 DSN 的脱敏摘要，
// 绝不能把带口令的整串打进日志（日志会落盘、会进数据包、可能被截图发到群里）。
func databaseLabel(cfg config.Config) string {
	if cfg.DBDSN == "" {
		return cfg.DBPath
	}
	return "外部连接串（已隐去）"
}

func listen(cfg config.Config) ([]listenerBinding, error) {
	targets := tcpListenTargets(cfg.Host, cfg.Port)
	listeners := make([]listenerBinding, 0, len(targets)+1)
	closeListeners := func() {
		for _, l := range listeners {
			l.Listener.Close()
		}
	}
	for _, t := range targets {
		l, err := net.Listen(t.network, t.addr)
		if err != nil {
			closeListeners()
			return nil, err
		}
		listeners = append(listeners, listenerBinding{Listener: l})
	}
	if !cfg.FnOSApp {
		return listeners, nil
	}
	if cfg.GatewaySocket == "" {
		closeListeners()
		return nil, fmt.Errorf("-fnos-app requires -gateway-socket")
	}
	if !strings.HasPrefix(cfg.GatewayPrefix, "/app/") {
		closeListeners()
		return nil, fmt.Errorf("-gateway-prefix must begin with /app/")
	}
	if err := os.MkdirAll(filepath.Dir(cfg.GatewaySocket), 0755); err != nil {
		closeListeners()
		return nil, fmt.Errorf("create gateway socket directory: %w", err)
	}
	if err := removeGatewaySocket(cfg.GatewaySocket); err != nil {
		closeListeners()
		return nil, fmt.Errorf("remove stale gateway socket: %w", err)
	}
	listener, err := net.Listen("unix", cfg.GatewaySocket)
	if err != nil {
		closeListeners()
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
	r.Use(middleware.SecurityHeaders())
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
	// 菜单树：按当前用户能力、模块可用性与隐藏配置过滤，应用前端不再写死导航。
	menu.RegisterRoutes(authGroup, db)
	// Security questions: forgot-password flow is public (rate limited); managing
	// one's own questions requires auth.
	security.RegisterRoutes(publicGroup, authGroup, db)

	// File upload requires authentication; uploaded content is still readable by
	// URL so it can be embedded in public pages.
	authGroup.POST("/upload", upload.HandleFileUpload(cfg.UploadDir, upload.OptionsFor(cfg.UploadProfile, cfg.UploadMaxMB)))
	appGroup.GET("/uploads/*filepath", upload.ServeUpload(cfg.UploadDir))

	user.RegisterRoutes(publicGroup, optionalAuthGroup, authGroup, adminGroup, db, cfg.FnOSApp, cfg.GatewayPrefix)
	// 首屏引导：公开配置、初始化状态与可选会话一次返回。旧的分立接口继续保留。
	optionalAuthGroup.GET("/bootstrap", user.HandleBootstrap(db, cfg.FnOSApp, strconv.Itoa(cfg.Port)))

	// Server-Sent Events stream for the default realtime broker. Apps push
	// live updates via realtime.Publish; browsers subscribe at /api/realtime.
	authGroup.GET("/realtime", realtime.Handler())

	// 可插拔件的路由面：空间域 / 业务配置 / 家庭时间线 / 全局搜索 / 通知 / 备份 / 自更新 / 统计。
	// 装哪些件取决于应用 import 了什么（空白导入即启用，全家桶见 core/preset/standard）——
	// core/server 自己一件都不认识，所以"只想要备份的应用不会背上时间线"这件事是硬的。
	feature.RunMount(&feature.Context{
		DisableStats: cfg.DisableStats,
		DeviceType:   cfg.DeviceType,
		DB:           db,
		DataDir:      cfg.DataDir,
		Public:       publicGroup,
		OptionalAuth: optionalAuthGroup,
		Auth:         authGroup,
		Admin:        adminGroup,
	})

	// 装配清单：登记了哪些可插拔件、这次装了什么、没装的为什么（直接关掉 / 被依赖连带）。
	// 排查「路由怎么没了」先看这里，不要去猜 import。
	adminGroup.GET("/features", func(c *gin.Context) {
		response.Success(c, feature.Statuses())
	})

	// 表元数据诊断（/api/tables，仅管理员——adminGroup 本身不带 /admin 前缀，与 backups 同层）：
	// 这张表归哪个件、数据包缺了拦不拦恢复、一句人话说明。排查「这条数据落哪张表 /
	// 这个包为什么恢复不了 / dbmigrate 该搬哪些表」先看这里。
	adminGroup.GET("/tables", func(c *gin.Context) {
		response.Success(c, model.All())
	})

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
