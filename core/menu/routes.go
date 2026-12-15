// routes.go：GET /api/menus —— 当前用户可见的菜单树。
//
// 过滤条件全部在这里收口：能力（authz.Effective）、模块可用性（apps.Unavailable）、
// 管理员隐藏（sysconfig 的 menu_hidden）。应用前端不再自己拼导航。
package menu

import (
	"strings"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/TechFunWay/fungo/core/apps"
	"github.com/TechFunWay/fungo/core/authz"
	"github.com/TechFunWay/fungo/core/logger"
	"github.com/TechFunWay/fungo/core/response"
	"github.com/TechFunWay/fungo/core/sysconfig"
)

// HiddenKey 是「隐藏菜单」的系统配置键：逗号分隔的菜单 ID，对所有用户生效。
const HiddenKey = "menu_hidden"

func init() {
	sysconfig.RegisterConfig(sysconfig.ConfigDef{
		Key: HiddenKey, Scope: sysconfig.ScopeSystem, Type: sysconfig.TypeString,
		Default: "", Group: "菜单", Sort: 150, Label: "隐藏菜单",
		Description: "逗号分隔的菜单 ID；列在这里的菜单对所有用户都不显示（导航与权限无关，权限在授权页勾）",
	})
}

// RegisterRoutes 把菜单接口挂到已登录组。启动时先把注册问题打出来：
// 父子关系或能力键写错只影响该节点，不能因为这棵树让服务起不来。
func RegisterRoutes(auth *gin.RouterGroup, db *gorm.DB) {
	if auth == nil {
		return
	}
	if err := Validate(authz.Default()); err != nil {
		logger.Warn("menu: 菜单注册有问题：%v", err)
	}
	auth.GET("/menus", handleList(db))
}

func handleList(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		matrix := authz.Default()
		opts := BuildOptions{FilterByCaps: matrix != nil}
		if matrix != nil {
			opts.Caps = resolveCaps(c, matrix)
		}
		opts.Hidden = hiddenMenus(db)
		opts.ModuleAvailable = func(module string) bool { return !apps.Unavailable(module) }
		response.Success(c, gin.H{"items": Build(opts)})
	}
}

// resolveCaps 解析当前用户在菜单上的有效能力。
//
// 优先使用上游权限中间件写入的 authz 上下文（CtxCaps 或 CtxRole/CtxPerms）；
// 标准 server 的 /api/menus 只挂了 RequireAuth，它只写常规的 "role" 键而不写
// authz 上下文，此时按用户全局角色回退到矩阵的角色默认/超管全量能力，避免
// 带 Cap 的菜单因为拿不到能力而被全部隐藏。
func resolveCaps(c *gin.Context, matrix *authz.Matrix) []string {
	if authz.HasCaps(c) || c.GetString(authz.CtxRole) != "" {
		return matrix.Effective(c)
	}
	role := c.GetString("role")
	if role == "admin" || matrix.IsSuperRole(role) {
		return matrix.Keys()
	}
	return matrix.DefaultFor(role)
}

// hiddenMenus 读系统配置里的隐藏名单；没配置过或读失败都按「不隐藏」处理，
// 导航少一项比整页打不开更难排查，所以这里绝不因为配置读失败把菜单藏起来。
func hiddenMenus(db *gorm.DB) map[string]bool {
	hidden := map[string]bool{}
	if db == nil {
		return hidden
	}
	raw, err := sysconfig.GetConfig(db, HiddenKey, 0)
	if err != nil {
		return hidden
	}
	for _, item := range strings.Split(raw, ",") {
		if id := strings.TrimSpace(item); id != "" {
			hidden[id] = true
		}
	}
	return hidden
}
