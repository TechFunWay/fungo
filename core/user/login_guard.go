// login_guard.go 是登录失败锁定：按「账号 + IP」计数，连续失败达到阈值后
// 锁定一段时间，成功登录后清零。
//
// 为什么按账号 + IP 而不是只按账号：只按账号会让攻击者用别人的用户名
// 故意打满失败次数，把真实用户锁在门外（账号锁定 DoS）。按 IP 计数配合
// 公开接口限流，能挡住单机暴力破解；分布式撞库仍受全局限流与密码强度约束。
package user

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/logger"
	"github.com/TechFunWay/fungo/core/model"
	"github.com/TechFunWay/fungo/core/scheduler"
	"github.com/TechFunWay/fungo/core/sysconfig"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	// LoginLockThresholdKey 是连续失败锁定阈值（系统配置）。
	LoginLockThresholdKey = "login_lock_threshold"
	// LoginLockMinutesKey 是锁定时长（分钟，系统配置）。
	LoginLockMinutesKey = "login_lock_minutes"

	defaultLoginLockThreshold = 5
	defaultLoginLockMinutes   = 15
	maxLoginLockThreshold     = 100
	maxLoginLockMinutes       = 24 * 60
	loginAttemptRetentionDays = 30
)

// LoginAttempt 是「账号 + IP」的失败计数。唯一键保证并发失败只累加一行。
type LoginAttempt struct {
	ID           uint       `gorm:"primarykey" json:"id"`
	Username     string     `gorm:"size:64;not null;uniqueIndex:idx_login_attempt" json:"username"`
	IP           string     `gorm:"size:64;not null;uniqueIndex:idx_login_attempt" json:"ip"`
	Failures     int        `gorm:"not null;default:0" json:"failures"`
	LockedUntil  *time.Time `json:"locked_until,omitempty"`
	LastFailedAt time.Time  `json:"last_failed_at"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// TableName 固定表名。
func (LoginAttempt) TableName() string { return "login_attempts" }

// LoginLockedError 表示当前账号+IP 正在锁定中，RetryAfter 是剩余时长。
type LoginLockedError struct {
	RetryAfter time.Duration
}

func (e *LoginLockedError) Error() string {
	minutes := int(e.RetryAfter.Round(time.Minute).Minutes())
	if minutes < 1 {
		minutes = 1
	}
	return fmt.Sprintf("登录失败次数过多，请 %d 分钟后再试", minutes)
}

func init() {
	database.RegisterModels(&LoginAttempt{})
	model.Register(model.Spec{Table: "login_attempts", Owner: "user", Bundle: model.BundleAdvisory, Comment: "登录失败计数"})
	sysconfig.RegisterConfig(sysconfig.ConfigDef{
		Key: LoginLockThresholdKey, Scope: sysconfig.ScopeSystem, Type: sysconfig.TypeInt,
		Default: strconv.Itoa(defaultLoginLockThreshold),
		Group:   "登录", Sort: 120, Label: "登录失败锁定次数",
		Description: "同一账号 + IP 连续失败达到该次数后锁定；默认 5，最大 100",
	})
	sysconfig.RegisterConfig(sysconfig.ConfigDef{
		Key: LoginLockMinutesKey, Scope: sysconfig.ScopeSystem, Type: sysconfig.TypeInt,
		Default: strconv.Itoa(defaultLoginLockMinutes),
		Group:   "登录", Sort: 130, Label: "登录锁定时长（分钟）",
		Description: "锁定后多少分钟内不允许再次尝试；默认 15，最大 1440",
	})
}

// LoginWithGuard 在 Login 外包一层失败锁定。
//
// 只有凭据错误才计数；数据库故障、签发令牌失败等不计入失败次数，
// 避免一次故障把用户锁死。成功登录会清空该账号+IP 的失败记录。
func LoginWithGuard(db *gorm.DB, username, password, passwordMd5, jwtSecret, ip string) (map[string]interface{}, error) {
	username = NormalizeUsername(username)
	ip = normalizeLoginIP(ip)
	threshold, lockFor := loginLockSettings(db)
	now := time.Now()

	allowed, retryAfter, err := checkLoginAllowed(db, username, ip, now)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, &LoginLockedError{RetryAfter: retryAfter}
	}

	result, err := Login(db, username, password, passwordMd5, jwtSecret)
	if err == nil {
		if clearErr := clearLoginAttempts(db, username, ip); clearErr != nil {
			logger.Warn("user: 清空登录失败计数失败 user=%q ip=%s: %v", username, ip, clearErr)
		}
		return result, nil
	}
	if !errors.Is(err, ErrInvalidCredentials) {
		return nil, err
	}
	if recordErr := recordLoginFailure(db, username, ip, threshold, lockFor, now); recordErr != nil {
		logger.Error("user: 记录登录失败计数失败 user=%q ip=%s: %v", username, ip, recordErr)
	}
	return nil, err
}

// BindFnOSAccountWithGuard 在飞牛绑定接口外层复用登录失败计数/锁定。
// mode="bind" 会校验一个已有应用账号的用户名+密码，必须和 /auth/login 一样
// 计入 login_attempts，否则攻击者可用 /auth/fnos/bind 绕过登录锁定猜密码。
// 其余 mode（register）不涉及密码校验，直接转发。
func BindFnOSAccountWithGuard(db *gorm.DB, identity FnOSIdentity, username, password, mode, jwtSecret, ip string) (map[string]interface{}, error) {
	return BindFnOSAccountWithGuardContact(db, identity, username, password, "", "", mode, jwtSecret, ip)
}

// BindFnOSAccountWithGuardContact 是带邮箱/手机号的绑定入口，失败计数口径与
// BindFnOSAccountWithGuard 完全一致。
func BindFnOSAccountWithGuardContact(db *gorm.DB, identity FnOSIdentity, username, password, email, phone, mode, jwtSecret, ip string) (map[string]interface{}, error) {
	if mode != "bind" {
		return BindFnOSAccountWithContact(db, identity, username, password, email, phone, mode, jwtSecret)
	}
	normalized := NormalizeUsername(username)
	ip = normalizeLoginIP(ip)
	threshold, lockFor := loginLockSettings(db)
	now := time.Now()
	allowed, retryAfter, err := checkLoginAllowed(db, normalized, ip, now)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, &LoginLockedError{RetryAfter: retryAfter}
	}
	result, err := BindFnOSAccountWithContact(db, identity, username, password, email, phone, mode, jwtSecret)
	if err == nil {
		if clearErr := clearLoginAttempts(db, normalized, ip); clearErr != nil {
			logger.Warn("user: 清空飞牛绑定失败计数失败 user=%q ip=%s: %v", normalized, ip, clearErr)
		}
		return result, nil
	}
	if errors.Is(err, ErrInvalidCredentials) {
		if recordErr := recordLoginFailure(db, normalized, ip, threshold, lockFor, now); recordErr != nil {
			logger.Error("user: 记录飞牛绑定失败计数失败 user=%q ip=%s: %v", normalized, ip, recordErr)
		}
	}
	return nil, err
}

func normalizeLoginIP(ip string) string {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return "-"
	}
	return ip
}

func loginLockSettings(db *gorm.DB) (int, time.Duration) {
	threshold := defaultLoginLockThreshold
	if raw, err := sysconfig.GetConfig(db, LoginLockThresholdKey, 0); err == nil {
		if value, convErr := strconv.Atoi(strings.TrimSpace(raw)); convErr == nil && value > 0 {
			threshold = value
		}
	}
	if threshold > maxLoginLockThreshold {
		threshold = maxLoginLockThreshold
	}
	minutes := defaultLoginLockMinutes
	if raw, err := sysconfig.GetConfig(db, LoginLockMinutesKey, 0); err == nil {
		if value, convErr := strconv.Atoi(strings.TrimSpace(raw)); convErr == nil && value > 0 {
			minutes = value
		}
	}
	if minutes > maxLoginLockMinutes {
		minutes = maxLoginLockMinutes
	}
	return threshold, time.Duration(minutes) * time.Minute
}

// checkLoginAllowed 报告当前账号+IP 是否可尝试登录。锁定已过期时顺手清掉旧计数，
// 让下一次失败从 1 开始，而不是一失败就再次锁定。
func checkLoginAllowed(db *gorm.DB, username, ip string, now time.Time) (bool, time.Duration, error) {
	var row LoginAttempt
	err := db.Where(map[string]interface{}{"username": username, "ip": ip}).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return true, 0, nil
	}
	if err != nil {
		return false, 0, err
	}
	if row.LockedUntil == nil {
		return true, 0, nil
	}
	if row.LockedUntil.After(now) {
		return false, row.LockedUntil.Sub(now), nil
	}
	if err := db.Delete(&LoginAttempt{}, row.ID).Error; err != nil {
		return false, 0, err
	}
	return true, 0, nil
}

func recordLoginFailure(db *gorm.DB, username, ip string, threshold int, lockFor time.Duration, now time.Time) error {
	row := LoginAttempt{Username: username, IP: ip, Failures: 1, LastFailedAt: now}
	if err := db.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "username"}, {Name: "ip"}},
		DoUpdates: clause.Assignments(map[string]interface{}{
			"failures":       gorm.Expr("failures + 1"),
			"last_failed_at": now,
			"updated_at":     now,
		}),
	}).Create(&row).Error; err != nil {
		return err
	}
	if err := db.Where(map[string]interface{}{"username": username, "ip": ip}).First(&row).Error; err != nil {
		return err
	}
	logger.Warn("user: 登录失败 user=%q ip=%s 连续失败=%d", username, ip, row.Failures)
	if row.Failures < threshold {
		return nil
	}
	if row.LockedUntil != nil && row.LockedUntil.After(now.Add(lockFor)) {
		return nil // 已有更长的锁，不缩短
	}
	if err := db.Model(&LoginAttempt{}).Where("id = ?", row.ID).
		Update("locked_until", now.Add(lockFor)).Error; err != nil {
		return err
	}
	logger.Warn("user: 账号 %q 在 IP %s 连续失败 %d 次，已锁定 %s", username, ip, row.Failures, lockFor)
	return nil
}

func clearLoginAttempts(db *gorm.DB, username, ip string) error {
	return db.Where(map[string]interface{}{"username": username, "ip": ip}).Delete(&LoginAttempt{}).Error
}

// RegisterLoginCleanupJob 由装配层在调度器启动前调用，定期清理陈旧的失败计数。
func RegisterLoginCleanupJob(db *gorm.DB) {
	scheduler.Register(scheduler.Job{
		Name:  "login_attempts_cleanup",
		Daily: "05:20",
		Run: func() {
			cutoff := time.Now().AddDate(0, 0, -loginAttemptRetentionDays)
			if err := db.Where("updated_at < ?", cutoff).Delete(&LoginAttempt{}).Error; err != nil {
				logger.Warn("user: 清理登录失败计数失败: %v", err)
			}
		},
	})
}
