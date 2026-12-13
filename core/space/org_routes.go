// org_routes.go 是组织模式的管理面：组织列表/创建、多组织开关、部门树、
// 岗位、成员归属与四层授权。旧的 /spaces 路由保留兼容，新代码用 /orgs。
package space

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/TechFunWay/fungo/core/logger"
	"github.com/TechFunWay/fungo/core/response"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// RegisterOrgRoutes 挂组织模式路由。
//
//	auth  组：组织列表/创建、当前组织、成员与部门/岗位的只读面、我的有效权限
//	admin 组：多组织开关（只有超级管理员能改）
//
// 组织内的写操作由 OrgScope + RequireOrgAdmin/RequireOrgManager 控制，
// 不依赖全局管理员，组织管理员在自己组织里就能完成管理。
func RegisterOrgRoutes(auth, admin *gin.RouterGroup, db *gorm.DB) {
	auth.POST("/orgs", handleCreate(db, TypeOrganization))
	auth.GET("/orgs", handleListOrgs(db))
	auth.GET("/orgs/settings", handleGetOrgSettings(db))
	admin.PUT("/orgs/settings", handleSetOrgSettings(db))

	auth.GET("/orgs/:spaceId/me", OrgScope(db), handleMyOrg)
	auth.GET("/orgs/:spaceId/permissions", OrgScope(db), handleOrgPermissions)
	auth.GET("/orgs/:spaceId/caps", OrgScope(db), handleGetOrgCaps(db))
	auth.PUT("/orgs/:spaceId/caps", OrgScope(db), RequireOrgAdmin(), handleSetOrgCaps(db))
	auth.POST("/orgs/:spaceId/admin/transfer", OrgScope(db), RequireOrgAdmin(), handleTransferOrgAdmin(db))

	auth.GET("/orgs/:spaceId/members", OrgScope(db), handleMembers(db))
	auth.POST("/orgs/:spaceId/members", OrgScope(db), RequireOrgManager(), handleInvite(db))
	auth.PATCH("/orgs/:spaceId/members/:memberId", OrgScope(db), RequireOrgManager(), handleUpdateMember(db))
	auth.DELETE("/orgs/:spaceId/members/:memberId", OrgScope(db), RequireOrgManager(), handleRemoveMember(db))

	auth.GET("/orgs/:spaceId/departments", OrgScope(db), handleListDepartments(db))
	auth.POST("/orgs/:spaceId/departments", OrgScope(db), RequireOrgAdmin(), handleCreateDepartment(db))
	auth.PATCH("/orgs/:spaceId/departments/:id", OrgScope(db), RequireOrgAdmin(), handleUpdateDepartment(db))
	auth.DELETE("/orgs/:spaceId/departments/:id", OrgScope(db), RequireOrgAdmin(), handleDeleteDepartment(db))

	auth.GET("/orgs/:spaceId/positions", OrgScope(db), handleListPositions(db))
	auth.POST("/orgs/:spaceId/positions", OrgScope(db), RequireOrgAdmin(), handleCreatePosition(db))
	auth.PATCH("/orgs/:spaceId/positions/:id", OrgScope(db), RequireOrgAdmin(), handleUpdatePosition(db))
	auth.DELETE("/orgs/:spaceId/positions/:id", OrgScope(db), RequireOrgAdmin(), handleDeletePosition(db))
}

// handleListOrgs 列组织：默认只列自己加入的；超级管理员可以带 ?all=1 看全部。
//
// 跨组织修权限必须有个入口，否则 ResolveOrgCaps 里「超级管理员不受组织上限约束」
// 这条能力在界面上永远触达不到（组织配错时没人能修）。
func handleListOrgs(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		userID := c.GetUint("userID")
		if c.Query("all") == "1" && c.GetString("role") == "admin" {
			rows, err := ListOrgs(db, userID)
			if err != nil {
				response.ErrorInternal(c, "读取组织列表失败")
				return
			}
			response.Success(c, rows)
			return
		}
		rows, err := ListOrgsForUser(db, userID)
		if err != nil {
			response.ErrorInternal(c, "读取组织列表失败")
			return
		}
		response.Success(c, rows)
	}
}

func handleGetOrgSettings(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		multi, err := MultiOrgEnabled(db)
		if err != nil {
			response.ErrorInternal(c, "读取组织设置失败")
			return
		}
		response.Success(c, gin.H{"multi_org": multi})
	}
}

func handleSetOrgSettings(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			MultiOrg *bool `json:"multi_org"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || req.MultiOrg == nil {
			response.ErrorBadRequest(c, "请求体不对：multi_org 必填")
			return
		}
		if err := SetMultiOrg(db, *req.MultiOrg); err != nil {
			mapSpaceError(c, err)
			return
		}
		logger.Info("space: 超级管理员 #%d 把多组织开关设为 %v", c.GetUint("userID"), *req.MultiOrg)
		multi, _ := MultiOrgEnabled(db)
		response.Success(c, gin.H{"multi_org": multi})
	}
}

func handleMyOrg(c *gin.Context) {
	if eff, ok := EffectiveFromContext(c); ok {
		response.Success(c, eff)
		return
	}
	// 未配置矩阵（旧模式）：返回角色与成员原始权限，行为与 /spaces/:id/me 一致。
	response.Success(c, gin.H{
		"space_id": SpaceID(c),
		"role":     c.GetString(CtxOrgRole),
	})
}

func handleOrgPermissions(c *gin.Context) {
	m := Matrix()
	if m == nil {
		response.Error(c, http.StatusServiceUnavailable, response.CodeServiceUnavailable, ErrOrgNotConfigured.Error())
		return
	}
	response.Success(c, gin.H{"modules": m.Modules(), "keys": m.Keys()})
}

func handleGetOrgCaps(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		caps, err := OrgCaps(db, SpaceID(c))
		if err != nil {
			mapSpaceError(c, err)
			return
		}
		response.Success(c, gin.H{"caps": caps})
	}
}

func handleSetOrgCaps(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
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
		if err := SetOrgCaps(db, SpaceID(c), caps); err != nil {
			mapSpaceError(c, err)
			return
		}
		logger.Info("space: 用户 #%d 修改组织 #%d 的权限上限", c.GetUint("userID"), SpaceID(c))
		stored, err := OrgCaps(db, SpaceID(c))
		if err != nil {
			mapSpaceError(c, err)
			return
		}
		response.Success(c, gin.H{"caps": stored})
	}
}

func handleTransferOrgAdmin(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			MemberID uint `json:"member_id"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || req.MemberID == 0 {
			response.ErrorBadRequest(c, "请求体不对：member_id 必填")
			return
		}
		if err := TransferOrgAdmin(db, SpaceID(c), req.MemberID); err != nil {
			mapSpaceError(c, err)
			return
		}
		logger.Info("space: 用户 #%d 把组织 #%d 的管理员移交给成员 #%d", c.GetUint("userID"), SpaceID(c), req.MemberID)
		response.Success(c, nil)
	}
}

// ---- 部门 ----

func handleListDepartments(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		rows, err := ListDepartments(db, SpaceID(c))
		if err != nil {
			mapSpaceError(c, err)
			return
		}
		response.Success(c, gin.H{"items": rows})
	}
}

type departmentRequest struct {
	Name     *string   `json:"name"`
	ParentID *uint     `json:"parent_id"`
	Caps     *[]string `json:"caps"`
	Sort     *int      `json:"sort"`
}

func handleCreateDepartment(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req departmentRequest
		if err := c.ShouldBindJSON(&req); err != nil || req.Name == nil {
			response.ErrorBadRequest(c, "请求体不对：name 必填")
			return
		}
		var parentID uint
		if req.ParentID != nil {
			parentID = *req.ParentID
		}
		var caps []string
		if req.Caps != nil {
			caps = *req.Caps
		}
		var sort int
		if req.Sort != nil {
			sort = *req.Sort
		}
		row, err := CreateDepartment(db, SpaceID(c), parentID, *req.Name, caps, sort)
		if err != nil {
			mapSpaceError(c, err)
			return
		}
		response.Success(c, row)
	}
}

func handleUpdateDepartment(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := parseOrgID(c)
		if !ok {
			return
		}
		var req departmentRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			response.ErrorBadRequest(c, "请求体不对")
			return
		}
		row, err := UpdateDepartment(db, SpaceID(c), id, req.Name, req.ParentID, req.Caps, req.Sort)
		if err != nil {
			mapSpaceError(c, err)
			return
		}
		response.Success(c, row)
	}
}

func handleDeleteDepartment(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := parseOrgID(c)
		if !ok {
			return
		}
		if err := DeleteDepartment(db, SpaceID(c), id); err != nil {
			mapSpaceError(c, err)
			return
		}
		response.Success(c, nil)
	}
}

// ---- 岗位 ----

func handleListPositions(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		rows, err := ListPositions(db, SpaceID(c))
		if err != nil {
			mapSpaceError(c, err)
			return
		}
		response.Success(c, gin.H{"items": rows})
	}
}

type positionRequest struct {
	Code         *string   `json:"code"`
	Name         *string   `json:"name"`
	DepartmentID *uint     `json:"department_id"`
	Caps         *[]string `json:"caps"`
}

func handleCreatePosition(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req positionRequest
		if err := c.ShouldBindJSON(&req); err != nil || req.Code == nil || req.Name == nil {
			response.ErrorBadRequest(c, "请求体不对：code 与 name 必填")
			return
		}
		var departmentID uint
		if req.DepartmentID != nil {
			departmentID = *req.DepartmentID
		}
		var caps []string
		if req.Caps != nil {
			caps = *req.Caps
		}
		row, err := CreatePosition(db, SpaceID(c), departmentID, *req.Code, *req.Name, caps)
		if err != nil {
			mapSpaceError(c, err)
			return
		}
		response.Success(c, row)
	}
}

func handleUpdatePosition(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := parseOrgID(c)
		if !ok {
			return
		}
		var req positionRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			response.ErrorBadRequest(c, "请求体不对")
			return
		}
		row, err := UpdatePosition(db, SpaceID(c), id, req.Name, req.DepartmentID, req.Caps)
		if err != nil {
			mapSpaceError(c, err)
			return
		}
		response.Success(c, row)
	}
}

func handleDeletePosition(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := parseOrgID(c)
		if !ok {
			return
		}
		if err := DeletePosition(db, SpaceID(c), id); err != nil {
			mapSpaceError(c, err)
			return
		}
		response.Success(c, nil)
	}
}

// parseOrgID 读 :id（部门/岗位）。
func parseOrgID(c *gin.Context) (uint, bool) {
	id, err := parseUintParam(c, "id")
	if err != nil {
		response.ErrorBadRequest(c, "无效的 ID")
		return 0, false
	}
	return id, true
}
