// Package space 是「组织域」内核件：组织 ↔ 部门 ↔ 岗位 ↔ 成员。
// 组织模式（2026-12-13）下权限可设在组织、部门、岗位、用户四层，解析顺序为
// 「用户覆盖 > 岗位 > 部门继承 > 组织默认」，再与组织权限取交集；组织管理员
// 每组织唯一，管理者可多个。租户键仍叫 space_id，时间线、搜索、分享等件不必改名。
//
// 角色存枚举字符串（rental 的教训：角色表外键化会在自定义角色接入时强制迁移
// 既有行）；成员的 permissions 列存用户级覆盖的原始 JSON（空串=跟随岗位/部门，
// "[]"=显式零权限），解析统一交给 authz.Matrix。
//
// 移除成员用 left_at 软删除：保留行让积分账本、清单购买人等留痕继续引用，
// 重新加入按 (space_id, user_id) 复活该行而非新插。
package space

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/response"
)

// 内置角色名常量。应用把它们放进自己的 authz.Options.RoleDefaults /
// SuperRoles；本包不做任何业务能力判定，只负责成员身份与组织级权限解析。
//
// 组织模式（2026-12-13）：
//   - RoleAdmin 是组织管理员，每个组织有且只有一个；
//   - RoleManager 是管理者，可以有多个，能管成员与部门，但业务能力仍按
//     部门 → 岗位 → 用户覆盖解析；
//   - RoleMember 是普通成员；RoleRestricted 是旧值，按「不带组织默认权限」处理。
const (
	RoleAdmin      = "admin"
	RoleManager    = "manager"
	RoleMember     = "member"
	RoleRestricted = "restricted"
)

// 空间类型。organization 是组织模式；family / personal 保留兼容旧数据。
const (
	TypeOrganization = "organization"
	TypeFamily       = "family"
	TypePersonal     = "personal"
)

// CodeLastAdmin 是「最后一个管理员不可降级/移除」的业务码（422）。
// 码值统一登记在 core/response，这里保留别名兼容既有引用。
const CodeLastAdmin = response.CodeLastSpaceAdmin

// AdminRequiredMessage 是 RequireSpaceRole 拒绝时的用户文案。底座保持中性
// （家庭场景可覆盖成「只有家庭管理员可以做这件事」）。
var AdminRequiredMessage = "只有组织管理员可以做这件事"

// 成员重复加入与「一人一家庭」约束的业务码（同样以 core/response 为唯一真源）。
const (
	CodeAlreadyInSpace    = response.CodeAlreadyInSpace
	CodeSingleFamilySpace = response.CodeSingleFamilySpace
)

var (
	ErrSpaceNotFound  = errors.New("空间不存在")
	ErrLastAdmin      = errors.New("组织必须保留唯一的管理员；请先把管理员移交给其他成员")
	ErrAlreadyInSpace = errors.New("该成员已在此空间中")
	ErrAlreadyInHome  = errors.New("已属于一个家庭空间（当前版本限加入一个家庭）")
	ErrInvalidRole    = errors.New("无效的角色")
	// ErrOrgAdminExists 是「组织已经有管理员」：每组织恰好一个，必须走移交。
	ErrOrgAdminExists = errors.New("每个组织只能有一个组织管理员；请使用移交管理员")
	// ErrManagerForbidden 是管理者越界操作（改自己/其他管理者/管理员）。
	ErrManagerForbidden = errors.New("管理者只能管理普通成员，且不能修改自己的角色与归属")
)

// Space 是一个协作空间（组织 / 家庭 / 个人）。组织模式下对外的名字是「组织」，
// 内部沿用 space_id 作为租户键，时间线、搜索、分享等件不必跟着改名。
type Space struct {
	ID        uint   `gorm:"primarykey" json:"id"`
	Name      string `gorm:"size:100;not null" json:"name"`
	Type      string `gorm:"size:20;not null;default:organization" json:"type"`
	CreatedBy uint   `gorm:"not null" json:"created_by"`
	// Permissions 是组织级权限（JSON 数组原文）。空串表示「未收紧，默认放开
	// 全部能力」——老数据升级后行为不变；"[]" 表示组织层显式关闭全部能力。
	// 它是所有成员能力的天花板：组织没有的能力，下面任何人都不能有。
	Permissions string    `gorm:"type:text" json:"-"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// SpaceMember 是空间成员关系。唯一键 (space_id, user_id)：
// 一用户可属多空间，同一空间一行（退出后重新加入复活该行）。
type SpaceMember struct {
	ID      uint   `gorm:"primarykey" json:"id"`
	SpaceID uint   `gorm:"not null;uniqueIndex:idx_space_user;uniqueIndex:idx_space_org_admin;index" json:"space_id"`
	UserID  uint   `gorm:"not null;uniqueIndex:idx_space_user;index" json:"user_id"`
	Role    string `gorm:"size:20;not null;default:member" json:"role"`
	// OrgAdminSlot 是「组织管理员」的唯一槽位：管理员写 1，其余 NULL。
	// 与 space_id 组成唯一索引，三种数据库都能保证一个组织最多一个管理员。
	OrgAdminSlot *int       `gorm:"uniqueIndex:idx_space_org_admin" json:"-"`
	DepartmentID uint       `gorm:"not null;default:0;index" json:"department_id"`
	PositionID   uint       `gorm:"not null;default:0;index" json:"position_id"`
	Permissions  string     `gorm:"type:text" json:"permissions"`
	Nickname     string     `gorm:"size:50" json:"nickname"`
	AvatarPath   string     `gorm:"size:200" json:"avatar_path"`
	Birthday     *time.Time `json:"birthday"`
	Phone        string     `gorm:"size:30" json:"phone"`
	JoinedAt     time.Time  `json:"joined_at"`
	LeftAt       *time.Time `json:"left_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

func init() {
	database.RegisterModels(&Space{}, &SpaceMember{}, &Department{}, &Position{})
	// 删除账号前先挡住「组织管理员」：组织必须始终有人管；普通成员退出即可。
	database.RegisterUserDeleteCleanup(func(db *gorm.DB, userID uint) error {
		var admins int64
		if err := db.Model(&SpaceMember{}).
			Where("user_id = ? AND role = ? AND left_at IS NULL", userID, RoleAdmin).
			Count(&admins).Error; err != nil {
			return err
		}
		if admins > 0 {
			return errors.New("该用户是组织管理员，请先把组织管理员移交给其他成员")
		}
		now := time.Now()
		return db.Model(&SpaceMember{}).
			Where("user_id = ? AND left_at IS NULL", userID).
			Update("left_at", now).Error
	})
}

func validRole(role string) error {
	switch role {
	case RoleAdmin, RoleManager, RoleMember, RoleRestricted:
		return nil
	}
	return fmt.Errorf("%w: %s", ErrInvalidRole, role)
}

// CreateSpace 创建空间（组织模式下即「组织」）并把创建者立为唯一管理员。
//
// 多组织开关关闭时只允许存在一个组织；单组织部署里也只有超级管理员能创建
// 第一个组织（否则普通用户可以把唯一名额占掉）。家庭空间的「一人一家」规则
// 只对 TypeFamily 生效，组织模式不受它限制。
func CreateSpace(db *gorm.DB, userID uint, name string, spaceType string) (*Space, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 100 {
		return nil, fmt.Errorf("%w：空间名称不能为空且不超过 100 字", ErrInvalidInput)
	}
	if userID == 0 {
		return nil, fmt.Errorf("%w：缺少创建人", ErrInvalidInput)
	}
	spaceType = strings.ToLower(strings.TrimSpace(spaceType))
	if spaceType == "" {
		spaceType = TypeOrganization
	}
	switch spaceType {
	case TypeOrganization, TypeFamily, TypePersonal:
	default:
		return nil, fmt.Errorf("%w：无效的空间类型 %s", ErrInvalidInput, spaceType)
	}

	multi := true
	if spaceType == TypeOrganization {
		var err error
		multi, err = MultiOrgEnabled(db)
		if err != nil {
			return nil, err
		}
	}

	var space *Space
	err := db.Transaction(func(tx *gorm.DB) error {
		// 组织数量与家庭归属都是全局不变量，必须在事务内校验，避免并发创建
		// 绕过检查（此前校验在事务外）。
		if spaceType == TypeOrganization && !multi {
			var count int64
			if err := tx.Model(&Space{}).Where("type = ?", TypeOrganization).Count(&count).Error; err != nil {
				return err
			}
			if count > 0 {
				return ErrMultiOrgDisabled
			}
			var user database.User
			if err := tx.First(&user, userID).Error; err != nil {
				return err
			}
			if user.Role != "admin" {
				return ErrMultiOrgDisabled
			}
		}
		if spaceType == TypeFamily {
			if err := ensureNoActiveFamilySpace(tx, userID); err != nil {
				return err
			}
		}
		space = &Space{Name: name, Type: spaceType, CreatedBy: userID}
		if err := tx.Create(space).Error; err != nil {
			return err
		}
		member := SpaceMember{SpaceID: space.ID, UserID: userID, Role: RoleAdmin, OrgAdminSlot: orgAdminSlot(), JoinedAt: time.Now()}
		return tx.Create(&member).Error
	})
	if err != nil {
		return nil, err
	}
	return space, nil
}

// SpaceView 是「我的空间」列表项。
type SpaceView struct {
	Space
	Role string `json:"role"`
}

// ListSpacesForUser 返回用户仍在其中的全部空间与角色。
func ListSpacesForUser(db *gorm.DB, userID uint) ([]SpaceView, error) {
	var rows []SpaceView
	err := db.Table("spaces").
		Select("spaces.*, space_members.role as role").
		Joins("JOIN space_members ON space_members.space_id = spaces.id").
		Where("space_members.user_id = ? AND space_members.left_at IS NULL", userID).
		Order("spaces.id ASC").
		Scan(&rows).Error
	return rows, err
}

// MemberView 是成员列表项（带账号用户名，供管理界面显示）。
type MemberView struct {
	SpaceMember
	Username string `json:"username"`
}

// ListMembers 返回在册（未退出）成员，按加入时间升序。
func ListMembers(db *gorm.DB, spaceID uint) ([]MemberView, error) {
	var rows []MemberView
	err := db.Table("space_members").
		Select("space_members.*, users.username as username").
		Joins("JOIN users ON users.id = space_members.user_id").
		Where("space_members.space_id = ? AND space_members.left_at IS NULL", spaceID).
		Order("space_members.joined_at ASC").
		Scan(&rows).Error
	return rows, err
}

// AddMember 把已存在账号加进空间：同 (space_id, user_id) 有历史行则复活
// （清 left_at、更新角色、刷新 joined_at），没有则新插。
//
// 组织管理员每组织唯一：已有管理员时再邀请管理员会被拒绝，必须走移交。
func AddMember(db *gorm.DB, spaceID uint, userID uint, role string) (*SpaceMember, error) {
	if err := validRole(role); err != nil {
		return nil, err
	}
	var user database.User
	if err := db.First(&user, userID).Error; err != nil {
		return nil, fmt.Errorf("账号不存在: %w", err)
	}
	var member *SpaceMember
	err := db.Transaction(func(tx *gorm.DB) error {
		var sp Space
		if err := tx.Select("id", "type").First(&sp, spaceID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrSpaceNotFound
			}
			return err
		}
		if role == RoleAdmin {
			admin, err := ActiveOrgAdmin(tx, spaceID)
			if err != nil {
				return err
			}
			if admin != nil && admin.UserID != userID {
				return ErrOrgAdminExists
			}
		}
		var existing SpaceMember
		err := tx.Where("space_id = ? AND user_id = ?", spaceID, userID).First(&existing).Error
		switch {
		case err == nil:
			if existing.LeftAt == nil {
				return ErrAlreadyInSpace
			}
			if sp.Type == TypeFamily {
				if err := ensureNoActiveFamilySpace(tx, userID); err != nil {
					return err
				}
			}
			// 重新加入按「新成员」处理：退出前的部门、岗位与单独权限不再自动
			// 继承，避免旧授权（甚至被删部门/岗位的悬空引用）悄悄复活。
			existing.LeftAt = nil
			existing.Role = role
			existing.OrgAdminSlot = slotForRole(role)
			existing.DepartmentID = 0
			existing.PositionID = 0
			existing.Permissions = ""
			existing.JoinedAt = time.Now()
			if err := tx.Save(&existing).Error; err != nil {
				if isOrgAdminSlotViolation(err) {
					return ErrOrgAdminExists
				}
				return err
			}
			member = &existing
			return nil
		case errors.Is(err, gorm.ErrRecordNotFound):
			if sp.Type == TypeFamily {
				if err := ensureNoActiveFamilySpace(tx, userID); err != nil {
					return err
				}
			}
			member = &SpaceMember{SpaceID: spaceID, UserID: userID, Role: role, OrgAdminSlot: slotForRole(role), JoinedAt: time.Now()}
			if err := tx.Create(member).Error; err != nil {
				if isOrgAdminSlotViolation(err) {
					return ErrOrgAdminExists
				}
				return err
			}
			return nil
		default:
			return err
		}
	})
	if err != nil {
		return nil, err
	}
	return member, nil
}

// ensureNoActiveFamilySpace 校验用户当前没有加入任何在册家庭空间。
// 调用方必须在事务内传入 tx（AddMember 与 CreateSpace 共用）。
func ensureNoActiveFamilySpace(tx *gorm.DB, userID uint) error {
	var count int64
	if err := tx.Model(&SpaceMember{}).
		Joins("JOIN spaces ON spaces.id = space_members.space_id").
		Where("space_members.user_id = ? AND space_members.left_at IS NULL AND spaces.type = ?", userID, TypeFamily).
		Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return ErrAlreadyInHome
	}
	return nil
}

// MemberPatch 是成员资料、角色与组织归属的可更新字段（nil = 不动）。
type MemberPatch struct {
	Role         *string
	DepartmentID *uint
	PositionID   *uint
	Permissions  *string
	Nickname     *string
	AvatarPath   *string
	Birthday     *time.Time
	Phone        *string
}

// UpdateMember 更新成员资料/角色/部门/岗位。组织管理员变更必须走
// TransferOrgAdmin：这里既不允许把普通成员直接提升成第二个管理员，
// 也不允许把唯一管理员降级。
func UpdateMember(db *gorm.DB, spaceID uint, memberID uint, patch MemberPatch) (*SpaceMember, error) {
	return updateMemberAs(db, spaceID, memberID, patch, "", 0)
}

// updateMemberAs 是带操作者身份的内部更新入口：HTTP 处理器传入当前组织角色与
// 用户 ID，使管理者越界（改自己、改其他管理者/管理员、改角色或单独权限）
// 在事务内也成立，避免 handler 预检后并发变化造成越权。
func updateMemberAs(db *gorm.DB, spaceID uint, memberID uint, patch MemberPatch, actorRole string, actorUserID uint) (*SpaceMember, error) {
	if patch.Role != nil {
		if err := validRole(*patch.Role); err != nil {
			return nil, err
		}
	}
	// 成员单独权限：空串表示清除覆盖（回落到岗位/部门），非空则必须是一组合法能力键。
	// 以前直接存原串，脏数据会被解析成「没有覆盖」，等于静默放大权限。
	if patch.Permissions != nil {
		value := strings.TrimSpace(*patch.Permissions)
		if value != "" {
			if m := Matrix(); m != nil {
				var keys []string
				if err := json.Unmarshal([]byte(value), &keys); err != nil {
					return nil, fmt.Errorf("%w：成员权限必须是字符串数组", ErrInvalidInput)
				}
				encoded, err := m.Encode(keys)
				if err != nil {
					return nil, fmt.Errorf("%w：%v", ErrInvalidInput, err)
				}
				patch.Permissions = &encoded
			}
		}
	}
	// 成员资料的长度按库列宽先挡一遍：MySQL 上超长会直接报错，
	// SQLite 会静默存进去，等到换库/导出时才暴露。
	if patch.Nickname != nil {
		value := strings.TrimSpace(*patch.Nickname)
		if len([]rune(value)) > 50 {
			return nil, fmt.Errorf("%w：昵称不能超过 50 字", ErrInvalidInput)
		}
		patch.Nickname = &value
	}
	if patch.AvatarPath != nil {
		value := strings.TrimSpace(*patch.AvatarPath)
		if len([]rune(value)) > 200 {
			return nil, fmt.Errorf("%w：头像路径不能超过 200 字", ErrInvalidInput)
		}
		patch.AvatarPath = &value
	}
	if patch.Phone != nil {
		value := strings.TrimSpace(*patch.Phone)
		if len([]rune(value)) > 30 {
			return nil, fmt.Errorf("%w：电话不能超过 30 字", ErrInvalidInput)
		}
		patch.Phone = &value
	}
	var member *SpaceMember
	err := db.Transaction(func(tx *gorm.DB) error {
		var existing SpaceMember
		if err := tx.Where("id = ? AND space_id = ? AND left_at IS NULL", memberID, spaceID).First(&existing).Error; err != nil {
			return ErrSpaceNotFound
		}
		if actorRole == RoleManager {
			if existing.UserID == actorUserID {
				return ErrManagerForbidden
			}
			if existing.Role != RoleMember && existing.Role != RoleRestricted {
				return ErrManagerForbidden
			}
			if patch.Permissions != nil {
				return ErrManagerForbidden
			}
			if patch.Role != nil && (*patch.Role == RoleAdmin || *patch.Role == RoleManager) {
				return ErrManagerForbidden
			}
		}
		if existing.Role == RoleAdmin && patch.Role != nil && *patch.Role != RoleAdmin {
			return ErrLastAdmin
		}
		if patch.Role != nil && *patch.Role == RoleAdmin && existing.Role != RoleAdmin {
			admin, err := ActiveOrgAdmin(tx, spaceID)
			if err != nil {
				return err
			}
			if admin != nil && admin.ID != existing.ID {
				return ErrOrgAdminExists
			}
		}
		if patch.DepartmentID != nil && *patch.DepartmentID != 0 {
			if err := ensureDepartment(tx, spaceID, *patch.DepartmentID); err != nil {
				return err
			}
		}
		if patch.PositionID != nil && *patch.PositionID != 0 {
			if err := ensurePosition(tx, spaceID, *patch.PositionID); err != nil {
				return err
			}
		}
		updates := map[string]interface{}{}
		if patch.Role != nil {
			updates["role"] = *patch.Role
			updates["org_admin_slot"] = slotForRole(*patch.Role)
		}
		if patch.DepartmentID != nil {
			updates["department_id"] = *patch.DepartmentID
		}
		if patch.PositionID != nil {
			updates["position_id"] = *patch.PositionID
		}
		if patch.Permissions != nil {
			updates["permissions"] = *patch.Permissions
		}
		if patch.Nickname != nil {
			updates["nickname"] = *patch.Nickname
		}
		if patch.AvatarPath != nil {
			updates["avatar_path"] = *patch.AvatarPath
		}
		if patch.Birthday != nil {
			updates["birthday"] = *patch.Birthday
		}
		if patch.Phone != nil {
			updates["phone"] = *patch.Phone
		}
		if len(updates) > 0 {
			if err := tx.Model(&existing).Updates(updates).Error; err != nil {
				if isOrgAdminSlotViolation(err) {
					return ErrOrgAdminExists
				}
				return err
			}
		}
		member = &existing
		return nil
	})
	if err != nil {
		return nil, err
	}
	return member, nil
}

// RemoveMember 软删除成员（写 left_at）。组织管理员不可移除，必须移交。
func RemoveMember(db *gorm.DB, spaceID uint, memberID uint) error {
	return removeMemberAs(db, spaceID, memberID, "", 0)
}

// removeMemberAs 带操作者身份的软删除：管理者只能移出普通成员且不能移出自己。
func removeMemberAs(db *gorm.DB, spaceID uint, memberID uint, actorRole string, actorUserID uint) error {
	return db.Transaction(func(tx *gorm.DB) error {
		var existing SpaceMember
		if err := tx.Where("id = ? AND space_id = ? AND left_at IS NULL", memberID, spaceID).First(&existing).Error; err != nil {
			return ErrSpaceNotFound
		}
		if actorRole == RoleManager {
			if existing.UserID == actorUserID || (existing.Role != RoleMember && existing.Role != RoleRestricted) {
				return ErrManagerForbidden
			}
		}
		if existing.Role == RoleAdmin {
			return ErrLastAdmin
		}
		now := time.Now()
		existing.LeftAt = &now
		return tx.Save(&existing).Error
	})
}

// ActiveAdminCount 统计空间在册管理员数。
func ActiveAdminCount(db *gorm.DB, spaceID uint) (int64, error) {
	var count int64
	err := db.Model(&SpaceMember{}).
		Where("space_id = ? AND role = ? AND left_at IS NULL", spaceID, RoleAdmin).
		Count(&count).Error
	return count, err
}

// GetMemberByUser 取成员关系（含已退出的历史行），供复活与查询。
func GetMemberByUser(db *gorm.DB, spaceID uint, userID uint) (*SpaceMember, error) {
	var member SpaceMember
	if err := db.Where("space_id = ? AND user_id = ?", spaceID, userID).First(&member).Error; err != nil {
		return nil, err
	}
	return &member, nil
}
