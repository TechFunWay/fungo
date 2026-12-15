package server

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TechFunWay/fungo/core/config"
	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/feature"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// 启动校验必须同时覆盖可插拔件与模块装配关系；模块有问题时启动前直接失败。
func TestCheckAssemblyPropagatesModuleErrors(t *testing.T) {
	prev := appsCheck
	t.Cleanup(func() { appsCheck = prev })

	appsCheck = func() error { return errors.New("dup module") }
	err := checkAssembly()
	if err == nil || !strings.Contains(err.Error(), "Failed to validate modules") || !strings.Contains(err.Error(), "dup module") {
		t.Fatalf("模块装配错误未被启动校验上报：%v", err)
	}

	appsCheck = func() error { return nil }
	if err := checkAssembly(); err != nil {
		t.Fatalf("合法注册表与模块不应报错：%v", err)
	}
}

// -reset-admin-password 也必须先执行开库前的换库现场归位，顺序不能反。
func TestRunPreDatabaseStepRunsRecoveryBeforeReset(t *testing.T) {
	var order []string
	cfg := config.Config{ResetAdminPassword: true, DataDir: "/tmp/data"}
	err := runPreDatabaseStep(cfg, func(ctx *feature.Context) error {
		if ctx.DataDir != cfg.DataDir {
			t.Fatalf("DataDir=%q want %q", ctx.DataDir, cfg.DataDir)
		}
		order = append(order, "before")
		return nil
	}, func() error {
		order = append(order, "reset")
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := strings.Join(order, ","); got != "before,reset" {
		t.Fatalf("顺序错误：%s（必须先归位再开库重置）", got)
	}

	resetCalled := false
	err = runPreDatabaseStep(cfg, func(*feature.Context) error { return errors.New("swap pending") }, func() error {
		resetCalled = true
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "Failed to recover before opening database") {
		t.Fatalf("归位失败应终止：%v", err)
	}
	if resetCalled {
		t.Fatal("归位失败后不得再打开数据库执行重置")
	}
}

// 重置管理员密码后连接必须在返回前关闭；否则 os.Exit/退出会留下未收尾的连接。
func TestResetAdminPasswordClosesConnection(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "reset.db")
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&database.User{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := db.Create(&database.User{Username: "admin", Password: "old-hash", Role: "admin", Status: 1, AuthVersion: 1}).Error; err != nil {
		t.Fatalf("create admin: %v", err)
	}

	if err := resetAdminPasswordWith(func() (*gorm.DB, error) { return db, nil }); err != nil {
		t.Fatalf("reset failed: %v", err)
	}
	sqlDB, err := db.DB()
	if err == nil {
		if pingErr := sqlDB.Ping(); pingErr == nil {
			t.Fatal("reset 返回后数据库连接仍打开，应在退出前显式关闭")
		}
	}

	// 重新打开同一文件核对密码确实已重置且 auth_version 递增。
	reopen, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("reopen db: %v", err)
	}
	var got database.User
	if err := reopen.Where("username = ?", "admin").First(&got).Error; err != nil {
		t.Fatalf("read admin: %v", err)
	}
	if got.Password == "old-hash" || got.AuthVersion != 2 {
		t.Fatalf("管理员密码未重置：password=%q auth_version=%d", got.Password, got.AuthVersion)
	}
}

// 打开数据库失败时错误要带上下文并直接返回，不能误导成重置成功。
func TestResetAdminPasswordOpenError(t *testing.T) {
	err := resetAdminPasswordWith(func() (*gorm.DB, error) { return nil, errors.New("boom") })
	if err == nil || !strings.Contains(err.Error(), "Failed to connect database") {
		t.Fatalf("open error message = %v", err)
	}
}
