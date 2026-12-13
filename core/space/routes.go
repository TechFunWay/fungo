// routes.go 是空间域的 HTTP 面：建空间、我的空间、成员管理。
// 业务模块不经过这里——它们在自己路由上挂 SpaceScope（见 scope.go）。
package space

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/logger"
	"github.com/TechFunWay/fungo/core/response"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// RegisterRoutes 把空间管理路由挂到认证组。路由形状（问答定稿）：
// 资源一律挂在 /spaces 前缀下，成员操作走 /spaces/:spaceId/members。
func RegisterRoutes(auth *gin.RouterGroup, db *gorm.DB) {
	auth.POST("/spaces", handleCreate(db, TypeFamily))
	auth.GET("/spaces", handleListMine(db))
	auth.GET("/spaces/:spaceId/me", SpaceScope(db), handleMyRole(db))
	auth.GET("/spaces/:spaceId/members", SpaceScope(db), handleMembers(db))
	auth.POST("/spaces/:spaceId/members", SpaceScope(db), RequireSpaceRole(RoleAdmin), handleInvite(db))
	auth.PATCH("/spaces/:spaceId/members/:memberId", SpaceScope(db), RequireSpaceRole(RoleAdmin), handleUpdateMember(db))
	auth.DELETE("/spaces/:spaceId/members/:memberId", SpaceScope(db), RequireSpaceRole(RoleAdmin), handleRemoveMember(db))
}

type createSpaceRequest struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

func handleCreate(db *gorm.DB, defaultType string) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req createSpaceRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			response.ErrorBadRequest(c, "请求体不对")
			return
		}
		if req.Type == "" {
			req.Type = defaultType
		}
		space, err := CreateSpace(db, c.GetUint("userID"), req.Name, req.Type)
		if err != nil {
			mapSpaceError(c, err)
			return
		}
		response.Success(c, space)
	}
}

func handleListMine(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		spaces, err := ListSpacesForUser(db, c.GetUint("userID"))
		if err != nil {
			response.ErrorInternal(c, "读取空间列表失败")
			return
		}
		response.Success(c, spaces)
	}
}

type inviteRequest struct {
	UserID       uint   `json:"user_id"`
	Username     string `json:"username"`
	Role         string `json:"role"`
	DepartmentID uint   `json:"department_id"`
	PositionID   uint   `json:"position_id"`
}

func handleInvite(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req inviteRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			response.ErrorBadRequest(c, "请求体不对")
			return
		}
		if req.Role == "" {
			req.Role = RoleMember
		}
		// 管理者只能拉普通成员：不能借邀请接口造出第二个管理者或管理员。
		if c.GetString(CtxOrgRole) == RoleManager && (req.Role == RoleAdmin || req.Role == RoleManager) {
			response.ErrorForbidden(c, "管理者只能邀请普通成员")
			return
		}
		userID := req.UserID
		if userID == 0 {
			if req.Username == "" {
				response.ErrorBadRequest(c, "请提供 user_id 或 username")
				return
			}
			var user database.User
			// 登录名按底座口径规范化后再查（database.NormalizeUsername）：存的是小写，
			// 管理员按原样输入大写也应命中，MySQL 上侥幸能过、PostgreSQL 会查不到人。
			if err := db.Where(map[string]interface{}{"username": database.NormalizeUsername(req.Username)}).First(&user).Error; err != nil {
				response.ErrorNotFound(c, "账号不存在，先到成员管理里建号再邀请")
				return
			}
			userID = user.ID
		}
		// 先校验部门/岗位归属，避免成员已加进去、归属却被拒的半成功状态。
		if req.DepartmentID != 0 {
			if err := ensureDepartment(db, SpaceID(c), req.DepartmentID); err != nil {
				mapSpaceError(c, err)
				return
			}
		}
		if req.PositionID != 0 {
			if err := ensurePosition(db, SpaceID(c), req.PositionID); err != nil {
				mapSpaceError(c, err)
				return
			}
		}
		member, err := AddMember(db, SpaceID(c), userID, req.Role)
		if err != nil {
			mapSpaceError(c, err)
			return
		}
		if req.DepartmentID != 0 || req.PositionID != 0 {
			patch := MemberPatch{}
			if req.DepartmentID != 0 {
				patch.DepartmentID = &req.DepartmentID
			}
			if req.PositionID != 0 {
				patch.PositionID = &req.PositionID
			}
			if member, err = UpdateMember(db, SpaceID(c), member.ID, patch); err != nil {
				mapSpaceError(c, err)
				return
			}
		}
		logger.Info("space: 用户 #%d 邀请成员 #%d 加入组织 #%d（角色 %s）", c.GetUint("userID"), member.UserID, SpaceID(c), member.Role)
		response.Success(c, member)
	}
}

type memberPatchRequest struct {
	Role         *string   `json:"role"`
	DepartmentID *uint     `json:"department_id"`
	PositionID   *uint     `json:"position_id"`
	Permissions  *string   `json:"permissions"`
	Nickname     *string   `json:"nickname"`
	AvatarPath   *string   `json:"avatar_path"`
	Birthday     *timeOnly `json:"birthday"`
	Phone        *string   `json:"phone"`
}

// timeOnly 接受 "2006-01-02" 形式的生日。
type timeOnly struct{ time.Time }

func (t *timeOnly) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	parsed, err := time.ParseInLocation("2006-01-02", s, time.Local)
	if err != nil {
		return err
	}
	t.Time = parsed
	return nil
}

func handleUpdateMember(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		memberID, err := parseUintParam(c, "memberId")
		if err != nil {
			response.ErrorBadRequest(c, "成员 ID 不对")
			return
		}
		var req memberPatchRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			response.ErrorBadRequest(c, "请求体不对")
			return
		}
		// 管理者的权限止于普通成员：不能改管理员、不能把别人提成管理者/管理员，
		// 也不能改「成员单独权限」（那是组织管理员的授权面）。
		if c.GetString(CtxOrgRole) == RoleManager {
			if req.Role != nil && (*req.Role == RoleAdmin || *req.Role == RoleManager) {
				response.ErrorForbidden(c, "管理者不能变更成员角色")
				return
			}
			if req.Permissions != nil {
				response.ErrorForbidden(c, "管理者不能修改成员单独权限")
				return
			}
			var target SpaceMember
			if err := db.Where("id = ? AND space_id = ?", memberID, SpaceID(c)).First(&target).Error; err == nil && target.Role == RoleAdmin {
				response.ErrorForbidden(c, "管理者不能修改组织管理员")
				return
			}
		}
		patch := MemberPatch{Role: req.Role, DepartmentID: req.DepartmentID, PositionID: req.PositionID,
			Permissions: req.Permissions, Nickname: req.Nickname,
			AvatarPath: req.AvatarPath, Phone: req.Phone}
		if req.Birthday != nil {
			patch.Birthday = &req.Birthday.Time
		}
		member, err := UpdateMember(db, SpaceID(c), memberID, patch)
		if err != nil {
			mapSpaceError(c, err)
			return
		}
		if req.Role != nil {
			logger.Info("space: 用户 #%d 把组织 #%d 的成员 #%d 角色改为 %s", c.GetUint("userID"), SpaceID(c), memberID, *req.Role)
		}
		response.Success(c, member)
	}
}

func handleRemoveMember(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		memberID, err := parseUintParam(c, "memberId")
		if err != nil {
			response.ErrorBadRequest(c, "成员 ID 不对")
			return
		}
		// 管理者只能移出普通成员；动其他管理者或管理员必须由组织管理员操作。
		if c.GetString(CtxOrgRole) == RoleManager {
			var target SpaceMember
			if err := db.Where("id = ? AND space_id = ?", memberID, SpaceID(c)).First(&target).Error; err == nil &&
				target.Role != RoleMember && target.Role != RoleRestricted {
				response.ErrorForbidden(c, "管理者只能移出普通成员")
				return
			}
		}
		if err := RemoveMember(db, SpaceID(c), memberID); err != nil {
			mapSpaceError(c, err)
			return
		}
		logger.Info("space: 用户 #%d 把成员 #%d 移出组织 #%d", c.GetUint("userID"), memberID, SpaceID(c))
		response.Success(c, nil)
	}
}

func handleMembers(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		members, err := ListMembers(db, SpaceID(c))
		if err != nil {
			response.ErrorInternal(c, "读取成员列表失败")
			return
		}
		response.Success(c, members)
	}
}

func handleMyRole(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		member, err := GetMemberByUser(db, SpaceID(c), c.GetUint("userID"))
		if err != nil || member.LeftAt != nil {
			// 空间在但成员不在（或已退出）：404，不暴露空间细节。
			response.ErrorNotFound(c, "空间不存在")
			return
		}
		response.Success(c, member)
	}
}

// mapSpaceError 把领域错误映射成 HTTP 响应（4xx + 服务端文案透出）。
func mapSpaceError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ErrLastAdmin):
		response.Error(c, http.StatusUnprocessableEntity, CodeLastAdmin, ErrLastAdmin.Error())
	case errors.Is(err, ErrOrgAdminExists):
		response.Error(c, http.StatusConflict, response.CodeConflict, ErrOrgAdminExists.Error())
	case errors.Is(err, ErrMultiOrgDisabled), errors.Is(err, ErrMultiOrgInUse):
		response.Error(c, http.StatusConflict, response.CodeConflict, err.Error())
	case errors.Is(err, ErrDepartmentNotFound), errors.Is(err, ErrPositionNotFound):
		response.ErrorNotFound(c, err.Error())
	case errors.Is(err, ErrDepartmentInUse), errors.Is(err, ErrPositionInUse),
		errors.Is(err, ErrPositionExists), errors.Is(err, ErrDepartmentExists):
		response.Error(c, http.StatusConflict, response.CodeConflict, err.Error())
	case errors.Is(err, ErrDepartmentCycle), errors.Is(err, ErrDepartmentTooDeep),
		errors.Is(err, ErrInvalidInput), errors.Is(err, ErrInvalidCaps):
		response.ErrorBadRequest(c, err.Error())
	case errors.Is(err, ErrOrgNotConfigured):
		response.Error(c, http.StatusServiceUnavailable, response.CodeServiceUnavailable, err.Error())
	case errors.Is(err, ErrSpaceNotFound):
		response.ErrorNotFound(c, ErrSpaceNotFound.Error())
	case errors.Is(err, ErrAlreadyInSpace):
		response.Error(c, http.StatusConflict, CodeAlreadyInSpace, ErrAlreadyInSpace.Error())
	case errors.Is(err, ErrAlreadyInHome):
		response.Error(c, http.StatusConflict, CodeSingleFamilySpace, ErrAlreadyInHome.Error())
	case errors.Is(err, ErrInvalidRole):
		response.ErrorBadRequest(c, err.Error())
	case errors.Is(err, gorm.ErrRecordNotFound):
		response.ErrorNotFound(c, "对象不存在")
	default:
		// 非哨兵错误一律不回显原文：数据库错误可能带表名、列名或 SQL 片段。
		logger.Error("空间操作失败: %v", err)
		response.ErrorInternal(c, "操作失败，请稍后重试")
	}
}

func parseUintParam(c *gin.Context, name string) (uint, error) {
	raw := c.Param(name)
	id, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || id == 0 {
		return 0, errors.New("invalid id")
	}
	return uint(id), nil
}
