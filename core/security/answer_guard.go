package security

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/logger"
	"github.com/TechFunWay/fungo/core/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// SecurityAnswerAttempt 是忘记密码流程的「账号级」失败计数。
//
// 登录保护按「账号 + IP」计数是为了避免攻击者故意把别人的账号锁住；
// 但安全问题答案往往是弱口令级别的公开信息，而且找回接口没有其他门槛，
// 如果只按 IP 计数，攻击者轮换 IP 就能无限暴力尝试。这里按账号锁定，
// 并复用登录锁定的阈值/时长配置（login_lock_threshold / login_lock_minutes）。
type SecurityAnswerAttempt struct {
	ID           uint   `gorm:"primarykey"`
	Username     string `gorm:"size:64;not null;uniqueIndex"`
	Failures     int    `gorm:"not null;default:0"`
	LockedUntil  *time.Time
	LastFailedAt time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// TableName 固定表名。
func (SecurityAnswerAttempt) TableName() string { return "security_answer_attempts" }

// SecurityAnswerLockedError 表示该账号的安全问题找回已被临时锁定。
type SecurityAnswerLockedError struct {
	RetryAfter time.Duration
}

func (e *SecurityAnswerLockedError) Error() string {
	minutes := int(e.RetryAfter.Round(time.Minute).Minutes())
	if minutes < 1 {
		minutes = 1
	}
	return fmt.Sprintf("安全问题验证失败次数过多，请 %d 分钟后再试", minutes)
}

const (
	defaultSecurityLockThreshold = 5
	defaultSecurityLockMinutes   = 15
	maxSecurityLockThreshold     = 100
	maxSecurityLockMinutes       = 24 * 60
	securityAttemptRetentionDays = 30
)

var securityAttemptCleanupTicker atomic.Uint64

func init() {
	database.RegisterModels(&SecurityAnswerAttempt{})
	model.Register(model.Spec{Table: "security_answer_attempts", Owner: "security", Bundle: model.BundleAdvisory,
		Comment: "安全问题找回失败锁定计数"})
}

// securityAnswerLockSettings 读取与登录锁定共享的系统配置；没有配置表或配置缺失时
// 退回默认值（5 次 / 15 分钟）。
func securityAnswerLockSettings(db *gorm.DB) (int, time.Duration) {
	threshold := defaultSecurityLockThreshold
	minutes := defaultSecurityLockMinutes
	if db == nil || !db.Migrator().HasTable(&database.SystemConfig{}) {
		return threshold, time.Duration(minutes) * time.Minute
	}
	var cfg database.SystemConfig
	if err := db.Where(map[string]interface{}{"user_id": 0, "key": "login_lock_threshold"}).First(&cfg).Error; err == nil {
		if value, convErr := strconv.Atoi(strings.TrimSpace(cfg.Value)); convErr == nil && value > 0 {
			threshold = value
		}
	}
	if threshold > maxSecurityLockThreshold {
		threshold = maxSecurityLockThreshold
	}
	cfg = database.SystemConfig{}
	if err := db.Where(map[string]interface{}{"user_id": 0, "key": "login_lock_minutes"}).First(&cfg).Error; err == nil {
		if value, convErr := strconv.Atoi(strings.TrimSpace(cfg.Value)); convErr == nil && value > 0 {
			minutes = value
		}
	}
	if minutes > maxSecurityLockMinutes {
		minutes = maxSecurityLockMinutes
	}
	return threshold, time.Duration(minutes) * time.Minute
}

// checkSecurityAnswerAllowed 报告该账号是否可继续尝试找回。
// 锁定过期时顺手清掉旧计数，让下一次失败从 1 开始。
func checkSecurityAnswerAllowed(db *gorm.DB, username string) error {
	var row SecurityAnswerAttempt
	err := db.Where("username = ?", username).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if row.LockedUntil == nil {
		return nil
	}
	now := time.Now()
	if row.LockedUntil.After(now) {
		return &SecurityAnswerLockedError{RetryAfter: row.LockedUntil.Sub(now)}
	}
	if err := db.Delete(&SecurityAnswerAttempt{}, row.ID).Error; err != nil {
		return err
	}
	return nil
}

func recordSecurityAnswerFailure(db *gorm.DB, username string) error {
	if securityAttemptCleanupTicker.Add(1)%256 == 0 {
		if err := cleanupSecurityAnswerAttempts(db, time.Now()); err != nil {
			logger.Warn("security: 清理安全问题失败计数失败: %v", err)
		}
	}
	threshold, lockFor := securityAnswerLockSettings(db)
	now := time.Now()
	row := SecurityAnswerAttempt{Username: username, Failures: 1, LastFailedAt: now}
	if err := db.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "username"}},
		DoUpdates: clause.Assignments(map[string]interface{}{
			"failures":       gorm.Expr("failures + 1"),
			"last_failed_at": now,
			"updated_at":     now,
		}),
	}).Create(&row).Error; err != nil {
		return err
	}
	if err := db.Where("username = ?", username).First(&row).Error; err != nil {
		return err
	}
	if row.Failures < threshold {
		return nil
	}
	if row.LockedUntil != nil && row.LockedUntil.After(now.Add(lockFor)) {
		return nil // 已有更长的锁，不缩短
	}
	if err := db.Model(&SecurityAnswerAttempt{}).Where("id = ?", row.ID).
		Update("locked_until", now.Add(lockFor)).Error; err != nil {
		return err
	}
	logger.Warn("security: 账号 %q 安全问题验证连续失败 %d 次，已锁定 %s", username, row.Failures, lockFor)
	return nil
}

func clearSecurityAnswerAttempts(db *gorm.DB, username string) error {
	return db.Where("username = ?", username).Delete(&SecurityAnswerAttempt{}).Error
}

// cleanupSecurityAnswerAttempts 删除超过保留期的失败计数行，避免公开找回接口
// 被打随机用户名撑大表。登录计数由调度任务清理；本包无调度器依赖，做惰性清理。
func cleanupSecurityAnswerAttempts(db *gorm.DB, now time.Time) error {
	cutoff := now.AddDate(0, 0, -securityAttemptRetentionDays)
	return db.Where("updated_at < ?", cutoff).Delete(&SecurityAnswerAttempt{}).Error
}
