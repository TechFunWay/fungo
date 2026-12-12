package security

import (
	"strings"
	"testing"

	"github.com/TechFunWay/appforge/core/auth"
	"github.com/TechFunWay/appforge/core/database"

	"gorm.io/gorm"
)

func loadUser(t *testing.T, db *gorm.DB, username string) database.User {
	t.Helper()
	var u database.User
	if err := db.Where("username = ?", username).First(&u).Error; err != nil {
		t.Fatalf("load user %q: %v", username, err)
	}
	return u
}

// resetFixture 建 alice(secret123) + bcrypt 存储的三个安全问题答案。
func resetFixture(t *testing.T) (*gorm.DB, database.User) {
	t.Helper()
	db := newTestDB(t)
	u := seedUser(t, db, "alice")
	if err := SetSecurityQuestions(db, u.ID, "q1", "a1 secret", "q2", "a2 secret", "q3", "a3 secret"); err != nil {
		t.Fatalf("set: %v", err)
	}
	return db, u
}

var goodAnswers = [3]string{"a1 secret", "a2 secret", "a3 secret"}

// TestVerifyAndResetPasswordGating 锁定重置密码的门禁：
//  1. 新密码长度校验先行（<6 个字符按 utf8 计、>72 字节按字节计），即便答案正确也拒绝；
//  2. 长度校验优先于答案校验（锁定当前错误优先级，供审计）；
//  3. 答案不匹配一律不放行（全错/错一个/用户不存在/未设置问题）；
//  4. 任一门禁失败后：密码哈希、auth_version、安全问题存储三者原样不动——
//     不存在“部分重置”“部分迁移”。
//
// 备注：任务书里的“重置后失败计次归位”在本包不存在（无失败计次实现），
// 可归位的是 auth_version（旧令牌代际）与答案哈希（迁移归一），见成功流用例。
func TestVerifyAndResetPasswordGating(t *testing.T) {
	cases := []struct {
		name    string
		user    string
		a       [3]string
		npw     string
		wantErr string
	}{
		{"5位数字过短", "alice", goodAnswers, "12345", "密码长度不能少于6位"},
		{"5个汉字过短", "alice", goodAnswers, "密码密码密", "密码长度不能少于6位"},
		{"空新密码", "alice", goodAnswers, "", "密码长度不能少于6位"},
		{"73字节过长", "alice", goodAnswers, strings.Repeat("p", 73), "密码长度不能超过72字节"},
		{"75字节中文过长", "alice", goodAnswers, strings.Repeat("密", 25), "密码长度不能超过72字节"},
		{"短密码优先于错误答案报错", "alice", [3]string{"x", "y", "z"}, "123", "密码长度不能少于6位"},
		{"答案全错", "alice", [3]string{"x", "y", "z"}, "Fresh-Pass-9", "安全问题验证失败"},
		{"答案错一个", "alice", [3]string{"a1 secret", "WRONG", "a3 secret"}, "Fresh-Pass-9", "安全问题验证失败"},
		{"答案对但用户不存在", "ghost", goodAnswers, "Fresh-Pass-9", "用户不存在"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, u := resetFixture(t)
			uBefore := loadUser(t, db, "alice")
			sqBefore := loadQuestions(t, db, u.ID)

			err := VerifyAndResetPassword(db, tc.user, tc.a[0], tc.a[1], tc.a[2], "", "", "", tc.npw)
			if err == nil || err.Error() != tc.wantErr {
				t.Fatalf("got %v, want %q", err, tc.wantErr)
			}
			uAfter := loadUser(t, db, "alice")
			if uAfter.Password != uBefore.Password {
				t.Fatal("门禁失败后密码不得变化")
			}
			if uAfter.AuthVersion != uBefore.AuthVersion {
				t.Fatal("门禁失败后 auth_version 不得变化")
			}
			sqAfter := loadQuestions(t, db, u.ID)
			if sqAfter.Question1 != sqBefore.Question1 || sqAfter.Answer1 != sqBefore.Answer1 ||
				sqAfter.Answer2 != sqBefore.Answer2 || sqAfter.Answer3 != sqBefore.Answer3 {
				t.Fatal("门禁失败后安全问题存储不得变化")
			}
			if !auth.VerifyPassword(uAfter.Password, "secret123") {
				t.Fatal("旧密码应保持有效")
			}
		})
	}
}

// TestVerifyAndResetPasswordNotConfigured 锁定未设置安全问题时重置被拒
// 且不产生任何写入（错误走“未设置安全问题”，不是 500）。
func TestVerifyAndResetPasswordNotConfigured(t *testing.T) {
	db := newTestDB(t)
	u := seedUser(t, db, "alice")
	before := loadUser(t, db, "alice")

	err := VerifyAndResetPassword(db, "alice", "a1", "a2", "a3", "", "", "", "Fresh-Pass-9")
	if err == nil || err.Error() != "未设置安全问题" {
		t.Fatalf("got %v, want 未设置安全问题", err)
	}
	if n := countQuestionRows(t, db, u.ID); n != 0 {
		t.Fatalf("不得被凭空创建安全问题行, got %d", n)
	}
	after := loadUser(t, db, "alice")
	if after.Password != before.Password || after.AuthVersion != before.AuthVersion {
		t.Fatal("用户状态不得变化")
	}
}

// TestVerifyAndResetPasswordSuccessFlow 锁定成功重置后的“归位”状态：
//   - 新密码生效（bcrypt 可验证）、旧密码作废；
//   - auth_version +1（登录令牌代际失效的框架钩子）；
//   - 安全问题保留且答案仍可用（重置不顺手清空找回凭据）；
//   - 密码长度下限按 utf8 字符数：6 个汉字（18 字节）合法；6 ASCII / 72 字节边界合法。
func TestVerifyAndResetPasswordSuccessFlow(t *testing.T) {
	cases := []struct{ name, npw string }{
		{"6位ASCII", "Abc123"},
		{"6个汉字", "密码密码密码"},
		{"72字节边界", strings.Repeat("p", 72)},
		{"72字节中文边界", strings.Repeat("密", 24)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, u := resetFixture(t)
			before := loadUser(t, db, "alice")

			if err := VerifyAndResetPassword(db, "alice", goodAnswers[0], goodAnswers[1], goodAnswers[2], "", "", "", tc.npw); err != nil {
				t.Fatalf("reset: %v", err)
			}
			after := loadUser(t, db, "alice")
			if !auth.VerifyPassword(after.Password, tc.npw) {
				t.Fatal("新密码应可验证")
			}
			if auth.VerifyPassword(after.Password, "secret123") {
				t.Fatal("旧密码必须作废")
			}
			if after.AuthVersion != before.AuthVersion+1 {
				t.Fatalf("auth_version %d -> %d, want +1", before.AuthVersion, after.AuthVersion)
			}
			// 安全问题未被重置流程清空/改动：答案仍然可验证。
			if err := VerifyAnswers(db, "alice", goodAnswers[0], goodAnswers[1], goodAnswers[2], "", "", ""); err != nil {
				t.Fatalf("重置后安全问题应仍可用: %v", err)
			}
			_ = u
		})
	}
}

// TestVerifyAndResetMigratesLegacyAnswersAlongsideReset 锁定“答案迁移”与“密码重置”
// 同一次调用内都完成：历史双 MD5 答案 + 正确明文 → 密码更新 + 答案归一 bcrypt，
// 之后两条链路（登录验证答案 / 再次找回）均可用。
func TestVerifyAndResetMigratesLegacyAnswersAlongsideReset(t *testing.T) {
	db := newTestDB(t)
	u := seedUser(t, db, "alice")
	seedQuestions(t, db, u.ID,
		"q1", legacyHash("la1"), "q2", legacyHash("la2"), "q3", legacyHash("la3"))

	if err := VerifyAndResetPassword(db, "alice", "la1", "la2", "la3", "", "", "", "New-Secret-7"); err != nil {
		t.Fatalf("reset: %v", err)
	}
	after := loadUser(t, db, "alice")
	if !auth.VerifyPassword(after.Password, "New-Secret-7") {
		t.Fatal("新密码未生效")
	}
	sq := loadQuestions(t, db, u.ID)
	for i, s := range []string{sq.Answer1, sq.Answer2, sq.Answer3} {
		if !isBcryptHash(s) {
			t.Fatalf("answer%d 应迁移为 bcrypt, got %q", i+1, s)
		}
	}
	if err := VerifyAnswers(db, "alice", "la1", "la2", "la3", "", "", ""); err != nil {
		t.Fatalf("迁移后答案应仍可验证: %v", err)
	}
}
