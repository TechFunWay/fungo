// Package space 是「空间域」内核件：用户 ↔ 空间 ↔ 成员 ↔ 角色四层的通用实现。
// 家庭管理系统用家庭空间，个人管理系统用个人空间——本包只提供结构与服务，
// 不内置任何业务语义（能力清单与角色默认由应用在自己的 Matrix 里声明，
// 见问答 Q4②：应用身份色彩的默认值不进 kit）。
//
// 角色存枚举字符串（问答 Q4③，rental 的教训：角色表外键化会在自定义角色
// 接入时强制迁移既有行）；成员的 permissions 列存 authz 覆盖勾选的原始
// JSON 文本（空串=跟角色默认、"[]"=显式零权限），解析交给 authz.Matrix。
//
// 移除成员用 left_at 软删除（问答口径）：保留行让积分账本、清单购买人等
// 留痕继续引用，重新加入按 (space_id, user_id) 复活该行而非新插。
package space

import (
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"

	"github.com/TechFunWay/appforge/core/database"
	"github.com/TechFunWay/appforge/core/response"
)

// 内置三档角色名常量。应用把它们放进自己的 authz.Options.RoleDefaults /
// SuperRoles；本包不做任何权限判定。
const (
	RoleAdmin      = "admin"
	RoleMember     = "member"
	RoleRestricted = "restricted"
)

// 空间类型。
const (
	TypeFamily   = "family"
	TypePersonal = "personal"
)

// CodeLastAdmin 是「最后一个管理员不可降级/移除」的业务码（422）。
// 码值统一登记在 core/response，这里保留别名兼容既有引用。
const CodeLastAdmin = response.CodeLastSpaceAdmin

// AdminRequiredMessage 是 RequireSpaceRole 拒绝时的用户文案。底座保持中性
// （空间型应用的管理员未必叫「家庭管理员」），需要本地化措辞的应用在 init
// 里覆盖：space.AdminRequiredMessage = "只有家庭管理员可以做这件事"。
var AdminRequiredMessage = "只有空间管理员可以做这件事"

// 成员重复加入与「一人一家庭」约束的业务码（同样以 core/response 为唯一真源）。
const (
	CodeAlreadyInSpace    = response.CodeAlreadyInSpace
	CodeSingleFamilySpace = response.CodeSingleFamilySpace
)

var (
	ErrSpaceNotFound  = errors.New("空间不存在")
	ErrLastAdmin      = errors.New("至少保留一名管理员，无法移除或降级最后一个管理员")
	ErrAlreadyInSpace = errors.New("该成员已在此空间中")
	ErrAlreadyInHome  = errors.New("已属于一个家庭空间（当前版本限加入一个家庭）")
	ErrInvalidRole    = errors.New("无效的角色")
)

// Space 是一个协作空间（家庭或个人）。
type Space struct {
	ID        uint      `gorm:"primarykey" json:"id"`
	Name      string    `gorm:"size:100;not null" json:"name"`
	Type      string    `gorm:"size:20;not null;default:family" json:"type"`
	CreatedBy uint      `gorm:"not null" json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// SpaceMember 是空间成员关系。唯一键 (space_id, user_id)：
// 一用户可属多空间，同一空间一行（退出后重新加入复活该行）。
type SpaceMember struct {
	ID          uint       `gorm:"primarykey" json:"id"`
	SpaceID     uint       `gorm:"not null;uniqueIndex:idx_space_user;index" json:"space_id"`
	UserID      uint       `gorm:"not null;uniqueIndex:idx_space_user;index" json:"user_id"`
	Role        string     `gorm:"size:20;not null;default:member" json:"role"`
	Permissions string     `gorm:"type:text" json:"permissions"`
	Nickname    string     `gorm:"size:50" json:"nickname"`
	AvatarPath  string     `gorm:"size:200" json:"avatar_path"`
	Birthday    *time.Time `json:"birthday"`
	Phone       string     `gorm:"size:30" json:"phone"`
	JoinedAt    time.Time  `json:"joined_at"`
	LeftAt      *time.Time `json:"left_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

func init() {
	database.RegisterModels(&Space{}, &SpaceMember{})
}

func validRole(role string) error {
	switch role {
	case RoleAdmin, RoleMember, RoleRestricted:
		return nil
	}
	return fmt.Errorf("%w: %s", ErrInvalidRole, role)
}

// CreateSpace 创建空间并把创建者立为 admin。当前版本一个用户只允许加入
// 一个家庭空间（个人空间不受限），避免家庭语义被稀释。
func CreateSpace(db *gorm.DB, userID uint, name string, spaceType string) (*Space, error) {
	if name == "" {
		return nil, errors.New("空间名称不能为空")
	}
	if spaceType == "" {
		spaceType = TypeFamily
	}
	if spaceType != TypeFamily && spaceType != TypePersonal {
		return nil, fmt.Errorf("无效的空间类型: %s", spaceType)
	}
	if spaceType == TypeFamily {
		var count int64
		if err := db.Model(&SpaceMember{}).
			Joins("JOIN spaces ON spaces.id = space_members.space_id").
			Where("space_members.user_id = ? AND space_members.left_at IS NULL AND spaces.type = ?", userID, TypeFamily).
			Count(&count).Error; err != nil {
			return nil, err
		}
		if count > 0 {
			return nil, ErrAlreadyInHome
		}
	}

	var space *Space
	err := db.Transaction(func(tx *gorm.DB) error {
		space = &Space{Name: name, Type: spaceType, CreatedBy: userID}
		if err := tx.Create(space).Error; err != nil {
			return err
		}
		member := SpaceMember{SpaceID: space.ID, UserID: userID, Role: RoleAdmin, JoinedAt: time.Now()}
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
		var existing SpaceMember
		err := tx.Where("space_id = ? AND user_id = ?", spaceID, userID).First(&existing).Error
		switch {
		case err == nil:
			if existing.LeftAt == nil {
				return ErrAlreadyInSpace
			}
			existing.LeftAt = nil
			existing.Role = role
			existing.JoinedAt = time.Now()
			if err := tx.Save(&existing).Error; err != nil {
				return err
			}
			member = &existing
			return nil
		case errors.Is(err, gorm.ErrRecordNotFound):
			member = &SpaceMember{SpaceID: spaceID, UserID: userID, Role: role, JoinedAt: time.Now()}
			return tx.Create(member).Error
		default:
			return err
		}
	})
	if err != nil {
		return nil, err
	}
	return member, nil
}

// MemberPatch 是成员资料与角色的可更新字段（nil = 不动）。
type MemberPatch struct {
	Role        *string
	Permissions *string
	Nickname    *string
	AvatarPath  *string
	Birthday    *time.Time
	Phone       *string
}

// UpdateMember 更新成员资料/角色。角色从 admin 改走时做「最后一名管理员」守卫。
func UpdateMember(db *gorm.DB, spaceID uint, memberID uint, patch MemberPatch) (*SpaceMember, error) {
	if patch.Role != nil {
		if err := validRole(*patch.Role); err != nil {
			return nil, err
		}
	}
	var member *SpaceMember
	err := db.Transaction(func(tx *gorm.DB) error {
		var existing SpaceMember
		if err := tx.Where("id = ? AND space_id = ? AND left_at IS NULL", memberID, spaceID).First(&existing).Error; err != nil {
			return ErrSpaceNotFound
		}
		if patch.Role != nil && existing.Role == RoleAdmin && *patch.Role != RoleAdmin {
			count, err := ActiveAdminCount(tx, spaceID)
			if err != nil {
				return err
			}
			if count <= 1 {
				return ErrLastAdmin
			}
		}
		updates := map[string]interface{}{}
		if patch.Role != nil {
			updates["role"] = *patch.Role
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

// RemoveMember 软删除成员（写 left_at）。最后一个管理员不可移除。
func RemoveMember(db *gorm.DB, spaceID uint, memberID uint) error {
	return db.Transaction(func(tx *gorm.DB) error {
		var existing SpaceMember
		if err := tx.Where("id = ? AND space_id = ? AND left_at IS NULL", memberID, spaceID).First(&existing).Error; err != nil {
			return ErrSpaceNotFound
		}
		if existing.Role == RoleAdmin {
			count, err := ActiveAdminCount(tx, spaceID)
			if err != nil {
				return err
			}
			if count <= 1 {
				return ErrLastAdmin
			}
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
