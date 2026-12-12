package timeline

import (
	"strings"
	"testing"
	"time"

	"github.com/TechFunWay/appforge/core/scheduler"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// insertRowWithAge 直接插一行指定发生时间的条目（绕开 Append 的默认值，构造历史数据）。
func insertRowWithAge(t *testing.T, db *gorm.DB, ageDays int) uint {
	t.Helper()
	row := &TimelineEvent{
		SpaceID: 1, Module: "chore", Kind: "occurrence", Action: "done",
		Title: "老条目", OccurredAt: time.Now().UTC().AddDate(0, 0, -ageDays),
	}
	row.DedupKey = buildDedupKey(row)
	if err := db.Create(row).Error; err != nil {
		t.Fatalf("insert aged row: %v", err)
	}
	return row.ID
}

func TestCleanupDeletesByRetentionDays(t *testing.T) {
	db := newTimelineDB(t)
	old := insertRowWithAge(t, db, 91)
	fresh := insertRowWithAge(t, db, 1)
	mustSetConfig(t, db, ConfigRetentionDays, "90")

	cleanup(db)

	var ids []uint
	if err := db.Model(&TimelineEvent{}).Order("id").Pluck("id", &ids).Error; err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != fresh {
		t.Fatalf("保留 90 天的清理结果 = %v, want 只剩 %d", ids, fresh)
	}
	_ = old
}

func TestCleanupZeroKeepsForever(t *testing.T) {
	db := newTimelineDB(t)
	ancient := insertRowWithAge(t, db, 3650)
	mustSetConfig(t, db, ConfigRetentionDays, "0")
	cleanup(db)
	var n int64
	if err := db.Model(&TimelineEvent{}).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("保留天数 0 应永久保留，实际剩 %d 行", n)
	}
	_ = ancient
}

func TestCleanupFallsBackToDefaultOnBadConfig(t *testing.T) {
	db := newTimelineDB(t)
	old := insertRowWithAge(t, db, 91)
	fresh := insertRowWithAge(t, db, 89)
	mustSetConfig(t, db, ConfigRetentionDays, "abc")
	cleanup(db)
	var ids []uint
	if err := db.Model(&TimelineEvent{}).Order("id").Pluck("id", &ids).Error; err != nil {
		t.Fatal(err)
	}
	// 坏配置按注册默认 90 天：91 天前的删，89 天前的留。
	if len(ids) != 1 || ids[0] != fresh {
		t.Fatalf("坏配置回落清理结果 = %v, want [%d]（%d 应删）", ids, fresh, old)
	}
}

func TestCleanupNoConfigRowUsesDefault(t *testing.T) {
	// 配置行还没落库（InitDefaultConfigs 没跑）：回落注册默认 90 天而不是报错。
	db := newTimelineDBWithoutConfigs(t)
	insertRowWithAge(t, db, 91)
	insertRowWithAge(t, db, 10)
	cleanup(db)
	var n int64
	if err := db.Model(&TimelineEvent{}).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("未落配置时应按默认 90 天清理，实际剩 %d 行", n)
	}
}

func TestCleanupSurvivesBrokenConfigRead(t *testing.T) {
	// system_configs 表不存在（极老库/装配漏迁移）：GetConfig 报“no such table”，
	// 清理任务只记日志直接返回，不能 panic、也不能删数据。
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&TimelineEvent{}); err != nil {
		t.Fatal(err)
	}
	keep := insertRowWithAge(t, db, 400)
	cleanup(db)
	var n int64
	if err := db.Model(&TimelineEvent{}).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("读配置失败时不该删任何行: %d", n)
	}
	_ = keep
}

func TestCleanupTolerantToNil(t *testing.T) {
	cleanup(nil) // 不许 panic
}

func TestRegisterCleanupIdempotent(t *testing.T) {
	db := newTimelineDB(t)
	RegisterCleanup(db)
	RegisterCleanup(db) // 第二次必须被 sync.Once 吃掉
	hits := 0
	for _, j := range scheduler.All() {
		if j.Name == "timeline-cleanup" {
			hits++
		}
	}
	if hits != 1 {
		t.Fatalf("重复注册产生了 %d 个清理任务，应恰好 1 个", hits)
	}
}

func TestBuildDedupKeySeparatesFieldJumbles(t *testing.T) {
	// 「ab.c」vs「a.b」这类拼接歧义必须派生出不同键（\x1f 分隔符的意义）。
	mk := func(module, kind string) string {
		return buildDedupKey(&TimelineEvent{
			SpaceID: 1, Module: module, Kind: kind, Action: "x",
			OccurredAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		})
	}
	if mk("ab", "c") == mk("a", "bc") {
		t.Fatal("字段错位派生出同一去重键")
	}
	if mk("a", "b") != mk("a", "b") {
		t.Fatal("同字段派生不稳定")
	}
}

func TestTruncateAndClampHelpers(t *testing.T) {
	if got := truncateRunes("中文abc", 3); got != "中文a" {
		t.Fatalf("truncateRunes: %q", got)
	}
	if got := truncateRunes("short", 10); got != "short" {
		t.Fatalf("短串不该动: %q", got)
	}
	// 中日韩多字节被截在 rune 中间时必须回退到合法边界。
	ref := "chore:occurrence:" + strings.Repeat("家", 200)
	cut := clampSubjectRef(ref)
	if len(cut) > MaxSubjectRefLen || !utf8Valid(cut) {
		t.Fatalf("clampSubjectRef 产出非法: len=%d", len(cut))
	}
}

func utf8Valid(s string) bool {
	for _, r := range s {
		if r == 0xFFFD {
			return false
		}
	}
	return true
}
