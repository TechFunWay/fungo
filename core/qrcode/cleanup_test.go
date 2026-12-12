package qrcode

import (
	"testing"
	"time"

	"github.com/TechFunWay/appforge/core/apps"
	"github.com/TechFunWay/appforge/core/scheduler"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// insertStat 直接插一行统计（可指定年龄与是否带原文），用来构造清理任务的输入。
func insertStat(t *testing.T, db *gorm.DB, content string, plaintext string, ageDays int) QRCodeStat {
	t.Helper()
	row := QRCodeStat{
		Fingerprint:  Fingerprint(content),
		ContentBytes: len(content),
		Content:      plaintext,
		Size:         defaultSizePx,
		CreatedAt:    time.Now().AddDate(0, 0, -ageDays),
	}
	if err := db.Create(&row).Error; err != nil {
		t.Fatalf("insert stat: %v", err)
	}
	return row
}

// TestCleanupDeletesExpiredRowsOnly 要求 5 第三条：删除过期行、不动未过期行。
func TestCleanupDeletesExpiredRowsOnly(t *testing.T) {
	db := newQRDB(t)
	mustSetConfig(t, db, ConfigStatRetentionDays, "30")

	old := insertStat(t, db, "old-content", "", 31)
	justInTime := insertStat(t, db, "recent-content", "", 29)
	fresh := insertStat(t, db, "today-content", "", 0)

	Cleanup(db)

	var ids []uint
	if err := db.Model(&QRCodeStat{}).Order("id").Pluck("id", &ids).Error; err != nil {
		t.Fatal(err)
	}
	if len(ids) != 2 || ids[0] != justInTime.ID || ids[1] != fresh.ID {
		t.Fatalf("保留 30 天的清理结果 = %v, want 只剩 %v 与 %v", ids, justInTime.ID, fresh.ID)
	}
	for _, id := range ids {
		if id == old.ID {
			t.Fatal("过期行没被删掉")
		}
	}
}

// TestCleanupKeepsRowsWhenRetentionDisabled 保留天数 0 = 永久保留统计行
// （与 log_retention_days 的 0 同口径），但行内原文照样按上限收敛。
func TestCleanupKeepsRowsWhenRetentionDisabled(t *testing.T) {
	db := newQRDB(t)
	mustSetConfig(t, db, ConfigStatRetentionDays, "0")
	mustSetConfig(t, db, ConfigRetainContent, "true")

	ancient := insertStat(t, db, "ancient", "ancient-plaintext", 400)
	Cleanup(db)

	var count int64
	if err := db.Model(&QRCodeStat{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("保留天数 0 时不该删行，实际剩 %d 行", count)
	}
	if got := rawContent(t, db, ancient.ID); got != "" {
		t.Fatalf("超过原文保留上限的明文没被抹掉: %q", got)
	}
}

// TestCleanupScrubsPlaintextAfterContentRetention 要求 5 第二条里的「保留期生效」：
// 开着留存时，超过原文保留期的行只抹明文、保留统计行本身。
func TestCleanupScrubsPlaintextAfterContentRetention(t *testing.T) {
	db := newQRDB(t)
	mustSetConfig(t, db, ConfigRetainContent, "true")
	mustSetConfig(t, db, ConfigContentRetentionDays, "5")
	mustSetConfig(t, db, ConfigStatRetentionDays, "0") // 只观察原文列，排除删行干扰

	stale := insertStat(t, db, "stale", "stale-plaintext", 6)
	fresh := insertStat(t, db, "fresh", "fresh-plaintext", 1)

	Cleanup(db)

	if got := rawContent(t, db, stale.ID); got != "" {
		t.Fatalf("超过 5 天的原文没被抹掉: %q", got)
	}
	if got := rawContent(t, db, fresh.ID); got != "fresh-plaintext" {
		t.Fatalf("保留期内的原文被误抹: %q", got)
	}

	var row QRCodeStat
	if err := db.First(&row, stale.ID).Error; err != nil {
		t.Fatal(err)
	}
	if row.Fingerprint != Fingerprint("stale") || row.ContentBytes != len("stale") {
		t.Fatalf("抹明文时把统计字段一起改了: %+v", row)
	}
}

// TestCleanupScrubsEveryPlaintextWhenSwitchOff 关掉开关（默认口径）后，
// 清理任务要把库里残留的所有明文抹掉——包括升级前逐请求写入的历史行。
func TestCleanupScrubsEveryPlaintextWhenSwitchOff(t *testing.T) {
	db := newQRDB(t)
	mustSetConfig(t, db, ConfigRetainContent, "true")
	kept := insertStat(t, db, "still-fresh", "fresh-plaintext", 0)
	mustSetConfig(t, db, ConfigRetainContent, "false")

	// 构造一行「有明文、没指纹」的老库行（v0.0.6 之前的写法），
	// 验证清理任务不依赖指纹是否存在，也不会漏掉它。
	if err := db.Exec("INSERT INTO qr_code_stats (content, fingerprint, content_bytes, size, created_at) VALUES (?, ?, 0, 256, ?)",
		"legacy-plaintext", "", time.Now().AddDate(0, 0, -3)).Error; err != nil {
		t.Fatal(err)
	}

	Cleanup(db)

	var remaining int64
	if err := db.Model(&QRCodeStat{}).Where("content <> ?", "").Count(&remaining).Error; err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("开关关闭后仍剩 %d 行明文未收敛", remaining)
	}
	if got := rawContent(t, db, kept.ID); got != "" {
		t.Fatalf("刚写入的原文没被抹掉: %q", got)
	}
}

// TestCleanupInvalidConfigFallsBack 脏配置不许放大删除范围：值留空 / 非法 / 负数时
// 一律回落到默认 30 天，绝不把「读不出来」当成「全删」。
func TestCleanupInvalidConfigFallsBack(t *testing.T) {
	for _, raw := range []string{"", "abc", "-1"} {
		t.Run("raw="+raw, func(t *testing.T) {
			db := newQRDB(t)
			mustSetConfig(t, db, ConfigStatRetentionDays, raw)
			old := insertStat(t, db, "old", "", 31)
			recent := insertStat(t, db, "recent", "", 3)

			Cleanup(db)

			var ids []uint
			if err := db.Model(&QRCodeStat{}).Order("id").Pluck("id", &ids).Error; err != nil {
				t.Fatal(err)
			}
			if len(ids) != 1 || ids[0] != recent.ID {
				t.Fatalf("非法保留天数 %q 的清理结果 = %v, want 只删 %v", raw, ids, old.ID)
			}
		})
	}
}

// TestCleanupHonorsLongStatRetention 管理员显式配了超长统计保留期（3000 天）时统计行不被删；
// 但原文仍然受原文保留期上限约束——两个口径互不越界。
func TestCleanupHonorsLongStatRetention(t *testing.T) {
	db := newQRDB(t)
	mustSetConfig(t, db, ConfigStatRetentionDays, "3000")
	mustSetConfig(t, db, ConfigRetainContent, "true")
	old := insertStat(t, db, "old", "old-plaintext", 400)

	Cleanup(db)

	var count int64
	if err := db.Model(&QRCodeStat{}).Where("id = ?", old.ID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatal("3000 天保留期内不该删除统计行")
	}
	if got := rawContent(t, db, old.ID); got != "" {
		t.Fatalf("统计行留多久都行，但原文必须按上限抹掉，实际 = %q", got)
	}
}

// TestCleanupChunksPastBatchSize 历史明文超过分批大小时要全部收敛（验证游标推进正确）。
func TestCleanupChunksPastBatchSize(t *testing.T) {
	db := newQRDB(t)
	mustSetConfig(t, db, ConfigStatRetentionDays, "0")
	const rows = scrubChunkSize + 7
	for i := 0; i < rows; i++ {
		if err := db.Exec("INSERT INTO qr_code_stats (content, fingerprint, content_bytes, size, created_at) VALUES (?, ?, 4, 256, ?)",
			"legacy", "", time.Now().AddDate(0, 0, -60)).Error; err != nil {
			t.Fatal(err)
		}
	}

	Cleanup(db)

	var remaining int64
	if err := db.Model(&QRCodeStat{}).Where("content <> ?", "").Count(&remaining).Error; err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("分批收敛漏了 %d 行", remaining)
	}
	var total int64
	if err := db.Model(&QRCodeStat{}).Count(&total).Error; err != nil {
		t.Fatal(err)
	}
	if total != rows {
		t.Fatalf("清理不该删行：剩 %d 行, want %d", total, rows)
	}
}

// TestPurgePlaintextClearsEverythingImmediately 显式清除要一次抹干净、幂等、不动统计行。
func TestPurgePlaintextClearsEverythingImmediately(t *testing.T) {
	db := newQRDB(t)
	mustSetConfig(t, db, ConfigRetainContent, "true")
	insertStat(t, db, "a", "plain-a", 0)
	insertStat(t, db, "b", "plain-b", 1)

	n, err := PurgePlaintext(db)
	if err != nil {
		t.Fatalf("purge: %v", err)
	}
	if n != 2 {
		t.Fatalf("PurgePlaintext 抹掉 %d 行, want 2", n)
	}
	var remaining int64
	if err := db.Model(&QRCodeStat{}).Where("content <> ?", "").Count(&remaining).Error; err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("清除后仍剩 %d 行明文", remaining)
	}
	var total int64
	if err := db.Model(&QRCodeStat{}).Count(&total).Error; err != nil {
		t.Fatal(err)
	}
	if total != 2 {
		t.Fatalf("抹原文不该删统计行，剩 %d 行", total)
	}
	if n, err = PurgePlaintext(db); err != nil || n != 0 {
		t.Fatalf("重复清除要幂等: n=%d err=%v", n, err)
	}
}

// TestRegisterCleanupRegistersOnceJob 照 audit 的写法：sync.Once，重复调用只注册一个任务。
func TestRegisterCleanupRegistersOnceJob(t *testing.T) {
	RegisterCleanup(nil)
	RegisterCleanup(nil)

	count := 0
	var found *scheduler.Job
	jobs := scheduler.All()
	for i := range jobs {
		if jobs[i].Name == "qrcode-stat-cleanup" {
			count++
			found = &jobs[i]
		}
	}
	if count != 1 {
		t.Fatalf("qrcode-stat-cleanup 注册了 %d 次, want 1", count)
	}
	if found == nil {
		t.Fatal("没找到清理任务")
	}
	if found.Daily == "" || !found.RunAtStart {
		t.Fatalf("清理任务调度口径不对: %+v", found)
	}
}

// TestCleanupJobSkipsDisabledModule 模块被停用时清理任务空转（设计 3.1：
// 定时任务在 Run 首行自查内存启停快照，被禁用的模块不许在后台动数据）。
func TestCleanupJobSkipsDisabledModule(t *testing.T) {
	db := newQRDB(t)
	mustSetConfig(t, db, ConfigStatRetentionDays, "1")
	old := insertStat(t, db, "old", "", 5)

	// IsDisabled 读的是 apps 的内存快照，快照由 apps.RegisterRoutes 装载，
	// 所以这里注入 DisabledLoader 后必须再走一次 RegisterRoutes 才生效。
	original := apps.DisabledLoader
	loadSnapshot := func(disabled map[string]bool) {
		apps.DisabledLoader = func(*gorm.DB) (map[string]bool, error) { return disabled, nil }
		r := gin.New()
		apps.RegisterRoutes(r.Group("p"), r.Group("a"), r.Group("m"), db)
	}
	t.Cleanup(func() {
		loadSnapshot(map[string]bool{})
		apps.DisabledLoader = original
	})
	loadSnapshot(map[string]bool{moduleName: true})

	RegisterCleanup(db)
	runCleanupJob(db)

	var count int64
	if err := db.Model(&QRCodeStat{}).Where("id = ?", old.ID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("模块被停用期间清理任务还是删了数据（行 %d 没了）", old.ID)
	}
}
