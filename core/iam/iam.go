// Package iam 是「用户与权限」域模块：岗位（角色）、用户-岗位分配、用户级权限覆盖，
// 以及把最终能力写进 authz 上下文的解析中间件。
//
// 与 core/user 的分工（刻意不重复造轮子）：
//   - 注册、登录、退出、改密、飞牛身份：core/user 的 /api/auth/*；
//   - 用户列表、建号、启停、重置密码、删除：core/user 的 /api/users（管理员）；
//   - 本包负责剩下的那一半：岗位（角色）管理、用户挂岗位、按用户覆盖能力、
//     「我的权限」与 /api/iam/users 的用户+岗位合并视图。
//
// 用法（init 或 main 里，必须早于 server.Run）：
//
//	matrix, _ := authz.New(authz.Options{
//	    Modules:      []authz.Module{{Module: "bill", Label: "账单", Actions: ...}},
//	    RoleDefaults: map[string][]string{"user": {"bill:view"}},
//	    SuperRoles:   []string{"admin"},
//	})
//	iam.Configure(matrix)
//
// 然后在需要业务权限的路由组上挂解析中间件，守卫继续用 authz：
//
//	api.Use(iam.Middleware(db))
//	api.POST("/bills", matrix.Require("bill:create"), handler)
//
// 权限判定顺序：全局管理员/超管角色 → 用户级覆盖 → 岗位并集 → 角色默认。
// 用户没有挂任何岗位时与旧行为完全一致（跟随 authz 角色默认），所以老应用
// 引入本包不会突然把人锁在门外。
package iam

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/TechFunWay/fungo/core/authz"
	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/feature"
	"github.com/TechFunWay/fungo/core/logger"
	"github.com/TechFunWay/fungo/core/model"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Role 是一个岗位（角色）。Caps 是能力键的 JSON 数组文本，只经本包读写。
type Role struct {
	ID          uint      `gorm:"primarykey" json:"id"`
	Code        string    `gorm:"size:40;not null;uniqueIndex" json:"code"`
	Name        string    `gorm:"size:60;not null" json:"name"`
	Description string    `gorm:"size:200" json:"description"`
	Caps        string    `gorm:"type:text;not null" json:"-"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// TableName 固定表名。
func (Role) TableName() string { return "iam_roles" }

// UserRole 是用户与岗位的多对多关系。
type UserRole struct {
	ID        uint      `gorm:"primarykey" json:"id"`
	UserID    uint      `gorm:"not null;uniqueIndex:idx_iam_user_role" json:"user_id"`
	RoleID    uint      `gorm:"not null;uniqueIndex:idx_iam_user_role" json:"role_id"`
	CreatedAt time.Time `json:"created_at"`
}

// TableName 固定表名。
func (UserRole) TableName() string { return "iam_user_roles" }

// UserCaps 是用户级权限覆盖。没有行 = 跟随岗位；Caps 为 "[]" = 显式零权限。
type UserCaps struct {
	ID        uint      `gorm:"primarykey" json:"id"`
	UserID    uint      `gorm:"not null;uniqueIndex" json:"user_id"`
	Caps      string    `gorm:"type:text;not null" json:"-"`
	UpdatedAt time.Time `json:"updated_at"`
}

// TableName 固定表名。
func (UserCaps) TableName() string { return "iam_user_caps" }

// RoleView 是岗位的对外视图（能力键展开成数组，带挂载人数）。
type RoleView struct {
	ID          uint      `json:"id"`
	Code        string    `json:"code"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Caps        []string  `json:"caps"`
	UserCount   int64     `json:"user_count"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// RoleInput 是新建岗位的输入。
type RoleInput struct {
	Code        string
	Name        string
	Description string
	Caps        []string
}

// Effective 是某用户最终的权限解析结果。
type Effective struct {
	UserID uint       `json:"user_id"`
	Super  bool       `json:"super"`
	Source string     `json:"source"` // super / override / roles / default
	Roles  []RoleView `json:"roles"`
	Caps   []string   `json:"caps"`
}

// 业务错误：HTTP 层按类型映射状态码，服务层调用方也能判别。
var (
	ErrNotConfigured = errors.New("权限矩阵未配置：先调用 iam.Configure(authz.New(...))")
	ErrRoleNotFound  = errors.New("岗位不存在")
	ErrRoleExists    = errors.New("岗位编码已存在")
	ErrRoleInUse     = errors.New("岗位还有成员，先把成员移出再删除")
	ErrUserNotFound  = errors.New("用户不存在")
	ErrInvalid       = errors.New("参数不合法")
)

var codePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,31}$`)

var (
	cfgMu  sync.RWMutex
	matrix *authz.Matrix
)

// Configure 绑定本应用的能力矩阵。必须早于请求处理；重复调用以最后一次为准。
func Configure(m *authz.Matrix) {
	cfgMu.Lock()
	matrix = m
	cfgMu.Unlock()
}

// Matrix 返回当前绑定的能力矩阵（未配置时为 nil）。
func Matrix() *authz.Matrix {
	cfgMu.RLock()
	defer cfgMu.RUnlock()
	return matrix
}

// ListRoles 列出全部岗位，按 ID 升序。
func ListRoles(db *gorm.DB) ([]RoleView, error) {
	m := Matrix()
	var rows []Role
	if err := db.Order("id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	counts, err := roleUserCounts(db)
	if err != nil {
		return nil, err
	}
	out := make([]RoleView, 0, len(rows))
	for _, row := range rows {
		out = append(out, roleView(m, row, counts[row.ID]))
	}
	return out, nil
}

// CreateRole 新建岗位；编码不可重复、能力键必须都在矩阵里。
func CreateRole(db *gorm.DB, in RoleInput) (RoleView, error) {
	m := Matrix()
	if m == nil {
		return RoleView{}, ErrNotConfigured
	}
	code := strings.TrimSpace(in.Code)
	name := strings.TrimSpace(in.Name)
	if !codePattern.MatchString(code) {
		return RoleView{}, fmt.Errorf("%w：岗位编码不合法（小写字母开头，仅字母数字下划线与短横线，2–32 位）", ErrInvalid)
	}
	if name == "" || len([]rune(name)) > 60 {
		return RoleView{}, fmt.Errorf("%w：岗位名称不能为空且不超过 60 字", ErrInvalid)
	}
	description := strings.TrimSpace(in.Description)
	if len([]rune(description)) > 200 {
		return RoleView{}, fmt.Errorf("%w：岗位说明不超过 200 字", ErrInvalid)
	}
	encoded, err := m.Encode(in.Caps)
	if err != nil {
		return RoleView{}, fmt.Errorf("%w：%v", ErrInvalid, err)
	}
	row := Role{Code: code, Name: name, Description: description, Caps: encoded}
	if err := db.Create(&row).Error; err != nil {
		if isDuplicateError(err) {
			return RoleView{}, ErrRoleExists
		}
		return RoleView{}, err
	}
	return roleView(m, row, 0), nil
}

// UpdateRole 只改名称与说明；编码是稳定标识，不允许改。
func UpdateRole(db *gorm.DB, id uint, name, description *string) (RoleView, error) {
	m := Matrix()
	var row Role
	if err := db.First(&row, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return RoleView{}, ErrRoleNotFound
		}
		return RoleView{}, err
	}
	updates := map[string]interface{}{}
	if name != nil {
		value := strings.TrimSpace(*name)
		if value == "" || len([]rune(value)) > 60 {
			return RoleView{}, fmt.Errorf("%w：岗位名称不能为空且不超过 60 字", ErrInvalid)
		}
		updates["name"] = value
	}
	if description != nil {
		value := strings.TrimSpace(*description)
		if len([]rune(value)) > 200 {
			return RoleView{}, fmt.Errorf("%w：岗位说明不超过 200 字", ErrInvalid)
		}
		updates["description"] = value
	}
	if len(updates) > 0 {
		if err := db.Model(&Role{}).Where("id = ?", id).Updates(updates).Error; err != nil {
			return RoleView{}, err
		}
	}
	if err := db.First(&row, id).Error; err != nil {
		return RoleView{}, err
	}
	count, _ := roleUserCount(db, id)
	return roleView(m, row, count), nil
}

// SetRoleCaps 覆盖岗位的能力集合。
func SetRoleCaps(db *gorm.DB, id uint, caps []string) (RoleView, error) {
	m := Matrix()
	if m == nil {
		return RoleView{}, ErrNotConfigured
	}
	encoded, err := m.Encode(caps)
	if err != nil {
		return RoleView{}, fmt.Errorf("%w：%v", ErrInvalid, err)
	}
	res := db.Model(&Role{}).Where("id = ?", id).Update("caps", encoded)
	if res.Error != nil {
		return RoleView{}, res.Error
	}
	if res.RowsAffected == 0 {
		return RoleView{}, ErrRoleNotFound
	}
	var row Role
	if err := db.First(&row, id).Error; err != nil {
		return RoleView{}, err
	}
	count, _ := roleUserCount(db, id)
	return roleView(m, row, count), nil
}

// DeleteRole 删除岗位；还有成员时拒绝，避免静默收回权限。
func DeleteRole(db *gorm.DB, id uint) error {
	var row Role
	if err := db.First(&row, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrRoleNotFound
		}
		return err
	}
	count, err := roleUserCount(db, id)
	if err != nil {
		return err
	}
	if count > 0 {
		return ErrRoleInUse
	}
	return db.Delete(&Role{}, id).Error
}

// AssignRoles 用给定岗位集合替换用户的岗位（空集合表示不挂任何岗位）。
func AssignRoles(db *gorm.DB, userID uint, roleIDs []uint) error {
	if err := ensureUser(db, userID); err != nil {
		return err
	}
	ids := dedupeIDs(roleIDs)
	if len(ids) > 0 {
		var count int64
		if err := db.Model(&Role{}).Where("id IN ?", ids).Count(&count).Error; err != nil {
			return err
		}
		if count != int64(len(ids)) {
			return ErrRoleNotFound
		}
	}
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("user_id = ?", userID).Delete(&UserRole{}).Error; err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		rows := make([]UserRole, 0, len(ids))
		for _, roleID := range ids {
			rows = append(rows, UserRole{UserID: userID, RoleID: roleID})
		}
		return tx.Create(&rows).Error
	})
}

// UserRoles 返回用户已挂的岗位（按岗位 ID 升序）。
func UserRoles(db *gorm.DB, userID uint) ([]RoleView, error) {
	var rows []Role
	err := db.Table("iam_roles").
		Joins("JOIN iam_user_roles ON iam_user_roles.role_id = iam_roles.id").
		Where("iam_user_roles.user_id = ?", userID).
		Order("iam_roles.id ASC").Find(&rows).Error
	if err != nil {
		return nil, err
	}
	m := Matrix()
	out := make([]RoleView, 0, len(rows))
	for _, row := range rows {
		out = append(out, roleView(m, row, 0))
	}
	return out, nil
}

// SetUserCaps 设置用户级覆盖；explicit=false 表示删除覆盖、回到跟随岗位。
func SetUserCaps(db *gorm.DB, userID uint, caps []string, explicit bool) error {
	if err := ensureUser(db, userID); err != nil {
		return err
	}
	if !explicit {
		return db.Where("user_id = ?", userID).Delete(&UserCaps{}).Error
	}
	m := Matrix()
	if m == nil {
		return ErrNotConfigured
	}
	encoded, err := m.Encode(caps)
	if err != nil {
		return fmt.Errorf("%w：%v", ErrInvalid, err)
	}
	row := UserCaps{UserID: userID, Caps: encoded, UpdatedAt: time.Now()}
	return db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "user_id"}},
		DoUpdates: clause.Assignments(map[string]interface{}{"caps": encoded, "updated_at": row.UpdatedAt}),
	}).Create(&row).Error
}

// GetUserCaps 读取用户级覆盖；explicit=false 表示没有覆盖。
func GetUserCaps(db *gorm.DB, userID uint) (caps []string, explicit bool, err error) {
	var row UserCaps
	if err := db.Where(map[string]interface{}{"user_id": userID}).First(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return decodeCaps(Matrix(), row.Caps), true, nil
}

// Resolve 计算用户的最终权限。
func Resolve(db *gorm.DB, userID uint, globalRole string) (Effective, error) {
	m := Matrix()
	if m == nil {
		return Effective{}, ErrNotConfigured
	}
	roles, err := UserRoles(db, userID)
	if err != nil {
		return Effective{}, err
	}
	out := Effective{UserID: userID, Roles: roles, Caps: []string{}}
	if globalRole == "admin" || m.IsSuperRole(globalRole) {
		out.Super = true
		out.Source = "super"
		out.Caps = m.Keys()
		return out, nil
	}
	override, explicit, err := GetUserCaps(db, userID)
	if err != nil {
		return Effective{}, err
	}
	if explicit {
		out.Source = "override"
		out.Caps = override
		return out, nil
	}
	if len(roles) > 0 {
		out.Source = "roles"
		out.Caps = unionCaps(m, roles)
		return out, nil
	}
	out.Source = "default"
	out.Caps = m.DefaultFor(globalRole)
	return out, nil
}

// Middleware 解析当前用户的岗位与有效能力，写进 authz 上下文。
// 必须挂在 RequireAuth 之后；未配置矩阵时原样放行（保持旧应用行为）。
func Middleware(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		if Matrix() == nil {
			c.Next()
			return
		}
		userID := c.GetUint("userID")
		if userID == 0 {
			c.Next()
			return
		}
		eff, err := Resolve(db, userID, c.GetString("role"))
		if err != nil {
			// 解析失败按无权限处理：宁可 403，也不要因为一次数据库抖动放行。
			logger.Warn("iam: 解析用户 #%d 权限失败，按无权限处理: %v", userID, err)
			authz.Put(c, "iam", "[]")
			c.Set("iamCaps", []string{})
			c.Next()
			return
		}
		c.Set("iamRoles", eff.Roles)
		c.Set("iamCaps", eff.Caps)
		raw, err := json.Marshal(eff.Caps)
		if err != nil {
			raw = []byte("[]")
		}
		authz.Put(c, "iam", string(raw))
		c.Next()
	}
}

// RolesFromContext 取中间件写入的岗位列表。
func RolesFromContext(c *gin.Context) []RoleView {
	value, ok := c.Get("iamRoles")
	if !ok {
		return nil
	}
	roles, _ := value.([]RoleView)
	return roles
}

// CapsFromContext 取中间件写入的有效能力键。
func CapsFromContext(c *gin.Context) []string {
	value, ok := c.Get("iamCaps")
	if !ok {
		return nil
	}
	caps, _ := value.([]string)
	return caps
}

func roleView(m *authz.Matrix, row Role, userCount int64) RoleView {
	return RoleView{
		ID: row.ID, Code: row.Code, Name: row.Name, Description: row.Description,
		Caps: decodeCaps(m, row.Caps), UserCount: userCount,
		CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
}

// decodeCaps 宽松解析：能力矩阵换过版本后，旧键丢掉、可识别的保留，
// 不让一条历史数据把整个岗位判成非法。
func decodeCaps(m *authz.Matrix, raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return []string{}
	}
	var keys []string
	if err := json.Unmarshal([]byte(raw), &keys); err != nil {
		return []string{}
	}
	return normalizePermissive(m, keys)
}

func normalizePermissive(m *authz.Matrix, in []string) []string {
	if m == nil {
		return dedupeStrings(in)
	}
	normalized, err := m.Normalize(in)
	if err == nil {
		return normalized
	}
	keep := make([]string, 0, len(in))
	for _, raw := range in {
		key := strings.TrimSpace(raw)
		if key != "" && m.IsKnown(key) {
			keep = append(keep, key)
		}
	}
	normalized, _ = m.Normalize(keep)
	return normalized
}

func unionCaps(m *authz.Matrix, roles []RoleView) []string {
	merged := make([]string, 0, len(m.Keys()))
	seen := map[string]bool{}
	for _, role := range roles {
		for _, key := range role.Caps {
			if !seen[key] {
				seen[key] = true
				merged = append(merged, key)
			}
		}
	}
	return normalizePermissive(m, merged)
}

func roleUserCounts(db *gorm.DB) (map[uint]int64, error) {
	var rows []struct {
		RoleID uint
		Total  int64
	}
	err := db.Model(&UserRole{}).
		Select("role_id, COUNT(*) AS total").
		Group("role_id").Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make(map[uint]int64, len(rows))
	for _, row := range rows {
		out[row.RoleID] = row.Total
	}
	return out, nil
}

func roleUserCount(db *gorm.DB, roleID uint) (int64, error) {
	var count int64
	err := db.Model(&UserRole{}).Where("role_id = ?", roleID).Count(&count).Error
	return count, err
}

func ensureUser(db *gorm.DB, userID uint) error {
	if userID == 0 {
		return ErrUserNotFound
	}
	var count int64
	if err := db.Model(&database.User{}).Where("id = ?", userID).Count(&count).Error; err != nil {
		return err
	}
	if count == 0 {
		return ErrUserNotFound
	}
	return nil
}

func dedupeIDs(in []uint) []uint {
	seen := map[uint]bool{}
	out := make([]uint, 0, len(in))
	for _, id := range in {
		if id == 0 || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

func dedupeStrings(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, raw := range in {
		key := strings.TrimSpace(raw)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, key)
	}
	return out
}

func isDuplicateError(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "unique") || strings.Contains(message, "duplicate")
}

func init() {
	database.RegisterModels(&Role{}, &UserRole{}, &UserCaps{})
	model.Register(model.Spec{Table: "iam_roles", Owner: "iam", Bundle: model.BundleAdvisory, Comment: "岗位（角色）"})
	model.Register(model.Spec{Table: "iam_user_roles", Owner: "iam", Bundle: model.BundleAdvisory, Comment: "用户与岗位关系"})
	model.Register(model.Spec{Table: "iam_user_caps", Owner: "iam", Bundle: model.BundleAdvisory, Comment: "用户级权限覆盖"})
	database.RegisterUserDeleteCleanup(func(db *gorm.DB, userID uint) error {
		if err := db.Where("user_id = ?", userID).Delete(&UserRole{}).Error; err != nil {
			return err
		}
		return db.Where("user_id = ?", userID).Delete(&UserCaps{}).Error
	})
	feature.Register(feature.Feature{
		ID:   "iam",
		Name: "用户与权限",
		Mount: func(ctx *feature.Context) {
			RegisterRoutes(ctx.Auth, ctx.Admin, ctx.DB)
		},
	})
}
