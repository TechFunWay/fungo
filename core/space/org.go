// org.go 是「组织模式」的数据模型与权限解析：组织下面有部门（树）、岗位与成员，
// 权限可以设在组织、部门、岗位、用户四层，解析顺序为
//
//	用户覆盖 > 岗位 > 部门（含祖先继承）> 组织默认；
//	最终结果再与组织权限取交集（组织没有的能力，下面任何人都不能有）。
//
// 组织管理员每组织唯一，管理者可以有多个；超级管理员由 core/user 保证唯一，
// 它可以跨组织管理，但不会改变各组织自己的权限边界。
package space

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TechFunWay/fungo/core/authz"
	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/logger"
	"github.com/TechFunWay/fungo/core/sysconfig"

	"gorm.io/gorm"
)

// positionCodePattern 与 iam 的岗位编码口径一致：小写字母开头，2–32 位。
var positionCodePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,31}$`)

// MultiOrgKey 是「是否支持多组织」的 sysconfig 键（系统作用域）。
// 默认开启，保持老部署可以建多个空间；超级管理员可以关掉。
const MultiOrgKey = "org_multi_enabled"

// maxDepartmentDepth 是部门树的最大层数（根为第 1 层）。
const maxDepartmentDepth = 10

// orgAdminSlot 返回组织管理员唯一槽位值 1；普通成员存 NULL。
func orgAdminSlot() *int {
	value := 1
	return &value
}

func slotForRole(role string) *int {
	if role == RoleAdmin {
		return orgAdminSlot()
	}
	return nil
}

// isOrgAdminSlotViolation 判断错误是否来自组织管理员唯一槽位。
func isOrgAdminSlotViolation(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "org_admin_slot") || strings.Contains(message, "idx_space_org_admin")
}

// 部门域错误。
var (
	ErrMultiOrgDisabled   = errors.New("当前部署未开启多组织，只能有一个组织，且只有超级管理员能创建")
	ErrMultiOrgInUse      = errors.New("还存在多个组织，不能关闭多组织")
	ErrDepartmentNotFound = errors.New("部门不存在")
	ErrPositionNotFound   = errors.New("岗位不存在")
	ErrDepartmentInUse    = errors.New("部门下还有子部门、成员或岗位，先清空再删")
	ErrPositionInUse      = errors.New("岗位上还有成员，先把成员移出再删")
	ErrDepartmentCycle    = errors.New("部门层级不能成环")
	ErrDepartmentTooDeep  = errors.New("部门层级过深（最多 10 层）")
	ErrDepartmentExists   = errors.New("同一上级下已有同名部门")
	ErrPositionExists     = errors.New("岗位编码已存在")
	ErrOrgNotConfigured   = errors.New("组织权限矩阵未配置：先调用 space.Configure(authz.New(...))")
	// ErrInvalidInput / ErrInvalidCaps 是「用户输入不合法」，HTTP 层必须回 400，
	// 不能和数据库故障一起被当成 500。
	ErrInvalidInput = errors.New("参数不合法")
	ErrInvalidCaps  = errors.New("权限配置不合法")
)

// Department 是组织下的部门节点。ParentID 为 0 表示组织直属部门。
// Caps 是该部门自己的权限；子部门会继承祖先部门的权限（并集）。
type Department struct {
	ID        uint      `gorm:"primarykey" json:"id"`
	SpaceID   uint      `gorm:"not null;index;uniqueIndex:idx_dept_name" json:"space_id"`
	ParentID  uint      `gorm:"not null;default:0;index;uniqueIndex:idx_dept_name" json:"parent_id"`
	Name      string    `gorm:"size:60;not null;uniqueIndex:idx_dept_name" json:"name"`
	Caps      string    `gorm:"type:text" json:"-"`
	Sort      int       `gorm:"not null;default:0" json:"sort"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// TableName 固定表名。
func (Department) TableName() string { return "space_departments" }

// Position 是组织下的岗位。DepartmentID 为 0 表示组织直属岗位。
// 岗位权限优先于部门权限：成员挂了岗位后，部门那一层不再参与解析。
type Position struct {
	ID           uint      `gorm:"primarykey" json:"id"`
	SpaceID      uint      `gorm:"not null;index;uniqueIndex:idx_pos_code" json:"space_id"`
	DepartmentID uint      `gorm:"not null;default:0;index" json:"department_id"`
	Code         string    `gorm:"size:40;not null;uniqueIndex:idx_pos_code" json:"code"`
	Name         string    `gorm:"size:60;not null" json:"name"`
	Caps         string    `gorm:"type:text" json:"-"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// TableName 固定表名。
func (Position) TableName() string { return "space_positions" }

// DepartmentView / PositionView 是对外视图：能力键展开成数组。
type DepartmentView struct {
	Department
	Caps []string `json:"caps"`
}

// PositionView 是岗位视图。
type PositionView struct {
	Position
	Caps []string `json:"caps"`
}

// 权限来源标记：前端与排查日志都按这些值解释「这份能力是从哪一层来的」。
const (
	SourceSuper             = "super"
	SourceOrgAdmin          = "org_admin"
	SourceUser              = "user"
	SourcePosition          = "position"
	SourceDepartment        = "department"
	SourceOrgDefault        = "org"
	SourceRestricted        = "restricted"
	SourcePositionMissing   = "position_missing"
	SourceDepartmentMissing = "department_missing"
)

// OrgEffective 是一个成员在当前组织里的最终权限。
type OrgEffective struct {
	SpaceID      uint     `json:"space_id"`
	UserID       uint     `json:"user_id"`
	Role         string   `json:"role"`
	DepartmentID uint     `json:"department_id"`
	PositionID   uint     `json:"position_id"`
	Source       string   `json:"source"` // super / org_admin / user / position / department / org / restricted
	Caps         []string `json:"caps"`
}

var (
	orgMatrixMu sync.RWMutex
	orgMatrix   *authz.Matrix
)

// Configure 绑定组织权限解析用的能力矩阵，同时登记为进程默认矩阵。
// 应用通常只调用一次 iam.Configure 或本函数，二者共享同一份矩阵。
func Configure(m *authz.Matrix) {
	orgMatrixMu.Lock()
	orgMatrix = m
	orgMatrixMu.Unlock()
	authz.SetDefault(m)
}

// Matrix 返回组织权限矩阵：优先本包显式配置，其次进程默认矩阵。
func Matrix() *authz.Matrix {
	orgMatrixMu.RLock()
	m := orgMatrix
	orgMatrixMu.RUnlock()
	if m != nil {
		return m
	}
	return authz.Default()
}

func init() {
	sysconfig.RegisterConfig(sysconfig.ConfigDef{
		Key: MultiOrgKey, Scope: sysconfig.ScopeSystem, Type: sysconfig.TypeBool,
		Default: "true",
		Group:   "组织", Sort: 140, Label: "支持多组织",
		Description: "关闭后整个部署只能有一个组织，且只有超级管理员能创建",
	})
}

// MultiOrgEnabled 读多组织开关；没配置过时默认开启（保持老部署行为）。
func MultiOrgEnabled(db *gorm.DB) (bool, error) {
	raw, err := sysconfig.GetConfig(db, MultiOrgKey, 0)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return true, nil
		}
		return false, err
	}
	value := strings.TrimSpace(strings.ToLower(raw))
	return value == "" || value == "true" || value == "1", nil
}

// SetMultiOrg 由超级管理员调用。关掉之前必须只剩一个组织。
func SetMultiOrg(db *gorm.DB, enabled bool) error {
	if !enabled {
		var count int64
		if err := db.Model(&Space{}).Where("type = ?", TypeOrganization).Count(&count).Error; err != nil {
			return err
		}
		if count > 1 {
			return ErrMultiOrgInUse
		}
	}
	return sysconfig.UpdateConfig(db, MultiOrgKey, strconv.FormatBool(enabled), 0)
}

// SetOrgCaps 设置组织级权限（能力天花板 + 未设下层时的默认权限）。
func SetOrgCaps(db *gorm.DB, spaceID uint, caps []string) error {
	m := Matrix()
	if m == nil {
		return ErrOrgNotConfigured
	}
	encoded, err := m.Encode(caps)
	if err != nil {
		return fmt.Errorf("%w：%v", ErrInvalidCaps, err)
	}
	res := db.Model(&Space{}).Where("id = ?", spaceID).Update("permissions", encoded)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrSpaceNotFound
	}
	return nil
}

// OrgCaps 读组织权限；空串（老数据）按「全部能力」处理。
func OrgCaps(db *gorm.DB, spaceID uint) ([]string, error) {
	m := Matrix()
	if m == nil {
		return nil, ErrOrgNotConfigured
	}
	var row Space
	if err := db.Select("id", "permissions").First(&row, spaceID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrSpaceNotFound
		}
		return nil, err
	}
	return orgCapsFromRaw(m, row.Permissions), nil
}

// ListOrgsForUser 返回用户仍在其中的组织。ListSpacesForUser 会连家庭、个人
// 空间一起返回，组织管理页要的只是 type=organization 的那部分。
func ListOrgsForUser(db *gorm.DB, userID uint) ([]SpaceView, error) {
	var rows []SpaceView
	err := db.Table("spaces").
		Select("spaces.*, space_members.role as role").
		Joins("JOIN space_members ON space_members.space_id = spaces.id").
		Where("space_members.user_id = ? AND space_members.left_at IS NULL AND spaces.type = ?", userID, TypeOrganization).
		Order("spaces.id ASC").
		Scan(&rows).Error
	return rows, err
}

// ListOrgs 返回全部组织，供超级管理员跨组织管理。Role 是当前用户在组织里的
// 角色，不是成员时为空串——界面据此说明「以超级管理员身份进入」。
func ListOrgs(db *gorm.DB, userID uint) ([]SpaceView, error) {
	var rows []SpaceView
	err := db.Table("spaces").
		Select("spaces.*, COALESCE(space_members.role, '') as role").
		Joins("LEFT JOIN space_members ON space_members.space_id = spaces.id AND space_members.user_id = ? AND space_members.left_at IS NULL", userID).
		Where("spaces.type = ?", TypeOrganization).
		Order("spaces.id ASC").
		Scan(&rows).Error
	return rows, err
}

func orgCapsFromRaw(m *authz.Matrix, raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return m.Keys()
	}
	return decodeCaps(m, raw)
}

// ResolveOrgCaps 解析成员在组织里的最终权限。
func ResolveOrgCaps(db *gorm.DB, spaceID, userID uint, globalRole string, globalSuper bool) (OrgEffective, error) {
	m := Matrix()
	if m == nil {
		return OrgEffective{}, ErrOrgNotConfigured
	}
	if userID == 0 {
		return OrgEffective{}, ErrNotMember
	}
	var sp Space
	if err := db.Select("id", "permissions").First(&sp, spaceID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return OrgEffective{}, ErrSpaceNotFound
		}
		return OrgEffective{}, err
	}
	eff := OrgEffective{SpaceID: spaceID, UserID: userID, Caps: []string{}}

	var member SpaceMember
	err := db.Where("space_id = ? AND user_id = ? AND left_at IS NULL", spaceID, userID).First(&member).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return OrgEffective{}, err
	}
	hasMember := err == nil
	if hasMember {
		eff.Role = member.Role
		eff.DepartmentID = member.DepartmentID
		eff.PositionID = member.PositionID
	}

	// 超级管理员跨组织管理：不受组织权限上限约束（否则组织配错时没人能修）。
	if globalSuper || globalRole == "admin" {
		eff.Source = SourceSuper
		eff.Caps = m.Keys()
		// 超级管理员在作用域里恒为组织管理员：即使他是该组织的普通成员/
		// 管理者（甚至是受限成员），也不能因此被 RequireOrgAdmin 挡住。
		eff.Role = RoleAdmin
		return eff, nil
	}
	if !hasMember {
		return OrgEffective{}, ErrNotMember
	}

	org := orgCapsFromRaw(m, sp.Permissions)
	var chosen []string
	switch {
	case member.Role == RoleAdmin:
		chosen, eff.Source = org, SourceOrgAdmin
	case member.Role == RoleRestricted:
		chosen, eff.Source = []string{}, SourceRestricted
	default:
		if keys, explicit := m.ParseOverride(member.Permissions); explicit {
			chosen, eff.Source = keys, SourceUser
		} else if member.PositionID != 0 {
			position, err := getPosition(db, spaceID, member.PositionID)
			if err != nil {
				// 岗位被删/数据不一致时按空权限降级并记日志：不能因为一条脏引用
				// 让整个组织的成员都拿 500。
				logger.Warn("space: 组织 #%d 成员 #%d 的岗位 #%d 不可用: %v", spaceID, member.ID, member.PositionID, err)
				chosen, eff.Source = []string{}, SourcePositionMissing
			} else {
				chosen, eff.Source = decodeCaps(m, position.Caps), SourcePosition
			}
		} else if member.DepartmentID != 0 {
			keys, err := departmentCaps(db, m, spaceID, member.DepartmentID)
			if err != nil {
				logger.Warn("space: 组织 #%d 成员 #%d 的部门 #%d 不可用: %v", spaceID, member.ID, member.DepartmentID, err)
				chosen, eff.Source = []string{}, SourceDepartmentMissing
			} else {
				chosen, eff.Source = keys, SourceDepartment
			}
		} else {
			chosen, eff.Source = org, SourceOrgDefault
		}
	}
	eff.Caps = intersectCaps(m, chosen, org)
	return eff, nil
}

// departmentCaps 返回部门链（根 → 当前）的权限并集。
func departmentCaps(db *gorm.DB, m *authz.Matrix, spaceID, departmentID uint) ([]string, error) {
	seen := map[uint]bool{}
	merged := []string{}
	current := departmentID
	for current != 0 {
		if seen[current] {
			return nil, ErrDepartmentCycle
		}
		seen[current] = true
		var row Department
		if err := db.Where("id = ? AND space_id = ?", current, spaceID).First(&row).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, ErrDepartmentNotFound
			}
			return nil, err
		}
		merged = append(merged, decodeCaps(m, row.Caps)...)
		current = row.ParentID
	}
	return normalizeKnown(m, merged), nil
}

// decodeCaps 宽松解析能力 JSON：空串就是空集，脏键丢掉、认识的保留。
func decodeCaps(m *authz.Matrix, raw string) []string {
	if m == nil {
		return []string{}
	}
	return m.Decode(raw)
}

func normalizeKnown(m *authz.Matrix, keys []string) []string {
	if m == nil {
		return dedupeStrings(keys)
	}
	return m.KeepKnown(keys)
}

func intersectCaps(m *authz.Matrix, chosen, ceiling []string) []string {
	if m == nil {
		return dedupeStrings(chosen)
	}
	return m.Intersect(chosen, ceiling)
}

func dedupeStrings(keys []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(keys))
	for _, raw := range keys {
		key := strings.TrimSpace(raw)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, key)
	}
	return out
}

// ---- 部门 ----

// ListDepartments 返回组织的部门树（按 Sort、ID）。
func ListDepartments(db *gorm.DB, spaceID uint) ([]DepartmentView, error) {
	m := Matrix()
	var rows []Department
	if err := db.Where("space_id = ?", spaceID).Order("sort ASC, id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]DepartmentView, 0, len(rows))
	for _, row := range rows {
		out = append(out, DepartmentView{Department: row, Caps: decodeCaps(m, row.Caps)})
	}
	return out, nil
}

// CreateDepartment 新建部门；parentID 为 0 表示组织直属。
func CreateDepartment(db *gorm.DB, spaceID, parentID uint, name string, caps []string, sort int) (DepartmentView, error) {
	m := Matrix()
	if m == nil {
		return DepartmentView{}, ErrOrgNotConfigured
	}
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 60 {
		return DepartmentView{}, fmt.Errorf("%w：部门名称不能为空且不超过 60 字", ErrInvalidInput)
	}
	if parentID != 0 {
		if err := ensureDepartment(db, spaceID, parentID); err != nil {
			return DepartmentView{}, err
		}
		depth, err := departmentDepth(db, spaceID, parentID)
		if err != nil {
			return DepartmentView{}, err
		}
		if depth >= maxDepartmentDepth {
			return DepartmentView{}, ErrDepartmentTooDeep
		}
	}
	encoded, err := m.Encode(caps)
	if err != nil {
		return DepartmentView{}, fmt.Errorf("%w：%v", ErrInvalidCaps, err)
	}
	row := Department{SpaceID: spaceID, ParentID: parentID, Name: name, Caps: encoded, Sort: sort}
	if err := db.Create(&row).Error; err != nil {
		if database.IsUniqueViolation(err) {
			return DepartmentView{}, ErrDepartmentExists
		}
		return DepartmentView{}, err
	}
	return DepartmentView{Department: row, Caps: decodeCaps(m, row.Caps)}, nil
}

// UpdateDepartment 改名、换父级或改权限；换父级时拒绝成环与过深。
func UpdateDepartment(db *gorm.DB, spaceID, id uint, name *string, parentID *uint, caps *[]string, sort *int) (DepartmentView, error) {
	m := Matrix()
	if m == nil {
		return DepartmentView{}, ErrOrgNotConfigured
	}
	var row Department
	if err := db.Where("id = ? AND space_id = ?", id, spaceID).First(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return DepartmentView{}, ErrDepartmentNotFound
		}
		return DepartmentView{}, err
	}
	updates := map[string]interface{}{}
	if name != nil {
		value := strings.TrimSpace(*name)
		if value == "" || len([]rune(value)) > 60 {
			return DepartmentView{}, fmt.Errorf("%w：部门名称不能为空且不超过 60 字", ErrInvalidInput)
		}
		updates["name"] = value
	}
	if parentID != nil {
		if *parentID != 0 {
			if *parentID == id {
				return DepartmentView{}, ErrDepartmentCycle
			}
			if err := ensureDepartment(db, spaceID, *parentID); err != nil {
				return DepartmentView{}, err
			}
			if err := ensureNotDescendant(db, spaceID, id, *parentID); err != nil {
				return DepartmentView{}, err
			}
		}
		// 移动子树后总深度不能超过上限：父级深度 + 子树高度。
		parentDepth := 0
		if *parentID != 0 {
			depth, err := departmentDepth(db, spaceID, *parentID)
			if err != nil {
				return DepartmentView{}, err
			}
			parentDepth = depth
		}
		height, err := departmentSubtreeHeight(db, spaceID, id)
		if err != nil {
			return DepartmentView{}, err
		}
		if parentDepth+height > maxDepartmentDepth {
			return DepartmentView{}, ErrDepartmentTooDeep
		}
		updates["parent_id"] = *parentID
	}
	if sort != nil {
		updates["sort"] = *sort
	}
	if caps != nil {
		encoded, err := m.Encode(*caps)
		if err != nil {
			return DepartmentView{}, fmt.Errorf("%w：%v", ErrInvalidCaps, err)
		}
		updates["caps"] = encoded
	}
	if len(updates) > 0 {
		if err := db.Model(&Department{}).Where("id = ?", id).Updates(updates).Error; err != nil {
			if database.IsUniqueViolation(err) {
				return DepartmentView{}, ErrDepartmentExists
			}
			return DepartmentView{}, err
		}
	}
	if err := db.First(&row, id).Error; err != nil {
		return DepartmentView{}, err
	}
	return DepartmentView{Department: row, Caps: decodeCaps(m, row.Caps)}, nil
}

// DeleteDepartment 删除部门：有子部门、成员或岗位时拒绝。
func DeleteDepartment(db *gorm.DB, spaceID, id uint) error {
	var dept Department
	if err := db.Where("id = ? AND space_id = ?", id, spaceID).First(&dept).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrDepartmentNotFound
		}
		return err
	}
	var children int64
	if err := db.Model(&Department{}).Where("space_id = ? AND parent_id = ?", spaceID, id).Count(&children).Error; err != nil {
		return err
	}
	var members int64
	if err := db.Model(&SpaceMember{}).Where("space_id = ? AND department_id = ? AND left_at IS NULL", spaceID, id).Count(&members).Error; err != nil {
		return err
	}
	var positions int64
	if err := db.Model(&Position{}).Where("space_id = ? AND department_id = ?", spaceID, id).Count(&positions).Error; err != nil {
		return err
	}
	if children > 0 || members > 0 || positions > 0 {
		return ErrDepartmentInUse
	}
	return db.Delete(&Department{}, id).Error
}

func ensureDepartment(db *gorm.DB, spaceID, id uint) error {
	var count int64
	if err := db.Model(&Department{}).Where("id = ? AND space_id = ?", id, spaceID).Count(&count).Error; err != nil {
		return err
	}
	if count == 0 {
		return ErrDepartmentNotFound
	}
	return nil
}

// ensureNotDescendant 防止把部门挂到自己的子孙下面。
func ensureNotDescendant(db *gorm.DB, spaceID, id, newParent uint) error {
	current := newParent
	depth := 0
	for current != 0 {
		if current == id {
			return ErrDepartmentCycle
		}
		depth++
		if depth > maxDepartmentDepth {
			return ErrDepartmentTooDeep
		}
		var row Department
		if err := db.Select("id", "parent_id").Where("id = ? AND space_id = ?", current, spaceID).First(&row).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrDepartmentNotFound
			}
			return err
		}
		current = row.ParentID
	}
	return nil
}

// departmentDepth 返回节点自身深度（根为 1）；成环或超深直接报错。
func departmentDepth(db *gorm.DB, spaceID, id uint) (int, error) {
	depth := 0
	seen := map[uint]bool{}
	current := id
	for current != 0 {
		if seen[current] {
			return 0, ErrDepartmentCycle
		}
		seen[current] = true
		depth++
		if depth > maxDepartmentDepth {
			return 0, ErrDepartmentTooDeep
		}
		var row Department
		if err := db.Select("id", "parent_id").Where("id = ? AND space_id = ?", current, spaceID).First(&row).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return 0, ErrDepartmentNotFound
			}
			return 0, err
		}
		current = row.ParentID
	}
	return depth, nil
}

// departmentSubtreeHeight 返回以 id 为根的子树高度（只有自己时为 1）。
// 部门量级很小，直接一次取全表在内存里算，避免递归 SQL 的方言差异。
func departmentSubtreeHeight(db *gorm.DB, spaceID, id uint) (int, error) {
	var rows []Department
	if err := db.Select("id", "parent_id").Where("space_id = ?", spaceID).Find(&rows).Error; err != nil {
		return 0, err
	}
	children := make(map[uint][]uint, len(rows))
	for _, row := range rows {
		children[row.ParentID] = append(children[row.ParentID], row.ID)
	}
	seen := map[uint]bool{}
	var walk func(uint) int
	walk = func(node uint) int {
		if seen[node] {
			return 0 // 脏数据成环时不再深入
		}
		seen[node] = true
		height := 1
		for _, child := range children[node] {
			if h := walk(child) + 1; h > height {
				height = h
			}
		}
		return height
	}
	return walk(id), nil
}

// ---- 岗位 ----

// ListPositions 返回组织岗位。
func ListPositions(db *gorm.DB, spaceID uint) ([]PositionView, error) {
	m := Matrix()
	var rows []Position
	if err := db.Where("space_id = ?", spaceID).Order("id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]PositionView, 0, len(rows))
	for _, row := range rows {
		out = append(out, PositionView{Position: row, Caps: decodeCaps(m, row.Caps)})
	}
	return out, nil
}

// CreatePosition 新建岗位；编码在组织内唯一。
func CreatePosition(db *gorm.DB, spaceID, departmentID uint, code, name string, caps []string) (PositionView, error) {
	m := Matrix()
	if m == nil {
		return PositionView{}, ErrOrgNotConfigured
	}
	code = strings.TrimSpace(code)
	name = strings.TrimSpace(name)
	if !positionCodePattern.MatchString(code) {
		return PositionView{}, fmt.Errorf("%w：岗位编码不合法（小写字母开头，仅字母数字下划线与短横线，2–32 位）", ErrInvalidInput)
	}
	if name == "" || len([]rune(name)) > 60 {
		return PositionView{}, fmt.Errorf("%w：岗位名称不能为空且不超过 60 字", ErrInvalidInput)
	}
	if departmentID != 0 {
		if err := ensureDepartment(db, spaceID, departmentID); err != nil {
			return PositionView{}, err
		}
	}
	encoded, err := m.Encode(caps)
	if err != nil {
		return PositionView{}, fmt.Errorf("%w：%v", ErrInvalidCaps, err)
	}
	row := Position{SpaceID: spaceID, DepartmentID: departmentID, Code: code, Name: name, Caps: encoded}
	if err := db.Create(&row).Error; err != nil {
		if database.IsUniqueViolation(err) {
			return PositionView{}, ErrPositionExists
		}
		return PositionView{}, err
	}
	return PositionView{Position: row, Caps: decodeCaps(m, row.Caps)}, nil
}

// UpdatePosition 改名、换部门或改权限；编码不可改。
func UpdatePosition(db *gorm.DB, spaceID, id uint, name *string, departmentID *uint, caps *[]string) (PositionView, error) {
	m := Matrix()
	if m == nil {
		return PositionView{}, ErrOrgNotConfigured
	}
	var row Position
	if err := db.Where("id = ? AND space_id = ?", id, spaceID).First(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return PositionView{}, ErrPositionNotFound
		}
		return PositionView{}, err
	}
	updates := map[string]interface{}{}
	if name != nil {
		value := strings.TrimSpace(*name)
		if value == "" || len([]rune(value)) > 60 {
			return PositionView{}, fmt.Errorf("%w：岗位名称不能为空且不超过 60 字", ErrInvalidInput)
		}
		updates["name"] = value
	}
	if departmentID != nil {
		if *departmentID != 0 {
			if err := ensureDepartment(db, spaceID, *departmentID); err != nil {
				return PositionView{}, err
			}
		}
		updates["department_id"] = *departmentID
	}
	if caps != nil {
		encoded, err := m.Encode(*caps)
		if err != nil {
			return PositionView{}, fmt.Errorf("%w：%v", ErrInvalidCaps, err)
		}
		updates["caps"] = encoded
	}
	if len(updates) > 0 {
		if err := db.Model(&Position{}).Where("id = ?", id).Updates(updates).Error; err != nil {
			return PositionView{}, err
		}
	}
	if err := db.First(&row, id).Error; err != nil {
		return PositionView{}, err
	}
	return PositionView{Position: row, Caps: decodeCaps(m, row.Caps)}, nil
}

// DeletePosition 删除岗位：还有成员时拒绝。
func DeletePosition(db *gorm.DB, spaceID, id uint) error {
	var row Position
	if err := db.Where("id = ? AND space_id = ?", id, spaceID).First(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrPositionNotFound
		}
		return err
	}
	var members int64
	if err := db.Model(&SpaceMember{}).Where("space_id = ? AND position_id = ? AND left_at IS NULL", spaceID, id).Count(&members).Error; err != nil {
		return err
	}
	if members > 0 {
		return ErrPositionInUse
	}
	return db.Delete(&Position{}, id).Error
}

func getPosition(db *gorm.DB, spaceID, id uint) (*Position, error) {
	var row Position
	if err := db.Where("id = ? AND space_id = ?", id, spaceID).First(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrPositionNotFound
		}
		return nil, err
	}
	return &row, nil
}

func ensurePosition(db *gorm.DB, spaceID, id uint) error {
	_, err := getPosition(db, spaceID, id)
	return err
}

// ---- 组织管理员 ----

// ActiveOrgAdmin 返回组织当前在册的管理员；没有时返回 (nil, nil)。
func ActiveOrgAdmin(db *gorm.DB, spaceID uint) (*SpaceMember, error) {
	var member SpaceMember
	err := db.Where("space_id = ? AND role = ? AND left_at IS NULL", spaceID, RoleAdmin).First(&member).Error
	if err == nil {
		return &member, nil
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return nil, err
}

// TransferOrgAdmin 把组织管理员移交给另一个在册成员（原管理员降为管理者）。
func TransferOrgAdmin(db *gorm.DB, spaceID, newMemberID uint) error {
	return db.Transaction(func(tx *gorm.DB) error {
		var next SpaceMember
		if err := tx.Where("id = ? AND space_id = ? AND left_at IS NULL", newMemberID, spaceID).First(&next).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrSpaceNotFound
			}
			return err
		}
		current, err := ActiveOrgAdmin(tx, spaceID)
		if err != nil {
			return err
		}
		if current != nil && current.ID == next.ID {
			return nil
		}
		if current != nil {
			if err := tx.Model(&SpaceMember{}).Where("id = ?", current.ID).
				Updates(map[string]interface{}{"role": RoleManager, "org_admin_slot": nil}).Error; err != nil {
				return err
			}
		}
		if err := tx.Model(&SpaceMember{}).Where("id = ?", next.ID).
			Updates(map[string]interface{}{"role": RoleAdmin, "org_admin_slot": 1}).Error; err != nil {
			if isOrgAdminSlotViolation(err) {
				return ErrOrgAdminExists
			}
			return err
		}
		return nil
	})
}

// NormalizeOrgAdmins 是启动期的旧数据归一：每组织只保留一个管理员
// （ID 最小的在册管理员），其余降为管理者；没有管理员但有成员时，
// 把最早加入的成员提升为管理员，避免组织无人可管。
func NormalizeOrgAdmins(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		var spaces []Space
		if err := tx.Select("id").Find(&spaces).Error; err != nil {
			return err
		}
		for _, sp := range spaces {
			// 先清空本组织所有槽位，避免旧数据里多个 1 撞唯一索引。
			if err := tx.Model(&SpaceMember{}).Where("space_id = ?", sp.ID).
				Update("org_admin_slot", nil).Error; err != nil {
				return err
			}
			var admins []SpaceMember
			if err := tx.Where("space_id = ? AND role = ? AND left_at IS NULL", sp.ID, RoleAdmin).
				Order("id ASC").Find(&admins).Error; err != nil {
				return err
			}
			var keeperID uint
			switch {
			case len(admins) > 0:
				keeperID = admins[0].ID
				if len(admins) > 1 {
					ids := make([]uint, 0, len(admins)-1)
					for _, admin := range admins[1:] {
						ids = append(ids, admin.ID)
					}
					if err := tx.Model(&SpaceMember{}).Where("id IN ?", ids).Update("role", RoleManager).Error; err != nil {
						return err
					}
					logger.Warn("space: 组织 #%d 有 %d 个管理员，已保留 #%d，其余降为管理者", sp.ID, len(admins), keeperID)
				}
			default:
				var first SpaceMember
				err := tx.Where("space_id = ? AND left_at IS NULL", sp.ID).Order("id ASC").First(&first).Error
				if errors.Is(err, gorm.ErrRecordNotFound) {
					continue
				}
				if err != nil {
					return err
				}
				if err := tx.Model(&SpaceMember{}).Where("id = ?", first.ID).Update("role", RoleAdmin).Error; err != nil {
					return err
				}
				keeperID = first.ID
				logger.Warn("space: 组织 #%d 没有管理员，已把成员 #%d 提升为管理员", sp.ID, keeperID)
			}
			if err := tx.Model(&SpaceMember{}).Where("id = ?", keeperID).
				Update("org_admin_slot", 1).Error; err != nil {
				return err
			}
		}
		return nil
	})
}
