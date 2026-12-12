package database

import "time"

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
	// FnOSUserID is the NAS-local UID from the fnOS unified gateway. It is a
	// binding identifier, never an API token or credential.
	FnOSUserID   *uint `gorm:"uniqueIndex"`
	FnOSUsername string
	CreatedAt    time.Time
	UpdatedAt    time.Time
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
