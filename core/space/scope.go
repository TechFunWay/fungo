// scope.go 提供两层守卫的第一层：OrgScope / SpaceScope。
// 顺序约定（设计 3.7）：组织作用域先行——解析组织、判定成员身份、算出有效
// 权限并写入 authz 上下文；authz.Require 后行——对成员判能力格。
// 非成员统一 404（不暴露资源存在性）。
//
// 组织模式（2026-12-13）下有效权限按「用户覆盖 > 岗位 > 部门（含继承）>
// 组织默认」解析，再与组织权限取交集。解析结果通过 authz.PutCaps 写入上下文，
// 下游 authz.Require 直接按这份能力判定，不会再被角色默认或应用的 SuperRoles
// （常见是 "admin"）放大。
package space

import (
	"errors"
	"strconv"

	"github.com/TechFunWay/fungo/core/authz"
	"github.com/TechFunWay/fungo/core/response"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// CtxSpaceID 是作用域中间件写入上下文的空间 ID 键。
const CtxSpaceID = "spaceID"

// CtxOrgRole 是组织角色键（admin / manager / member / restricted）。
// 与 authz.CtxRole 分开：后者在组织模式下固定写 "org" 用于能力判定。
const CtxOrgRole = "orgRole"

// CtxOrgEffective 是解析出的有效权限对象，供 handler 直接返回。
const CtxOrgEffective = "orgEffective"

// spaceParam 是路由参数名（:spaceId）。与 CtxSpaceID 区分：前者是路由输入，
// 后者是解析结果。
const spaceParam = "spaceId"

// OrgScope 是组织模式下的标准守卫：解析组织、成员身份与有效权限。
// 行为与 SpaceScope 一致，名字更贴合组织语义；应用可任选其一挂载。
func OrgScope(db *gorm.DB) gin.HandlerFunc { return SpaceScope(db) }

// SpaceScope 返回空间/组织上下文中间件：
//   - 配置了权限矩阵时，按组织模式解析有效权限并写入 authz 上下文；
//   - 未配置矩阵时退回旧行为（角色默认 + 成员 permissions 原串）；
//   - 超级管理员可跨组织访问（不受组织上限约束），其余非成员统一 404。
func SpaceScope(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		raw := c.Param(spaceParam)
		id, err := strconv.ParseUint(raw, 10, 64)
		if err != nil || id == 0 {
			response.ErrorNotFound(c, "空间不存在")
			c.Abort()
			return
		}
		if err := applyOrgScope(c, db, uint(id)); err != nil {
			writeOrgScopeError(c, err)
			c.Abort()
			return
		}
		c.Next()
	}
}

// applyOrgScope 解析并写入组织上下文；失败返回领域错误，由调用方决定 404/403。
func applyOrgScope(c *gin.Context, db *gorm.DB, spaceID uint) error {
	userID := c.GetUint("userID")
	if userID == 0 {
		return ErrNotMember
	}
	m := Matrix()
	if m == nil {
		// 没配置矩阵的应用继续按旧的「角色 + 原串」语义工作。
		if c.GetString("role") == "admin" {
			authz.Put(c, RoleAdmin, "")
			c.Set(CtxOrgRole, RoleAdmin)
			c.Set(CtxSpaceID, spaceID)
			return nil
		}
		var member SpaceMember
		if err := db.Where("space_id = ? AND user_id = ? AND left_at IS NULL", spaceID, userID).First(&member).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrNotMember
			}
			return err
		}
		authz.Put(c, member.Role, member.Permissions)
		c.Set(CtxOrgRole, member.Role)
		c.Set(CtxSpaceID, member.SpaceID)
		return nil
	}
	eff, err := ResolveOrgCaps(db, spaceID, userID, c.GetString("role"), c.GetString("role") == "admin")
	if err != nil {
		return err
	}
	authz.PutCaps(c, eff.Caps)
	c.Set(CtxOrgRole, eff.Role)
	c.Set(CtxOrgEffective, eff)
	c.Set(CtxSpaceID, spaceID)
	return nil
}

// writeOrgScopeError 把作用域解析失败映射成对外响应：越权、不存在、非法 ID
// 一律 404 同一句文案；未配置矩阵等内部问题回 500。
func writeOrgScopeError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ErrNotMember), errors.Is(err, ErrSpaceNotFound):
		response.ErrorNotFound(c, "空间不存在")
	case errors.Is(err, ErrOrgNotConfigured):
		response.Error(c, 503, response.CodeServiceUnavailable, err.Error())
	case errors.Is(err, ErrDepartmentCycle), errors.Is(err, ErrDepartmentNotFound), errors.Is(err, ErrPositionNotFound):
		response.ErrorInternal(c, "组织权限配置异常，请联系管理员")
	default:
		response.ErrorInternal(c, "读取组织权限失败")
	}
}

// SpaceID 从上下文取当前空间 ID（SpaceScope / OrgScope 之后的路由可用）。
func SpaceID(c *gin.Context) uint {
	if v, ok := c.Get(CtxSpaceID); ok {
		if id, ok := v.(uint); ok {
			return id
		}
	}
	return 0
}

// EffectiveFromContext 取解析出的有效权限对象。
func EffectiveFromContext(c *gin.Context) (OrgEffective, bool) {
	value, ok := c.Get(CtxOrgEffective)
	if !ok {
		return OrgEffective{}, false
	}
	eff, ok := value.(OrgEffective)
	return eff, ok
}

// RoleFromContext 返回组织角色（admin / manager / member / restricted）。
// 组织模式下 authz.CtxRole 固定是 "org"，业务判断角色请用本函数。
func RoleFromContext(c *gin.Context) string { return c.GetString(CtxOrgRole) }

// RequireSpaceRole 要求当前成员角色在给定名单里。这是组织管理面的粗粒度守卫；
// 业务能力格仍用 authz.Require。没有作用域上下文时拒绝（失败关闭）。
func RequireSpaceRole(roles ...string) gin.HandlerFunc {
	allowed := map[string]bool{}
	for _, r := range roles {
		allowed[r] = true
	}
	return func(c *gin.Context) {
		role := c.GetString(CtxOrgRole)
		if role == "" {
			// 兼容旧代码直接 authz.Put 的路径。
			role = c.GetString(authz.CtxRole)
		}
		if allowed[role] {
			c.Next()
			return
		}
		response.ErrorForbidden(c, AdminRequiredMessage)
		c.Abort()
	}
}

// RequireOrgAdmin 只允许组织管理员（超级管理员在作用域里同样是 admin）。
func RequireOrgAdmin() gin.HandlerFunc { return RequireSpaceRole(RoleAdmin) }

// RequireOrgManager 允许组织管理员与管理者，用于成员/部门的日常管理。
func RequireOrgManager() gin.HandlerFunc {
	return RequireSpaceRole(RoleAdmin, RoleManager)
}
