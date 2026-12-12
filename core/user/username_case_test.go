package user

import (
	"errors"
	"testing"

	"github.com/TechFunWay/appforge/core/database"

	"gorm.io/gorm"
)

// 用户名大小写统一（2026-12-12 三库真机验证后定调）：MySQL 不敏感、PG 敏感、
// SQLite 仅 ASCII 不敏感——不在写入侧规范化，同一条注册在三家行为不同，
// 「换库不改代码」就是空话。本文件锁死新语义。
func TestUsernameNormalizedOnWriteAndRead(t *testing.T) {
	db := adminCreateDB(t)
	if _, err := Register(db, " MyUser ", "Str0ngPass!", "s3cret"); err != nil {
		t.Fatalf("注册失败: %v", err)
	}
	var stored database.User
	if err := db.Where("username = ?", "myuser").First(&stored).Error; err != nil {
		t.Fatalf("入库应是小写规范名: %v", err)
	}
	// 大小写/空格变体注册必须撞唯一
	for _, variant := range []string{"MYUSER", "myuser ", "MyUser"} {
		if _, err := Register(db, variant, "An0therPass!", "s3cret"); !errors.Is(err, ErrUserExists) {
			t.Fatalf("变体 %q 注册应报已存在, got %v", variant, err)
		}
	}
	// 任意大小写登录都应成功（输入侧同样规范化）
	if _, err := Login(db, "MYuser", "Str0ngPass!", "", "s3cret"); err != nil {
		t.Fatalf("大写变体登录应成功: %v", err)
	}
}

// 管理端建号：带大小写与空格的输入入库为规范名；变体重复被拒。
func TestAdminCreateNormalizesUsername(t *testing.T) {
	db := adminCreateDB(t)
	if _, err := Register(db, "worker01", "Str0ngPass!", "s3cret"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CreateUserByAdmin(db, " Worker01 "); err == nil {
		t.Fatal("大小写变体应视为同名被拒")
	}
	u, _, err := CreateUserByAdmin(db, "Alice")
	if err != nil {
		t.Fatalf("新名字建号失败: %v", err)
	}
	if u.Username != "alice" {
		t.Fatalf("建号入库 = %q, want alice", u.Username)
	}
}

// FindUserByUsername 是应用侧推荐入口：混合大小写命中、空句柄报错、不存在报 ErrRecordNotFound。
func TestFindUserByUsername(t *testing.T) {
	db := adminCreateDB(t)
	if _, err := Register(db, "finder", "Str0ngPass!", "s3cret"); err != nil {
		t.Fatal(err)
	}
	if u, err := database.FindUserByUsername(db, " FINder "); err != nil || u.ID == 0 {
		t.Fatalf("混合大小写应命中: %+v %v", u, err)
	}
	if _, err := database.FindUserByUsername(nil, "x"); err == nil {
		t.Fatal("空句柄必须报错")
	}
	if _, err := database.FindUserByUsername(db, "ghost"); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("不存在应报 ErrRecordNotFound: %v", err)
	}
}
