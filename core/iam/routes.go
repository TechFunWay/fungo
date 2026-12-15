package iam

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/TechFunWay/fungo/core/audit"
	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/response"
	"github.com/TechFunWay/fungo/core/utils"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// RegisterRoutes 挂「用户与权限」的路由。
//
//	auth  组：GET /iam/me（任何登录用户看自己的岗位与有效能力）
//	admin 组：岗位 CRUD、岗位能力、用户岗位分配、用户级覆盖、用户+岗位合并列表
//
// 注册/登录/用户增删改密不在这里重复，仍走 core/user 的 /api/auth/* 与 /api/users。
func RegisterRoutes(auth, admin *gin.RouterGroup, db *gorm.DB) {
	auth.GET("/iam/me", handleMe(db))

	admin.GET("/iam/permissions", handlePermissions())
	admin.GET("/iam/roles", handleListRoles(db))
	admin.POST("/iam/roles", handleCreateRole(db))
	admin.PUT("/iam/roles/:id", handleUpdateRole(db))
	admin.PUT("/iam/roles/:id/caps", handleSetRoleCaps(db))
	admin.DELETE("/iam/roles/:id", handleDeleteRole(db))

	admin.GET("/iam/users", handleListUsers(db))
	admin.GET("/iam/users/:id", handleGetUser(db))
	admin.PUT("/iam/users/:id/roles", handleAssignRoles(db))
	admin.PUT("/iam/users/:id/caps", handleSetUserCaps(db))
}

func handlePermissions() gin.HandlerFunc {
	return func(c *gin.Context) {
		m := Matrix()
		if m == nil {
			response.Error(c, http.StatusServiceUnavailable, response.CodeServiceUnavailable, ErrNotConfigured.Error())
			return
		}
		response.Success(c, gin.H{"modules": m.Modules(), "keys": m.Keys()})
	}
}

func handleMe(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		userID := c.GetUint("userID")
		eff, err := Resolve(db, userID, c.GetString("role"))
		if err != nil {
			writeError(c, err)
			return
		}
		payload := gin.H{
			"user_id": eff.UserID, "super": eff.Super, "source": eff.Source,
			"roles": eff.Roles, "caps": eff.Caps,
		}
		if m := Matrix(); m != nil {
			payload["modules"] = m.Modules()
			payload["keys"] = m.Keys()
		}
		response.Success(c, payload)
	}
}

func handleListRoles(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		rows, err := ListRoles(db)
		if err != nil {
			response.ErrorInternal(c, "读取岗位失败")
			return
		}
		response.Success(c, gin.H{"items": rows})
	}
}

func handleCreateRole(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			Code        string   `json:"code"`
			Name        string   `json:"name"`
			Description string   `json:"description"`
			Caps        []string `json:"caps"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			response.ErrorBadRequest(c, "请求体不对")
			return
		}
		row, err := CreateRole(db, RoleInput{Code: req.Code, Name: req.Name, Description: req.Description, Caps: req.Caps})
		if err != nil {
			writeError(c, err)
			return
		}
		audit.Log(db, c, "iam_role_create", "role", row.ID, "创建岗位 "+row.Code)
		response.Success(c, row)
	}
}

func handleUpdateRole(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := parseID(c)
		if !ok {
			return
		}
		var req struct {
			Name        *string `json:"name"`
			Description *string `json:"description"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			response.ErrorBadRequest(c, "请求体不对")
			return
		}
		row, err := UpdateRole(db, id, req.Name, req.Description)
		if err != nil {
			writeError(c, err)
			return
		}
		audit.Log(db, c, "iam_role_update", "role", id, "修改岗位 "+row.Code)
		response.Success(c, row)
	}
}

func handleSetRoleCaps(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := parseID(c)
		if !ok {
			return
		}
		var req struct {
			Caps json.RawMessage `json:"caps"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || len(req.Caps) == 0 {
			response.ErrorBadRequest(c, "请求体不对：caps 必填（空权限传 []）")
			return
		}
		if strings.TrimSpace(string(req.Caps)) == "null" {
			response.ErrorBadRequest(c, "caps 不能是 null：空权限请传 []")
			return
		}
		var caps []string
		if err := json.Unmarshal(req.Caps, &caps); err != nil {
			response.ErrorBadRequest(c, "caps 必须是字符串数组")
			return
		}
		row, err := SetRoleCaps(db, id, caps)
		if err != nil {
			writeError(c, err)
			return
		}
		audit.Log(db, c, "iam_role_caps", "role", id, "修改岗位权限 "+row.Code)
		response.Success(c, row)
	}
}

func handleDeleteRole(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := parseID(c)
		if !ok {
			return
		}
		if err := DeleteRole(db, id); err != nil {
			writeError(c, err)
			return
		}
		audit.Log(db, c, "iam_role_delete", "role", id, "删除岗位")
		response.Success(c, nil)
	}
}

// userView 是用户+岗位的合并视图；不返回密码、API Key 等敏感列。
type userView struct {
	ID        uint       `json:"id"`
	Username  string     `json:"username"`
	Role      string     `json:"role"`
	Status    int        `json:"status"`
	CreatedAt string     `json:"created_at"`
	Roles     []RoleView `json:"roles"`
}

func handleListUsers(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		page := utils.Atoi(c.Query("page"), 1)
		pageSize := utils.Atoi(c.Query("page_size"), utils.DefaultPageSize)
		page, pageSize = utils.NormalizePage(page, pageSize)
		search := strings.TrimSpace(c.Query("search"))

		query := db.Model(&database.User{})
		if search != "" {
			query = query.Where("username LIKE ?", "%"+search+"%")
		}
		var total int64
		if err := query.Count(&total).Error; err != nil {
			response.ErrorInternal(c, "读取用户失败")
			return
		}
		var users []database.User
		if err := query.Select("id, username, role, status, created_at").
			Order("id ASC").Offset(utils.Offset(page, pageSize)).Limit(pageSize).Find(&users).Error; err != nil {
			response.ErrorInternal(c, "读取用户失败")
			return
		}
		views, err := buildUserViews(db, users)
		if err != nil {
			response.ErrorInternal(c, "读取用户岗位失败")
			return
		}
		response.SuccessPage(c, views, total, page, pageSize)
	}
}

func handleGetUser(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := parseID(c)
		if !ok {
			return
		}
		var user database.User
		if err := db.Select("id, username, role, status, created_at").First(&user, id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				response.ErrorNotFound(c, ErrUserNotFound.Error())
				return
			}
			response.ErrorInternal(c, "读取用户失败")
			return
		}
		views, err := buildUserViews(db, []database.User{user})
		if err != nil {
			response.ErrorInternal(c, "读取用户岗位失败")
			return
		}
		override, explicit, err := GetUserCaps(db, id)
		if err != nil {
			response.ErrorInternal(c, "读取用户权限失败")
			return
		}
		var overrideView interface{}
		if explicit {
			overrideView = override
		}
		eff, err := Resolve(db, id, user.Role)
		if err != nil {
			writeError(c, err)
			return
		}
		response.Success(c, gin.H{
			"user":          views[0],
			"caps_override": overrideView,
			"effective":     eff,
		})
	}
}

func handleAssignRoles(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := parseID(c)
		if !ok {
			return
		}
		var req struct {
			RoleIDs *[]uint `json:"role_ids"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || req.RoleIDs == nil {
			response.ErrorBadRequest(c, "请求体不对：role_ids 必填（清空传 []）")
			return
		}
		if err := AssignRoles(db, id, *req.RoleIDs); err != nil {
			writeError(c, err)
			return
		}
		if roles, err := UserRoles(db, id); err == nil {
			audit.Log(db, c, "iam_user_roles", "user", id, "设置用户岗位 "+joinRoleCodes(roles))
			response.Success(c, gin.H{"roles": roles})
			return
		}
		response.Success(c, nil)
	}
}

func handleSetUserCaps(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := parseID(c)
		if !ok {
			return
		}
		var req struct {
			Caps json.RawMessage `json:"caps"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || len(req.Caps) == 0 {
			response.ErrorBadRequest(c, "请求体不对：caps 必填（null 清除覆盖，[] 表示显式零权限）")
			return
		}
		if strings.TrimSpace(string(req.Caps)) == "null" {
			if err := SetUserCaps(db, id, nil, false); err != nil {
				writeError(c, err)
				return
			}
			audit.Log(db, c, "iam_user_caps", "user", id, "清除用户权限覆盖")
			response.Success(c, gin.H{"caps": nil, "explicit": false})
			return
		}
		var caps []string
		if err := json.Unmarshal(req.Caps, &caps); err != nil {
			response.ErrorBadRequest(c, "caps 必须是字符串数组或 null")
			return
		}
		if err := SetUserCaps(db, id, caps, true); err != nil {
			writeError(c, err)
			return
		}
		audit.Log(db, c, "iam_user_caps", "user", id, "设置用户权限覆盖")
		response.Success(c, gin.H{"caps": caps, "explicit": true})
	}
}

func buildUserViews(db *gorm.DB, users []database.User) ([]userView, error) {
	views := make([]userView, 0, len(users))
	if len(users) == 0 {
		return views, nil
	}
	ids := make([]uint, 0, len(users))
	for _, user := range users {
		ids = append(ids, user.ID)
	}
	var links []UserRole
	if err := db.Where("user_id IN ?", ids).Order("role_id ASC").Find(&links).Error; err != nil {
		return nil, err
	}
	roleIDs := make([]uint, 0, len(links))
	for _, link := range links {
		roleIDs = append(roleIDs, link.RoleID)
	}
	var roles []Role
	if len(roleIDs) > 0 {
		if err := db.Where("id IN ?", roleIDs).Find(&roles).Error; err != nil {
			return nil, err
		}
	}
	m := Matrix()
	roleByID := make(map[uint]RoleView, len(roles))
	for _, role := range roles {
		roleByID[role.ID] = roleView(m, role, 0)
	}
	byUser := make(map[uint][]RoleView, len(users))
	for _, link := range links {
		if role, ok := roleByID[link.RoleID]; ok {
			byUser[link.UserID] = append(byUser[link.UserID], role)
		}
	}
	for _, user := range users {
		views = append(views, userView{
			ID: user.ID, Username: user.Username, Role: user.Role, Status: user.Status,
			CreatedAt: user.CreatedAt.Format("2006-01-02 15:04:05"),
			Roles:     byUser[user.ID],
		})
	}
	return views, nil
}

func joinRoleCodes(roles []RoleView) string {
	if len(roles) == 0 {
		return "（无）"
	}
	codes := make([]string, 0, len(roles))
	for _, role := range roles {
		codes = append(codes, role.Code)
	}
	return strings.Join(codes, "、")
}

func parseID(c *gin.Context) (uint, bool) {
	id, err := strconv.ParseUint(strings.TrimSpace(c.Param("id")), 10, 32)
	if err != nil || id == 0 {
		response.ErrorBadRequest(c, "无效的 ID")
		return 0, false
	}
	return uint(id), true
}

func writeError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ErrNotConfigured):
		response.Error(c, http.StatusServiceUnavailable, response.CodeServiceUnavailable, err.Error())
	case errors.Is(err, ErrRoleNotFound), errors.Is(err, ErrUserNotFound):
		response.ErrorNotFound(c, err.Error())
	case errors.Is(err, ErrRoleExists), errors.Is(err, ErrRoleInUse):
		response.Error(c, http.StatusConflict, response.CodeConflict, err.Error())
	case errors.Is(err, ErrInvalid):
		response.ErrorBadRequest(c, err.Error())
	default:
		response.ErrorInternal(c, "操作失败")
	}
}
