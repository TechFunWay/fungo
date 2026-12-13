package user

import (
	"errors"
	"testing"

	"github.com/TechFunWay/fungo/core/database"
)

// 超级管理员唯一：不能直接提升第二个，只能走移交；启动归一保留 ID 最小的一个。
func TestSingleSuperAdmin(t *testing.T) {
	db := setupUserSecurityTestDB(t)
	admin := database.User{Username: "admin", Password: "x", Role: "admin", Status: 1, AuthVersion: 1}
	bob := database.User{Username: "bob", Password: "x", Role: "user", Status: 1, AuthVersion: 1}
	if err := db.Create(&admin).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&bob).Error; err != nil {
		t.Fatal(err)
	}

	role := "admin"
	if err := UpdateUser(db, bob.ID, &role, nil); !errors.Is(err, ErrSuperAdminExists) {
		t.Fatalf("提升第二个超级管理员应被拒绝，得到 %v", err)
	}
	// 禁用账号不能被直接提成超级管理员（否则系统会没有可用管理员）。
	disabled := 0
	if err := UpdateUser(db, bob.ID, nil, &disabled); err != nil {
		t.Fatalf("禁用 bob: %v", err)
	}
	if err := UpdateUser(db, bob.ID, &role, nil); err == nil {
		t.Fatal("禁用账号不应被直接提为超级管理员")
	}
	active := 1
	if err := UpdateUser(db, bob.ID, nil, &active); err != nil {
		t.Fatalf("重新启用 bob: %v", err)
	}
	if err := TransferSuperAdmin(db, admin.ID, bob.ID); err != nil {
		t.Fatalf("移交超级管理员: %v", err)
	}
	var gotAdmin, gotBob database.User
	if err := db.First(&gotAdmin, admin.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&gotBob, bob.ID).Error; err != nil {
		t.Fatal(err)
	}
	if gotAdmin.Role != "user" || gotBob.Role != "admin" {
		t.Fatalf("移交后角色不对: admin=%s bob=%s", gotAdmin.Role, gotBob.Role)
	}

	// 旧库可能残留多个管理员：归一后只保留 ID 最小的一个。
	if err := db.Model(&database.User{}).Where("id = ?", admin.ID).Update("role", "admin").Error; err != nil {
		t.Fatal(err)
	}
	if err := NormalizeSuperAdmin(db); err != nil {
		t.Fatalf("归一超级管理员: %v", err)
	}
	var count int64
	if err := db.Model(&database.User{}).Where("role = ? AND status = ?", "admin", 1).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("归一后应只剩一个管理员，实际 %d", count)
	}
	if err := db.First(&gotAdmin, admin.ID).Error; err != nil {
		t.Fatal(err)
	}
	if gotAdmin.Role != "admin" {
		t.Fatalf("应保留 ID 最小的管理员，实际 %s", gotAdmin.Role)
	}
	var slotCount int64
	if err := db.Model(&database.User{}).Where("super_admin_slot = ?", 1).Count(&slotCount).Error; err != nil {
		t.Fatal(err)
	}
	if slotCount != 1 {
		t.Fatalf("归一后应恰好一个超级管理员槽位，实际 %d", slotCount)
	}
}

// 数据库唯一槽位必须真正拦住第二个超级管理员。
func TestSuperAdminSlotUnique(t *testing.T) {
	db := setupUserSecurityTestDB(t)
	first := database.User{Username: "a", Password: "x", Role: "admin", Status: 1, AuthVersion: 1, SuperAdminSlot: superAdminSlot()}
	second := database.User{Username: "b", Password: "x", Role: "admin", Status: 1, AuthVersion: 1, SuperAdminSlot: superAdminSlot()}
	if err := db.Create(&first).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&second).Error; err == nil {
		t.Fatal("第二个超级管理员槽位应撞唯一索引")
	}
}
