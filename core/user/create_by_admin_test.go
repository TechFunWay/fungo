package user

import (
	"strings"
	"testing"

	"github.com/TechFunWay/appforge/core/database"
	"github.com/TechFunWay/appforge/core/sysconfig"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func adminCreateDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&database.User{}, &database.SystemConfig{}, &database.SecurityQuestion{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := sysconfig.InitDefaultConfigs(db); err != nil {
		t.Fatalf("seed configs: %v", err)
	}
	return db
}

func TestCreateUserByAdminBypassesRegisterSwitch(t *testing.T) {
	db := adminCreateDB(t)
	// 显式关掉自助注册：管理端建号必须仍然可用（问答 Q2①）。
	if err := sysconfig.UpdateConfig(db, "allow_register", "false", 0); err != nil {
		t.Fatalf("disable register: %v", err)
	}
	user, initial, err := CreateUserByAdmin(db, "family.member-x")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if initial == "" || len(initial) < 12 {
		t.Fatalf("initial password too weak: %q", initial)
	}
	if user.MustChangePassword != true || user.Role != "user" || user.APIKey == "" {
		t.Fatalf("user = %+v", user)
	}
	// 密码策略随 validatePassword：初始密码必须能通过登录验证。
	if _, err := Login(db, user.Username, initial, "", "secret"); err != nil {
		t.Fatalf("login with initial password: %v", err)
	}
}

func TestCreateUserByAdminValidations(t *testing.T) {
	db := adminCreateDB(t)
	if _, _, err := CreateUserByAdmin(db, "x"); err == nil {
		t.Fatal("username too short must fail")
	}
	if _, _, err := CreateUserByAdmin(db, strings.Repeat("a", 33)); err == nil {
		t.Fatal("username too long must fail")
	}
	if _, _, err := CreateUserByAdmin(db, "坏名字"); err == nil {
		t.Fatal("non-ascii username must fail")
	}
	if _, _, err := CreateUserByAdmin(db, "family.member-x"); err != nil {
		t.Fatalf("first create: %v", err)
	}
	if _, _, err := CreateUserByAdmin(db, "family.member-x"); err == nil || !strings.Contains(err.Error(), "已存在") {
		t.Fatalf("duplicate must fail with user-exists, got %v", err)
	}
}

func TestInitialPasswordForcesChangeOnFirstLogin(t *testing.T) {
	db := adminCreateDB(t)
	user, initial, err := CreateUserByAdmin(db, "newcomer")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	// 登录结果带 must_change_password=true（问答 Q2③）。
	result, err := Login(db, user.Username, initial, "", "secret")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	u := result["user"].(map[string]interface{})
	if v, ok := u["must_change_password"].(bool); !ok || !v {
		t.Fatalf("login must flag must_change_password, got %v", u["must_change_password"])
	}
	// 改密后标记清除。
	if err := ChangePassword(db, user.ID, initial, "", "brand-new-pw"); err != nil {
		t.Fatalf("change password: %v", err)
	}
	var row database.User
	db.First(&row, user.ID)
	if row.MustChangePassword {
		t.Fatal("flag must clear after password change")
	}
	// 旧密码失效。
	if _, err := Login(db, user.Username, initial, "", "secret"); err == nil {
		t.Fatal("initial password must stop working after change")
	}
}
