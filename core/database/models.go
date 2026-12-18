package database

import (
	"fmt"
	"strings"
	"time"

	"github.com/TechFunWay/fungo/core/model"

	"gorm.io/gorm"
)

type User struct {
	ID          uint   `gorm:"primarykey"`
	Username    string `gorm:"size:64;uniqueIndex;not null"`
	Password    string `gorm:"not null"`
	Role        string `gorm:"default:user"`
	Status      int    `gorm:"default:1"`
	APIKey      string
	AuthVersion uint `gorm:"not null;default:1"`
	// MustChangePassword 是管理端建号的首登强制改密标记（问答 Q2）：
	// 登录结果带出，改密成功后清除；是否硬拦截其他接口由应用决定。
	MustChangePassword bool `gorm:"default:false"`
	// SuperAdminSlot 是「超级管理员」的唯一槽位：超级管理员写 1，其余为 NULL。
	// 唯一索引允许多个 NULL，因此 SQLite / MySQL / PostgreSQL 都能靠它保证
	// 进程内最多一个超级管理员，而不依赖服务层的并发检查。
	SuperAdminSlot *int `gorm:"uniqueIndex:idx_users_super_admin_slot" json:"-"`
	// FnOSUserID is the NAS-local UID from the fnOS unified gateway. It is a
	// binding identifier, never an API token or credential.
	FnOSUserID   *uint `gorm:"uniqueIndex"`
	FnOSUsername string
	// Email / Phone 是可选登录名：管理员在后台填写，飞牛纯账号也可以自己设置。
	// 用指针是为了让「没填」落成 NULL 而不是空串——唯一索引把空串当成一个值，
	// 多个 NULL 才允许并存。登录时按 用户名 → 邮箱 → 手机号 依次匹配。
	Email     *string `gorm:"size:128;uniqueIndex"`
	Phone     *string `gorm:"size:32;uniqueIndex"`
	CreatedAt time.Time
	UpdatedAt time.Time
}

type SystemConfig struct {
	ID        uint   `gorm:"primarykey"`
	UserID    uint   `gorm:"default:0;uniqueIndex:idx_user_key"`
	Key       string `gorm:"size:128;not null;uniqueIndex:idx_user_key"`
	Value     string
	Public    bool `gorm:"default:false"`
	CreatedAt time.Time
	UpdatedAt time.Time
}

// UpgradeRecord 记录一次性数据迁移的应用情况。(Module, Version) 是唯一键
// （唯一索引由框架的 0.0.6 回填迁移建立，不写在 tag 里——AutoMigrate 先于
// RunUpgrades，tag 会让带存量记录的老库启动即失败）。Status 标记执行状态：
// 空串/done=已应用，running=执行中占位，failed=NoTx 迁移失败（启动拒绝）。
type UpgradeRecord struct {
	ID         uint      `gorm:"primarykey" json:"id"`
	Module     string    `gorm:"not null;default:''" json:"module"`
	Version    string    `gorm:"size:32;not null;index" json:"version"`
	Name       string    `json:"name"`
	Status     string    `gorm:"not null;default:''" json:"status"`
	LastError  string    `json:"last_error,omitempty"`
	UpgradedAt time.Time `json:"upgraded_at"`
}

// AuditLog records a security- or admin-relevant action for later review.
type AuditLog struct {
	ID         uint   `gorm:"primarykey"`
	UserID     uint   `gorm:"index"`
	Username   string `gorm:"size:64;index"`
	Action     string `gorm:"size:64;index;not null"`
	TargetType string `gorm:"size:64;index"`
	TargetID   uint
	Detail     string
	IP         string
	CreatedAt  time.Time `gorm:"index"`
}

type SecurityQuestion struct {
	ID        uint `gorm:"primarykey"`
	UserID    uint `gorm:"not null;uniqueIndex"`
	Question1 string
	Answer1   string
	Question2 string
	Answer2   string
	Question3 string
	Answer3   string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// NormalizeUsername 是登录名的唯一规范化入口：去首尾空白并统一转小写后入库与查询。
//
// 为什么必须做在写入侧：三家库对字符串比较的大小写语义不同——MySQL 默认排序规则
// 不敏感（myuser 占用时注册 MYUSER 直接撞 1001），PostgreSQL 敏感，SQLite 只对 ASCII
// 不敏感。真机实测（2026-12-12）同一条注册在三家结果不同，「换库不改代码」就成了空话。
// 统一小写后三家行为完全一致；昵称（nickname）不受影响，展示照常带大小写。
//
// 调用时机：所有涉及用户名的写库与查库入口（core/user 与 core/security 的对应函数
// 已在入口统一调用）；应用侧拼自定义用户查询时也应先过一次。幂等，重复调用无害。
func NormalizeUsername(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

// FindUserByUsername 按登录名查用户——所有「按用户名取用户」的唯一通道。
//
// 收敛到这里的原因：各处散写 Where("username = ?") 时，规范化只要漏一处，
// MySQL 上照常能跑、换到 PostgreSQL 就查不到人（大小写敏感的库会记住每一次偷懒）。
// 未找到返回 gorm.ErrRecordNotFound，由调用方区分「不存在」与「查询出错」。
func FindUserByUsername(db *gorm.DB, username string) (User, error) {
	var u User
	if db == nil {
		return u, fmt.Errorf("database: 库句柄为空")
	}
	err := db.Where(map[string]interface{}{"username": NormalizeUsername(username)}).First(&u).Error
	return u, err
}

// NormalizeEmail 统一邮箱登录名：去首尾空白并转小写（邮箱本地部分理论上区分大小写，
// 但所有主流邮箱服务都不区分，统一小写才能避免「同一个邮箱大小写不同查不到」）。
func NormalizeEmail(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

// NormalizePhone 统一手机号登录名：去掉空格、连字符、括号，保留开头的 +。
// 不做国家码补全——只要求「输入什么样、入库什么样」，避免猜错归属地。
func NormalizePhone(s string) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	for i, r := range s {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '+' && i == 0:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// FindUserByLogin 是账号密码登录的唯一查询入口：先按用户名，再按邮箱，最后按手机号。
//
// 顺序有意义：用户名允许数字，直接拿手机号当用户名的人不该被邮箱/手机号规则抢走；
// 邮箱一定含 @，不会与用户名冲突；手机号放最后，只有前两者都没命中才按手机号查。
func FindUserByLogin(db *gorm.DB, account string) (User, error) {
	var u User
	if db == nil {
		return u, fmt.Errorf("database: 库句柄为空")
	}
	account = strings.TrimSpace(account)
	if account == "" {
		return u, gorm.ErrRecordNotFound
	}
	if err := db.Where("username = ?", NormalizeUsername(account)).First(&u).Error; err == nil {
		return u, nil
	} else if err != gorm.ErrRecordNotFound {
		return u, err
	}
	if strings.Contains(account, "@") {
		if err := db.Where("email = ?", NormalizeEmail(account)).First(&u).Error; err == nil {
			return u, nil
		} else if err != gorm.ErrRecordNotFound {
			return u, err
		}
	}
	if phone := NormalizePhone(account); phone != "" {
		if err := db.Where("phone = ?", phone).First(&u).Error; err == nil {
			return u, nil
		} else if err != gorm.ErrRecordNotFound {
			return u, err
		}
	}
	return u, gorm.ErrRecordNotFound
}

// 五个核心表的显式表名与元数据声明（2026-12-12）。
//
// 为什么显式写 TableName 而不靠 GORM NamingStrategy 推导：core/model 注册表要把
// 「表名」当单一真源，靠推导就会有两份事实（哪天改字段名，表名跟着变而声明没改，
// 备份档位就指错表）。scaffold 对业务模块也是同一要求。

func (User) TableName() string             { return "users" }
func (SystemConfig) TableName() string     { return "system_configs" }
func (UpgradeRecord) TableName() string    { return "upgrade_records" }
func (SecurityQuestion) TableName() string { return "security_questions" }
func (AuditLog) TableName() string         { return "audit_logs" }

func init() {
	// users 与 system_configs 是数据包**必备档**：缺了拒绝恢复（与单库备份的
	// verifyBackupFile 同口径——前者是账号地基，后者承载 jwt_secret，缺了应用起不来）。
	model.Register(model.Spec{Table: "users", Owner: "framework", Bundle: model.BundleRequired,
		Comment: "账号与角色"})
	model.Register(model.Spec{Table: "system_configs", Owner: "framework", Bundle: model.BundleRequired,
		Comment: "系统配置键值"})
	// 其余三张刻意用不校验档：upgrade_records 启动迁移会补建，
	// security_questions/audit_logs 缺失只影响便利与留痕，不该把老备份变成死档。
	model.Register(model.Spec{Table: "upgrade_records", Owner: "framework", Comment: "版本化迁移记录"})
	model.Register(model.Spec{Table: "security_questions", Owner: "framework", Comment: "找回用安全问题"})
	model.Register(model.Spec{Table: "audit_logs", Owner: "framework", Comment: "管理操作审计"})
}
