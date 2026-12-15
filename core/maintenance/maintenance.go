// Package maintenance 是维护模式开关：备份恢复、升级、批量迁移期间，
// 用中间件把业务请求挡在门外（503 + Retry-After），管理员与健康检查/登录仍可用。
//
// 开关落在 system_configs，不新增表：
//
//	maintenance.Enable(db, "数据恢复中，预计 5 分钟")
//	group.Use(maintenance.Middleware(db, maintenance.Options{}))
//	maintenance.Disable(db)
//
// 管理面（管理员）由可插拔件挂载：GET /api/maintenance、PUT /api/maintenance。
package maintenance

import (
	"net/http"
	"strings"

	"github.com/TechFunWay/fungo/core/codes"
	"github.com/TechFunWay/fungo/core/feature"
	"github.com/TechFunWay/fungo/core/response"
	"github.com/TechFunWay/fungo/core/sysconfig"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	// ModeKey 是维护模式开关的 sysconfig 键。
	ModeKey = "maintenance_mode"
	// MessageKey 是展示给用户的维护说明。
	MessageKey = "maintenance_message"
)

func init() {
	sysconfig.RegisterConfig(sysconfig.ConfigDef{
		Key: ModeKey, Scope: sysconfig.ScopeSystem, Type: sysconfig.TypeBool,
		Default: "false",
		Group:   "维护", Sort: 100, Label: "维护模式",
		Description: "开启后除管理员与健康检查/登录外，业务接口一律返回 503",
	})
	sysconfig.RegisterConfig(sysconfig.ConfigDef{
		Key: MessageKey, Scope: sysconfig.ScopeSystem, Type: sysconfig.TypeString,
		Group: "维护", Sort: 110, Label: "维护说明",
		Description: "维护模式下展示给用户的文案",
	})
	feature.Register(feature.Feature{
		ID:   "maintenance",
		Name: "维护模式",
		Mount: func(ctx *feature.Context) {
			RegisterAdminRoutes(ctx.Admin, ctx.DB)
		},
	})
}

// Enable 打开维护模式（message 为空时保留原说明）。
func Enable(db *gorm.DB, message string) error {
	if err := sysconfig.UpdateConfig(db, ModeKey, "true", 0); err != nil {
		return err
	}
	if strings.TrimSpace(message) != "" {
		return sysconfig.UpdateConfig(db, MessageKey, strings.TrimSpace(message), 0)
	}
	return nil
}

// Disable 关闭维护模式。
func Disable(db *gorm.DB) error {
	return sysconfig.UpdateConfig(db, ModeKey, "false", 0)
}

// Status 返回是否维护中与说明文案。
func Status(db *gorm.DB) (bool, string, error) {
	mode, err := sysconfig.GetConfig(db, ModeKey, 0)
	if err != nil {
		return false, "", err
	}
	message, _ := sysconfig.GetConfig(db, MessageKey, 0)
	enabled := mode == "true" || mode == "1"
	return enabled, message, nil
}

// Options 控制放行范围。
type Options struct {
	// AllowPrefixes 是维护期间仍可访问的路径前缀；留空用默认集合。
	AllowPrefixes []string
	// AllowAdmin 为真时管理员（role=admin）放行，默认 true。
	AllowAdmin *bool
}

var defaultAllowed = []string{
	"/api/health", "/api/version", "/api/auth", "/api/bootstrap",
	"/api/configs/public", "/api/maintenance",
}

// Middleware 返回维护模式中间件。开关关闭时零开销放行。
func Middleware(db *gorm.DB, opts Options) gin.HandlerFunc {
	allowAdmin := true
	if opts.AllowAdmin != nil {
		allowAdmin = *opts.AllowAdmin
	}
	prefixes := opts.AllowPrefixes
	if len(prefixes) == 0 {
		prefixes = defaultAllowed
	}
	return func(c *gin.Context) {
		enabled, message, err := Status(db)
		if err != nil || !enabled {
			c.Next()
			return
		}
		path := c.Request.URL.Path
		if pathAllowed(path, prefixes) {
			c.Next()
			return
		}
		if allowAdmin && c.GetString("role") == "admin" {
			c.Next()
			return
		}
		if strings.TrimSpace(message) == "" {
			message = "系统维护中，请稍后再试"
		}
		c.Header("Retry-After", "60")
		response.Error(c, http.StatusServiceUnavailable, codes.CodeServiceUnavailable, message)
		c.Abort()
	}
}

// pathAllowed 判断请求路径是否落在放行前缀里。必须按路径段边界匹配：
// 前缀 "/api/auth" 放行 /api/auth 与 /api/auth/...，但不能放行 /api/authz/...。
func pathAllowed(path string, prefixes []string) bool {
	for _, prefix := range prefixes {
		p := strings.TrimSpace(prefix)
		if p == "" {
			continue
		}
		if p == "/" {
			return true
		}
		p = strings.TrimRight(p, "/")
		if path == p || strings.HasPrefix(path, p+"/") {
			return true
		}
	}
	return false
}

// RegisterAdminRoutes 挂维护开关的管理接口。
func RegisterAdminRoutes(admin *gin.RouterGroup, db *gorm.DB) {
	admin.GET("/maintenance", func(c *gin.Context) {
		enabled, message, err := Status(db)
		if err != nil {
			response.ErrorInternal(c, "读取维护状态失败")
			return
		}
		response.Success(c, gin.H{"enabled": enabled, "message": message})
	})
	admin.PUT("/maintenance", func(c *gin.Context) {
		var req struct {
			Enabled *bool  `json:"enabled"`
			Message string `json:"message"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || req.Enabled == nil {
			response.ErrorBadRequest(c, "请求体不对：enabled 必填")
			return
		}
		var err error
		if *req.Enabled {
			err = Enable(db, req.Message)
		} else {
			err = Disable(db)
		}
		if err != nil {
			response.ErrorInternal(c, "保存维护状态失败")
			return
		}
		enabled, message, _ := Status(db)
		response.Success(c, gin.H{"enabled": enabled, "message": message})
	})
}
