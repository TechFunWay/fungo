// scope.go 提供两层守卫的第一层：SpaceScope。
// 顺序约定（设计 3.7）：SpaceScope 先行——解析空间、判定成员身份、写入
// authz 上下文；authz.Require 后行——对成员判能力格。
// 非成员统一 404（不暴露资源存在性），这是 kitdemo 之前没有真实用例的
// 「404 边界」口径（authz.Require 注释的既有约定）。
package space

import (
	"strconv"

	"github.com/TechFunWay/appforge/core/authz"
	"github.com/TechFunWay/appforge/core/response"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// CtxSpaceID 是 SpaceScope 写入上下文的空间 ID 键。
const CtxSpaceID = "spaceID"

// spaceParam 是路由参数名（:spaceId）。与 CtxSpaceID 区分：前者是路由输入，
// 后者是解析结果。
const spaceParam = "spaceId"

// SpaceScope 返回空间上下文中间件：
//   - 全局 admin 自动是所有空间的 owner（2026-11-29 用户定，沿用 kitdemo 语义；
//     开源多租户部署下此语义相当于权限后门，M2 开源发布前复评）；
//   - 普通成员查 space_members（left_at IS NULL）；
//   - 非成员（或空间不存在、参数非法）统一 404。
func SpaceScope(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		raw := c.Param(spaceParam)
		id, err := strconv.ParseUint(raw, 10, 64)
		if err != nil || id == 0 {
			response.ErrorNotFound(c, "空间不存在")
			c.Abort()
			return
		}
		spaceID := uint(id)

		// 全局 admin（底座超管角色）自动成为本空间的 admin。
		if c.GetString("role") == "admin" {
			authz.Put(c, RoleAdmin, "")
			c.Set(CtxSpaceID, spaceID)
			c.Next()
			return
		}

		var member SpaceMember
		if err := db.Where("space_id = ? AND user_id = ? AND left_at IS NULL",
			spaceID, c.GetUint("userID")).First(&member).Error; err != nil {
			response.ErrorNotFound(c, "空间不存在")
			c.Abort()
			return
		}
		authz.Put(c, member.Role, member.Permissions)
		c.Set(CtxSpaceID, member.SpaceID)
		c.Next()
	}
}

// SpaceID 从上下文取当前空间 ID（SpaceScope 之后的路由可用）。
func SpaceID(c *gin.Context) uint {
	if v, ok := c.Get(CtxSpaceID); ok {
		if id, ok := v.(uint); ok {
			return id
		}
	}
	return 0
}

// RequireSpaceRole 要求当前成员（或全局 admin，SpaceScope 已把它提升为
// 空间 admin）角色在给定名单里。这是空间管理面（改角色、邀请、移除）的
// 粗粒度守卫；业务能力格仍用 authz.Require。没有 SpaceScope 上下文时
// 拒绝（失败关闭）。
func RequireSpaceRole(roles ...string) gin.HandlerFunc {
	allowed := map[string]bool{}
	for _, r := range roles {
		allowed[r] = true
	}
	return func(c *gin.Context) {
		if allowed[c.GetString(authz.CtxRole)] {
			c.Next()
			return
		}
		response.ErrorForbidden(c, AdminRequiredMessage)
		c.Abort()
	}
}
