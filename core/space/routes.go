// routes.go 是空间域的 HTTP 面：建空间、我的空间、成员管理。
// 业务模块不经过这里——它们在自己路由上挂 SpaceScope（见 scope.go）。
package space

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/TechFunWay/appforge/core/database"
	"github.com/TechFunWay/appforge/core/response"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// RegisterRoutes 把空间管理路由挂到认证组。路由形状（问答定稿）：
// 资源一律挂在 /spaces 前缀下，成员操作走 /spaces/:spaceId/members。
func RegisterRoutes(auth *gin.RouterGroup, db *gorm.DB) {
	auth.POST("/spaces", handleCreate(db))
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

func handleCreate(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req createSpaceRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			response.ErrorBadRequest(c, "请求体不对")
			return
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
	UserID   uint   `json:"user_id"`
	Username string `json:"username"`
	Role     string `json:"role"`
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
		member, err := AddMember(db, SpaceID(c), userID, req.Role)
		if err != nil {
			mapSpaceError(c, err)
			return
		}
		response.Success(c, member)
	}
}

type memberPatchRequest struct {
	Role        *string   `json:"role"`
	Permissions *string   `json:"permissions"`
	Nickname    *string   `json:"nickname"`
	AvatarPath  *string   `json:"avatar_path"`
	Birthday    *timeOnly `json:"birthday"`
	Phone       *string   `json:"phone"`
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
		patch := MemberPatch{Role: req.Role, Permissions: req.Permissions, Nickname: req.Nickname,
			AvatarPath: req.AvatarPath, Phone: req.Phone}
		if req.Birthday != nil {
			patch.Birthday = &req.Birthday.Time
		}
		member, err := UpdateMember(db, SpaceID(c), memberID, patch)
		if err != nil {
			mapSpaceError(c, err)
			return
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
		if err := RemoveMember(db, SpaceID(c), memberID); err != nil {
			mapSpaceError(c, err)
			return
		}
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
		response.ErrorInternal(c, err.Error())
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
