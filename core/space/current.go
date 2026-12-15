// current.go 补「当前空间」语义：多空间应用（家庭管家、个人管理系统）里，
// 大部分页面关心的是「我现在在哪个空间」，而不是每个请求都带 :spaceId。
//
// 设计口径（2026-12-11）：
//   - 当前空间是**每个用户自己的一份偏好**，存在 sysconfig 的 user 作用域键里，
//     不新增表、不加迁移；换设备跟随账号。
//   - **不注册进配置表元数据**（不出现在「偏好设置」页面里），只由本包读写。
//     任何人都能通过 PUT /api/configs 写自己的 user 作用域键，所以这里的
//     **读取侧一律重新校验成员身份**：库里存的东西只当「候选」，绝不当授权。
//   - 客户端**不能**用 query 参数直接决定当前空间；临时切换只认 X-Space-Id 请求头，
//     且只对当次请求生效、不落库（前端切空间时用显式 PUT 才持久）。
//   - 与 SpaceScope 的关系：两者互不干扰。SpaceScope 照旧按路由 :spaceId 解析，
//     本文件的 CurrentSpaceScope 服务没有 spaceId 的路由（时间线、搜索这类跨模块聚合面）。

package space

import (
	"errors"
	"strconv"
	"strings"

	"github.com/TechFunWay/fungo/core/response"
	"github.com/TechFunWay/fungo/core/sysconfig"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// currentSpaceKey 是当前空间在 sysconfig user 作用域里的键名。
// 命名沿用底座既有风格（模块前缀 + 名词短语，全小写下划线）。
const currentSpaceKey = "current_space_id"

// HeaderSpaceID 是「本次请求临时切换空间」的请求头。只对本次请求生效。
const HeaderSpaceID = "X-Space-Id"

// 来源标记：让前端知道当前空间是被记住的、还是回落来的，避免用户以为切丢了。
const (
	SourceStored   = "stored"   // 用记住的当前空间
	SourceFallback = "fallback" // 记住的不可用了，回落到最小 ID 的空间
	SourceHeader   = "header"   // 本次请求用 X-Space-Id 临时指定
	SourceNone     = "none"     // 用户不属于任何空间
)

// ErrNoSpace 是用户当前不属于任何空间（未创建也没被邀请）。
// 与「越权访问别人的空间」严格区分：后者一律按不存在处理（404），不给候选列表。
var ErrNoSpace = errors.New("还没有可访问的空间")

// 本包独有的两类失败：切到不属于的空间、空间 ID 写法非法。
// 与 ErrSpaceNotFound 分开是有意的——上层对这三者一律回 404，但单元测试要能分辨
// 「确实查了不是成员」与「ID 根本是垃圾输入」。
var (
	ErrNotMember      = errors.New("不是该空间成员")
	ErrInvalidSpaceID = errors.New("空间 ID 不合法")
)

// CurrentSpace 是一次当前空间解析的结果。
type CurrentSpace struct {
	SpaceID      uint   `json:"space_id"`
	Name         string `json:"name"`
	Type         string `json:"type"`
	Role         string `json:"role"`
	DepartmentID uint   `json:"department_id"`
	PositionID   uint   `json:"position_id"`
	Source       string `json:"source"`

	// Caps / CapSource 是组织模式下解析出的有效权限与来源（super / org_admin /
	// user / position / department / org）。未配置矩阵时为 nil。
	Caps      []string `json:"caps,omitempty"`
	CapSource string   `json:"cap_source,omitempty"`
}

// SetCurrentSpace 把用户的当前空间记住。spaceID 为 0 表示清除记住的选择。
//
// 校验：spaceID 必须是该用户仍在其中的空间；否则返回 ErrNotMember，绝不落库。
// 只有这一条路可以写 current_space_id，业务代码不要直接调 sysconfig.UpdateConfig 写它。
func SetCurrentSpace(db *gorm.DB, userID uint, spaceID uint) error {
	if userID == 0 {
		return errors.New("缺少用户身份")
	}
	if spaceID == 0 {
		return sysconfig.UpdateConfig(db, currentSpaceKey, "", userID)
	}
	// GetMemberByUser 会把已退出的历史行一并取回（复活成员要用），
	// 但「记住当前空间」必须是在册成员，否则退出后仍能被记住。
	member, err := GetMemberByUser(db, spaceID, userID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrNotMember
		}
		return err
	}
	if member.LeftAt != nil {
		return ErrNotMember
	}
	return sysconfig.UpdateConfig(db, currentSpaceKey, strconv.FormatUint(uint64(spaceID), 10), userID)
}

// CurrentSpaceID 解析用户当前空间 ID，并报告来源。
//
// 回落顺序：记住的空间（仍是成员）→ 自己所属空间里 ID 最小的（与 ListSpacesForUser
// 的稳定顺序一致）→ ErrNoSpace。记住的值非法（被移出、空间已删、被用户自己
// 通过配置接口写坏）不报错，只是静默回落，来源会标成 fallback。
//
// 这里刻意不回写库：读路径不该有写副作用（并发读会互相打回），
// 下次显式 PUT 时会自然修正。
func CurrentSpaceID(db *gorm.DB, userID uint) (uint, string, error) {
	if userID == 0 {
		return 0, SourceNone, ErrNoSpace
	}
	spaces, err := ListSpacesForUser(db, userID)
	if err != nil {
		return 0, SourceNone, err
	}
	if len(spaces) == 0 {
		return 0, SourceNone, ErrNoSpace
	}
	if raw, err := sysconfig.GetConfig(db, currentSpaceKey, userID); err == nil {
		if id, ok := pickSpace(spaces, raw); ok {
			return id, SourceStored, nil
		}
	}
	return spaces[0].ID, SourceFallback, nil
}

// pickSpace 在用户所属空间里找记住的那个（只取正整数 ID）。
func pickSpace(spaces []SpaceView, raw string) (uint, bool) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0, false
	}
	id, err := strconv.ParseUint(value, 10, 64)
	if err != nil || id == 0 {
		return 0, false
	}
	for _, item := range spaces {
		if item.ID == uint(id) {
			return item.ID, true
		}
	}
	return 0, false
}

// CurrentSpaceOf 解析当前空间的完整视图（含名称与本人角色），供接口直接返回。
// CurrentSpaceOf 是 CurrentSpaceID 的完整视图版：不带临时切换。
func CurrentSpaceOf(db *gorm.DB, userID uint) (CurrentSpace, error) {
	return currentSpaceWithHeader(db, userID, "", false)
}

// currentSpaceWithHeader 解析当前空间。superAdmin 表示请求者是全局超管
// （与 SpaceScope 同一口径：超管自动是所有空间的 admin），此时 X-Space-Id
// 只需空间存在即可，不要求成员行——否则管理员在自己的「当前空间」链路里
// 反而没权限。
func currentSpaceWithHeader(db *gorm.DB, userID uint, headerValue string, superAdmin bool) (CurrentSpace, error) {
	if headerValue = strings.TrimSpace(headerValue); headerValue != "" {
		id, err := strconv.ParseUint(headerValue, 10, 64)
		if err != nil || id == 0 {
			return CurrentSpace{}, ErrInvalidSpaceID
		}
		if superAdmin {
			view, err := spaceViewOf(db, uint(id))
			if err != nil {
				return CurrentSpace{}, err
			}
			view.Role = RoleAdmin
			view.Source = SourceHeader
			if err := fillOrgCaps(db, &view, userID, true); err != nil {
				return CurrentSpace{}, err
			}
			return view, nil
		}
		// 非超管的临时切换同样必须查成员身份：头不是通行证。
		member, err := GetMemberByUser(db, uint(id), userID)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return CurrentSpace{}, ErrNotMember
			}
			return CurrentSpace{}, err
		}
		// GetMemberByUser 含已退出的历史行；拿它当成员会把退出前的角色
		// （甚至 admin）一直沿用下去，等于一条永久越权通道。
		if member.LeftAt != nil {
			return CurrentSpace{}, ErrNotMember
		}
		view, err := spaceViewOf(db, member.SpaceID)
		if err != nil {
			return CurrentSpace{}, err
		}
		view.Role = member.Role
		view.DepartmentID = member.DepartmentID
		view.PositionID = member.PositionID
		view.Source = SourceHeader
		if err := fillOrgCaps(db, &view, userID, false); err != nil {
			return CurrentSpace{}, err
		}
		return view, nil
	}

	id, source, err := CurrentSpaceID(db, userID)
	if err != nil {
		return CurrentSpace{}, err
	}
	view, err := spaceViewOf(db, id)
	if err != nil {
		return CurrentSpace{}, err
	}
	view.Source = source
	// 读的是 CurrentSpaceID 已经确认过的成员关系，这里只是把角色与显式勾选
	// 一起取回来给 authz 用；查不到（极端竞态：刚被移出空间）就留空角色，
	// 由下游守卫按「无角色」失败关闭。
	if member, err := GetMemberByUser(db, id, userID); err == nil && member.LeftAt == nil {
		view.Role = member.Role
		view.DepartmentID = member.DepartmentID
		view.PositionID = member.PositionID
	}
	if err := fillOrgCaps(db, &view, userID, false); err != nil {
		return CurrentSpace{}, err
	}
	return view, nil
}

// fillOrgCaps 在已解析出的空间视图上补有效权限。未配置矩阵时保持旧行为
// （Caps 留空，下游按角色默认判定）。
func fillOrgCaps(db *gorm.DB, view *CurrentSpace, userID uint, superAdmin bool) error {
	if Matrix() == nil {
		return nil
	}
	role := ""
	if superAdmin {
		role = "admin"
	}
	eff, err := ResolveOrgCaps(db, view.SpaceID, userID, role, superAdmin)
	if err != nil {
		return err
	}
	view.Caps = eff.Caps
	view.CapSource = eff.Source
	view.DepartmentID = eff.DepartmentID
	view.PositionID = eff.PositionID
	if superAdmin {
		view.Role = RoleAdmin
	}
	return nil
}

// spaceViewOf 读空间基础信息。全局 admin 可能并不在成员表里（SpaceScope 把它
// 直接提升为空间 admin），所以这里不能反过来用成员关系卡空间存在性。
func spaceViewOf(db *gorm.DB, spaceID uint) (CurrentSpace, error) {
	var row Space
	if err := db.Where("id = ?", spaceID).First(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return CurrentSpace{}, ErrSpaceNotFound
		}
		return CurrentSpace{}, err
	}
	return CurrentSpace{SpaceID: row.ID, Name: row.Name, Type: row.Type}, nil
}

// CurrentSpaceScope 返回「按当前空间授权」的中间件：解析当前空间、写 CtxSpaceID
// 与 authz 上下文，让下游的 RequireSpaceRole / authz.Require 与 SpaceScope 链路
// 完全一致地工作。
//
// 与 SpaceScope 的差别只有空间 ID 的来源：SpaceScope 取路由 :spaceId，
// 本中间件取 X-Space-Id（临时）或记住的当前空间。两者的成员校验都不允许跳过。
func CurrentSpaceScope(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		userID := c.GetUint("userID")
		if userID == 0 {
			// 没登录上下文就不可能判成员，一律拒绝（失败关闭）。
			response.ErrorUnauthorized(c, "未授权")
			c.Abort()
			return
		}
		view, err := currentSpaceWithHeader(db, userID, c.GetHeader(HeaderSpaceID), c.GetString("role") == "admin")
		if err != nil {
			writeCurrentSpaceError(c, err)
			c.Abort()
			return
		}
		if err := applyOrgScope(c, db, view.SpaceID); err != nil {
			writeOrgScopeError(c, err)
			c.Abort()
			return
		}
		c.Set(CtxCurrentSpaceSource, view.Source)
		c.Next()
	}
}

// CtxCurrentSpaceSource 是当前空间来源在上下文里的键（排查「我明明切了怎么没变」时有用）。
const CtxCurrentSpaceSource = "currentSpaceSource"

// CurrentSource 读回当次请求的空间来源标记。
func CurrentSource(c *gin.Context) string {
	return c.GetString(CtxCurrentSpaceSource)
}

// writeCurrentSpaceError 把本包的失败映射成对外响应。
//
// 口径与 SpaceScope 严格一致：越权、空间不存在、ID 非法三者一律 404 同一句文案
// （不暴露那个空间到底存不存在）；ErrNoSpace 在中间件里也是 404（业务路由确实
// 没空间可用），只有 GET 端点把它当正常空状态处理。
func writeCurrentSpaceError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ErrNotMember), errors.Is(err, ErrSpaceNotFound), errors.Is(err, ErrInvalidSpaceID):
		response.ErrorNotFound(c, ErrSpaceNotFound.Error())
	case errors.Is(err, ErrNoSpace):
		response.Error(c, 404, response.CodeNotFound, err.Error())
	default:
		response.ErrorInternal(c, "读取当前空间失败")
	}
}

// CurrentSpaceOptional 与 CurrentSpaceScope 同源，但**只在解得出空间时写上下文，
// 解不出就原样放行**（不 404、不中断）。
//
// 给谁用：全局搜索、通知中心这类「跨模块聚合面」——它们既要按当前空间过滤，
// 又必须对不用空间语义的应用（备忘录、用药管理这类单租户小工具）照常可用。
// 直接挂 CurrentSpaceScope 会把后者全部变成 404，那是把新功能做成破坏性变更。
//
// 失败语义：任何解析失败（未登录、无空间、越权头、库故障）都只是不写 spaceID，
// 业务侧拿到 0 自己决定怎么处理（搜索的口径是「带空间语义的源返回空」，失败关闭）。
func CurrentSpaceOptional(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		userID := c.GetUint("userID")
		if userID == 0 || db == nil {
			c.Next()
			return
		}
		if view, err := currentSpaceWithHeader(db, userID, c.GetHeader(HeaderSpaceID), c.GetString("role") == "admin"); err == nil {
			if err := applyOrgScope(c, db, view.SpaceID); err == nil {
				c.Set(CtxCurrentSpaceSource, view.Source)
			}
		}
		c.Next()
	}
}

// RegisterCurrentSpaceRoutes 挂当前空间端点。
//
// 与 RegisterRoutes 分开是为了让应用自己决定门槛（空间型应用通常挂 auth 组即可：
// 只能读写自己的当前空间，没有越权面）。
func RegisterCurrentSpaceRoutes(auth *gin.RouterGroup, db *gorm.DB) {
	auth.GET("/spaces/current", func(c *gin.Context) {
		userID := c.GetUint("userID")
		view, err := currentSpaceWithHeader(db, userID, c.GetHeader(HeaderSpaceID), c.GetString("role") == "admin")
		if err != nil {
			// 无空间不是错误状态（新装用户就是这样）：返回空视图 + source=none，
			// 前端据此引导创建/加入，而不是弹一个红色报错。
			if errors.Is(err, ErrNoSpace) {
				response.Success(c, CurrentSpace{Source: SourceNone})
				return
			}
			writeCurrentSpaceError(c, err)
			return
		}
		response.Success(c, view)
	})

	auth.PUT("/spaces/current", func(c *gin.Context) {
		var req struct {
			SpaceID uint `json:"space_id"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			response.ErrorBadRequest(c, "请求体不对")
			return
		}
		// 0 不当「顺手清除」处理：切换与清除是两件事，挤在一个接口里，
		// 前端误传 0 就会静默丢掉用户当前的空间。清除走 DELETE。
		if req.SpaceID == 0 {
			response.ErrorBadRequest(c, "请提供要切换到的空间 ID；要取消记住的空间请用删除接口")
			return
		}
		if err := SetCurrentSpace(db, c.GetUint("userID"), req.SpaceID); err != nil {
			writeCurrentSpaceError(c, err)
			return
		}
		response.Success(c, gin.H{"space_id": req.SpaceID})
	})

	// 清除记住的当前空间：回到「自动回落」语义，不删任何业务数据。
	auth.DELETE("/spaces/current", func(c *gin.Context) {
		if err := SetCurrentSpace(db, c.GetUint("userID"), 0); err != nil {
			writeCurrentSpaceError(c, err)
			return
		}
		response.Success(c, gin.H{"space_id": 0})
	})
}
