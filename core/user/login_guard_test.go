package user

import (
	"errors"
	"testing"
	"time"

	"github.com/TechFunWay/fungo/core/sysconfig"

	"gorm.io/gorm"
)

func loginGuardTestUser(t *testing.T, db *gorm.DB) (string, string) {
	t.Helper()
	_, initial, err := CreateUserByAdmin(db, "alice")
	if err != nil {
		t.Fatal(err)
	}
	return "alice", initial
}

// 连续失败达到阈值后锁定；锁定期间即使密码正确也不能登录；
// 换 IP 不受影响；锁定过期后自动清零。
func TestLoginFailureLockAndReset(t *testing.T) {
	db := setupUserSecurityTestDB(t)
	username, password := loginGuardTestUser(t, db)
	const ip = "10.0.0.8"

	for i := 0; i < defaultLoginLockThreshold; i++ {
		if _, err := LoginWithGuard(db, username, "wrong-password", "", "secret", ip); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("第 %d 次失败应返回凭据错误，实际 %v", i+1, err)
		}
	}
	_, err := LoginWithGuard(db, username, password, "", "secret", ip)
	var locked *LoginLockedError
	if !errors.As(err, &locked) || locked.RetryAfter <= 0 {
		t.Fatalf("达到阈值后应锁定，得到 %v", err)
	}
	if _, err := LoginWithGuard(db, username, password, "", "secret", "10.0.0.9"); err != nil {
		t.Fatalf("其他 IP 不应被锁: %v", err)
	}

	// 把锁改成已过期：下一次登录应成功并清空计数。
	if err := db.Model(&LoginAttempt{}).
		Where("username = ? AND ip = ?", username, ip).
		Update("locked_until", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := LoginWithGuard(db, username, password, "", "secret", ip); err != nil {
		t.Fatalf("锁过期后应能登录: %v", err)
	}
	var count int64
	if err := db.Model(&LoginAttempt{}).Where("username = ? AND ip = ?", username, ip).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("成功登录后应清空失败计数，实际 %d 行", count)
	}
}

// 成功登录会重置计数；锁定阈值可配置。
func TestLoginFailureCountResetsAndConfig(t *testing.T) {
	db := setupUserSecurityTestDB(t)
	username, password := loginGuardTestUser(t, db)
	const ip = "10.0.0.10"

	if err := sysconfig.UpdateConfig(db, LoginLockThresholdKey, "2", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := LoginWithGuard(db, username, "wrong", "", "secret", ip); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatal(err)
	}
	if _, err := LoginWithGuard(db, username, password, "", "secret", ip); err != nil {
		t.Fatalf("第一次失败后应能正常登录: %v", err)
	}
	if _, err := LoginWithGuard(db, username, "wrong", "", "secret", ip); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatal(err)
	}
	var row LoginAttempt
	if err := db.Where("username = ? AND ip = ?", username, ip).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.Failures != 1 {
		t.Fatalf("成功登录应重置计数，实际 %d", row.Failures)
	}
	if _, err := LoginWithGuard(db, username, "wrong", "", "secret", ip); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatal(err)
	}
	if _, err := LoginWithGuard(db, username, password, "", "secret", ip); err == nil {
		t.Fatal("配置阈值为 2 时，第二次失败后应锁定")
	}
}
