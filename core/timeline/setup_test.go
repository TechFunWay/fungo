package timeline

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/TechFunWay/appforge/core/database"
	"github.com/TechFunWay/appforge/core/space"
	"github.com/TechFunWay/appforge/core/sysconfig"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// newTimelineDB 起一份真实 SQLite（照 core/qrcode 的写法），走底座自己的
// AutoMigrate + InitDefaultConfigs，保证测的是应用实际启动路径。
// 顺手把空间域两张表也迁好（RegisterModels 空白 import 了 core/space 就在全家桶里）。
func newTimelineDB(t *testing.T) *gorm.DB {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db, err := database.InitDB(filepath.Join(t.TempDir(), "timeline.db"))
	if err != nil {
		t.Fatalf("init db: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB(db) })
	if err := database.AutoMigrate(db); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	if err := sysconfig.InitDefaultConfigs(db); err != nil {
		t.Fatalf("init configs: %v", err)
	}
	return db
}

// newTimelineDBWithoutConfigs 验证「timeline_enabled 还没落库」的回落口径。
func newTimelineDBWithoutConfigs(t *testing.T) *gorm.DB {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db, err := database.InitDB(filepath.Join(t.TempDir(), "timeline-noconfig.db"))
	if err != nil {
		t.Fatalf("init db: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB(db) })
	if err := database.AutoMigrate(db); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	return db
}

func mustSetConfig(t *testing.T, db *gorm.DB, key, value string) {
	t.Helper()
	if err := sysconfig.UpdateConfig(db, key, value, 0); err != nil {
		t.Fatalf("set config %s: %v", key, err)
	}
}

func enableTimeline(t *testing.T, db *gorm.DB) {
	t.Helper()
	mustSetConfig(t, db, ConfigEnabled, "true")
}

// timelineUser 建一个账号并（可选）加进空间，返回账号 ID。
func timelineUser(t *testing.T, db *gorm.DB, name string, spaceID uint, role string) uint {
	t.Helper()
	u := database.User{Username: name, Password: "x", Role: "user", Status: 1, AuthVersion: 1}
	if err := db.Create(&u).Error; err != nil {
		t.Fatalf("seed user %s: %v", name, err)
	}
	if spaceID != 0 {
		m := space.SpaceMember{SpaceID: spaceID, UserID: u.ID, Role: role, JoinedAt: time.Now()}
		if err := db.Create(&m).Error; err != nil {
			t.Fatalf("seed member %s: %v", name, err)
		}
	}
	return u.ID
}

// timelineSpace 建一个家庭空间，返回空间 ID。
func timelineSpace(t *testing.T, db *gorm.DB, name string, creatorID uint) uint {
	t.Helper()
	s := space.Space{ID: 0, Name: name, Type: space.TypeFamily, CreatedBy: creatorID}
	if err := db.Create(&s).Error; err != nil {
		t.Fatalf("seed space: %v", err)
	}
	return s.ID
}

func countEvents(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var n int64
	if err := db.Model(&TimelineEvent{}).Count(&n).Error; err != nil {
		t.Fatalf("count events: %v", err)
	}
	return n
}
