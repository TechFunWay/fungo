// Package apps provides a registry for modular application components.
//
// Each app registers itself via init() and receives the API router group plus
// the database connection during server startup. Apps can additionally
// contribute GORM models to AutoMigrate, contribute one-off data migrations,
// and run teardown code on shutdown. This keeps the core server.go clean
// and lets each app manage its own routes, schema, and lifecycle.
//
// Usage:
//
//	func init() {
//	    apps.Register(apps.App{
//	        Name:        "myapp",
//	        DisplayName: "My App",
//	        Icon:        "sparkles",
//	        RoutePrefix: "/myapp",
//	        NavPosition: 100,
//	        Setup: func(api *gin.RouterGroup, db *gorm.DB) {
//	            api.GET("/myapp/hello", handleHello)
//	        },
//	    })
//	}
//
// All optional fields are zero-value safe; an app that only needs Setup is
// fine. The dispatcher skips nil callbacks.
//
// Wiring order (M2+): routes, migrations and shutdown hooks all follow the
// dependency order derived from App.Requires (registration order is the stable
// tiebreaker). Call Check() before wiring so a missing dependency or a cycle
// fails the boot instead of surfacing as a random 404 later.
package apps

import (
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// App describes a self-registering module that extends the base server.
// To contribute GORM models to automigrate, call database.RegisterModels
// from the same init(); to contribute one-off data migrations, append to
// database.Upgrades.
type App struct {
	Name        string
	DisplayName string                                  // sidebar label; falls back to Name when empty
	Icon        string                                  // sidebar icon (SVG name or emoji)
	RoutePrefix string                                  // URL prefix the app owns, e.g. "/qrcode"
	NavPosition int                                     // sidebar ordering; 0 means "off the bottom"
	Setup       func(api *gin.RouterGroup, db *gorm.DB) // route registration
	SetupAuth   func(api *gin.RouterGroup, db *gorm.DB) // authenticated route registration
	SetupAdmin  func(api *gin.RouterGroup, db *gorm.DB) // administrator-only route registration
	Migrate     func(db *gorm.DB) error                 // optional one-off data migration (runs after AutoMigrate)
	Shutdown    func()                                  // optional cleanup at process exit

	// --- M2+ 装配协议扩展（全部可选，零值安全，既有模块一行不用改）---

	// Requires 是本模块工作所依赖的其它模块 ID。装配顺序按依赖拓扑排序，
	// 依赖缺失或成环由 Check 在启动阶段报错；停用会沿依赖链传递（见 Unavailable）。
	Requires []string
	// Events 声明本模块发布/订阅的事件主题，让跨模块联动在装配期可见。
	Events []EventSpec
	// Jobs 声明本模块注册的定时任务，便于「为什么 03:35 会动我的数据」可查。
	Jobs []JobSpec
	// Summary 是一句话功能说明，给 GET /api/modules 与前端模块管理页用。
	Summary string
}

var registered []App

// RootFallback lets one app handle direct-listener paths outside the fnOS
// gateway prefix. This is useful for applications that reverse-proxy another
// absolute-path web UI. Set it during init; return true only after writing the
// response. Nil preserves the standard gateway redirect and SPA behavior.
var RootFallback func(w http.ResponseWriter, r *http.Request) bool

func Register(a App) {
	registered = append(registered, a)
}

// All returns a snapshot slice; callers cannot reorder or replace registered
// entries through the returned backing array.
func All() []App {
	return append([]App(nil), registered...)
}

// SetupAll wires every registered app's routes into the given group. Apps
// without a Setup callback are skipped, so partially registered apps remain
// valid during incremental migration.
func SetupAll(api *gin.RouterGroup, db *gorm.DB) {
	for _, a := range Ordered() {
		if a.Setup != nil {
			a.Setup(api, db)
		}
	}
}

// SetupProtectedAll wires authenticated and administrator-only app routes
// after the framework has attached the corresponding middleware. Keeping this
// separate preserves the original public Setup extension point while making
// authorization requirements explicit for modular apps.
func SetupProtectedAll(auth, admin *gin.RouterGroup, db *gorm.DB) {
	for _, a := range Ordered() {
		if a.SetupAuth != nil {
			a.SetupAuth(auth, db)
		}
		if a.SetupAdmin != nil {
			a.SetupAdmin(admin, db)
		}
	}
}

// MigrateAll invokes each app's optional Migrate callback (for one-off data
// migrations distinct from schema migration). Returns the first error; later
// apps are not run.
func MigrateAll(db *gorm.DB) error {
	for _, a := range Ordered() {
		if a.Migrate != nil {
			if err := a.Migrate(db); err != nil {
				return fmt.Errorf("模块 %q 的数据迁移失败: %w", a.Name, err)
			}
		}
	}
	return nil
}

// ShutdownAll invokes each app's optional Shutdown callback in reverse
// registration order so dependencies that registered later clean up first.
func ShutdownAll() {
	items := Ordered()
	for i := len(items) - 1; i >= 0; i-- {
		if items[i].Shutdown != nil {
			items[i].Shutdown()
		}
	}
}
