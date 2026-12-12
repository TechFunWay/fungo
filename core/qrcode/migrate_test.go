package qrcode

import (
	"net/http"
	"testing"
	"time"

	"github.com/TechFunWay/appforge/core/database"
	"github.com/TechFunWay/appforge/core/sysconfig"
	"github.com/TechFunWay/appforge/core/version"

	"gorm.io/gorm"
)

// legacySchema 是 v0.0.6 及之前底座建出来的真实表结构（列、约束、索引逐字抄自一次
// 旧库的 sqlite_master dump）。用原始 SQL 建表，才能证明「新代码 + 老库」这条升级路径
// 真的走得通，而不是靠新模型自己建出来的表蒙混过关。
var legacySchema = []string{
	"CREATE TABLE `qr_code_stats` (`id` integer PRIMARY KEY AUTOINCREMENT,`content` text NOT NULL,`size` integer,`created_at` datetime)",
	"CREATE INDEX `idx_qr_code_stats_content` ON `qr_code_stats`(`content`)",
	"CREATE INDEX `idx_qr_code_stats_created_at` ON `qr_code_stats`(`created_at`)",
}

// newLegacyQRDB 造一份升级前的库：老结构 + 两条带明文的旧行 + 0.0.1 的旧迁移记录
// （旧记录的 module 与 status 都是空串，正是框架 0.0.6 回填迁移要处理的历史形态）。
func newLegacyQRDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := newQRDBWithoutConfigs(t)
	if err := db.Migrator().DropTable(&QRCodeStat{}); err != nil {
		t.Fatalf("drop new table: %v", err)
	}
	for _, stmt := range legacySchema {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatalf("create legacy schema: %v", err)
		}
	}
	for _, r := range []struct {
		content string
		ageDays int
	}{
		{secret, 100},
		{"https://techfunway.wycto.cn", 300},
	} {
		if err := db.Exec("INSERT INTO qr_code_stats (content, size, created_at) VALUES (?, ?, ?)",
			r.content, 256, time.Now().AddDate(0, 0, -r.ageDays)).Error; err != nil {
			t.Fatalf("seed legacy row: %v", err)
		}
	}
	if err := db.Exec("INSERT INTO upgrade_records (module, version, name, status, upgraded_at) VALUES (?, ?, ?, ?, ?)",
		"", "0.0.1", "qrcode_seed_default_stat", "", time.Now().AddDate(0, 0, -320)).Error; err != nil {
		t.Fatalf("seed legacy upgrade record: %v", err)
	}
	return db
}

// upgradeLegacy 按底座的启动顺序升级存量库：AutoMigrate 之后跑 RunUpgrades。
func upgradeLegacy(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := database.AutoMigrate(db); err != nil {
		t.Fatalf("存量库 AutoMigrate 失败: %v", err)
	}
	if err := database.RunUpgrades(db, "0.1.0", database.Upgrades); err != nil {
		t.Fatalf("存量库 RunUpgrades 失败: %v", err)
	}
}

// TestLegacyDatabaseUpgradesAndStaysReadable 要求 5 最后一条 / 要求 3：
// 带明文的旧库升级后必须照旧可读写，历史行不能丢、也不能被静默改写。
func TestLegacyDatabaseUpgradesAndStaysReadable(t *testing.T) {
	db := newLegacyQRDB(t)
	upgradeLegacy(t, db)

	rows := allStats(t, db)
	if len(rows) != 2 {
		t.Fatalf("旧行数 = %d, want 2（迁移不许静默删行）", len(rows))
	}
	if rows[0].Content != secret {
		t.Fatalf("旧行原文被改写了: %q", rows[0].Content)
	}
	if rows[0].Fingerprint != fpSecret {
		t.Fatalf("旧行没回填指纹: %+v", rows[0])
	}
	if rows[0].ContentBytes != len(secret) {
		t.Fatalf("旧行没回填字节数: %+v", rows[0])
	}
	if rows[0].Size != 256 || rows[0].CreatedAt.IsZero() {
		t.Fatalf("旧行的尺寸/时间被破坏了: %+v", rows[0])
	}

	// 升级后仍可写入：走一次真实出图请求。
	if w := doQR(t, newPublicRouter(db), "/api/qrcode?content="+urlQuery("https://after-upgrade.example")); w.Code != http.StatusOK {
		t.Fatalf("升级后出图失败: status = %d body=%s", w.Code, w.Body.String())
	}
	rows = allStats(t, db)
	if len(rows) != 3 {
		t.Fatalf("升级后写入统计失败，行数 = %d, want 3", len(rows))
	}
	if rows[2].Content != "" {
		t.Fatalf("升级后新行仍写入原文: %q", rows[2].Content)
	}
	if rows[2].Fingerprint != Fingerprint("https://after-upgrade.example") {
		t.Fatalf("新行指纹不对: %+v", rows[2])
	}

	// 迁移记录：老记录的 module 被回填成 app，本轮两条新迁移落在 qrcode 域。
	var records []database.UpgradeRecord
	if err := db.Order("version").Find(&records).Error; err != nil {
		t.Fatal(err)
	}
	var legacyAppBackfilled, backfillDone, dropIdxDone bool
	for _, rec := range records {
		switch {
		case rec.Module == "app" && rec.Version == "0.0.1":
			legacyAppBackfilled = true
		case rec.Module == moduleName && rec.Version == migBackfillDigestVersion:
			backfillDone = true
		case rec.Module == moduleName && rec.Version == migDropContentIdxVersion:
			dropIdxDone = true
		}
	}
	if !legacyAppBackfilled || !backfillDone || !dropIdxDone {
		t.Fatalf("迁移记录不完整 legacy=%v backfill=%v dropIdx=%v records=%+v",
			legacyAppBackfilled, backfillDone, dropIdxDone, records)
	}
}

// TestLegacyUpgradeDropsPlaintextIndex content 上的老索引会把原文多存一份，
// AutoMigrate 又永不掉索引，所以必须由本轮迁移显式删掉。
func TestLegacyUpgradeDropsPlaintextIndex(t *testing.T) {
	db := newLegacyQRDB(t)
	if count := countIndexes(t, db, legacyContentIndex); count != 1 {
		t.Fatalf("升级前 content 索引数 = %d, want 1（构造数据没建对）", count)
	}

	upgradeLegacy(t, db)

	if count := countIndexes(t, db, legacyContentIndex); count != 0 {
		t.Fatalf("升级后 content 索引还在（%d 个），明文仍会在索引页留一份", count)
	}
	if count := countIndexes(t, db, "idx_qr_code_stats_fingerprint"); count != 1 {
		t.Fatalf("指纹索引没建上: %d", count)
	}
}

// TestUpgradeIdempotent 升级要能重复执行：第二次跑不报错、不重复回填、不丢行、不改写。
func TestUpgradeIdempotent(t *testing.T) {
	db := newLegacyQRDB(t)
	upgradeLegacy(t, db)
	first := allStats(t, db)

	// 模拟「迁移记录被误删 / 换实例重跑」：直接再调一次这两个函数本身。
	if err := backfillStatFingerprint(db); err != nil {
		t.Fatalf("second backfill: %v", err)
	}
	if err := dropLegacyContentIndex(db); err != nil {
		t.Fatalf("second drop index: %v", err)
	}
	if err := database.RunUpgrades(db, "0.1.0", database.Upgrades); err != nil {
		t.Fatalf("second RunUpgrades: %v", err)
	}

	second := allStats(t, db)
	if len(second) != len(first) {
		t.Fatalf("重跑迁移改变了行数: %d -> %d", len(first), len(second))
	}
	for i := range second {
		if second[i].Fingerprint != first[i].Fingerprint || second[i].Content != first[i].Content {
			t.Fatalf("重跑迁移改写了第 %d 行: %+v vs %+v", i, first[i], second[i])
		}
	}
}

// TestBackfillSkipsWhenContentColumnMissing 老库被别的分支改过（没有 content 列）时，
// 迁移必须跳过而不是报错——报错就等于让存量库启动即失败。
func TestBackfillSkipsWhenContentColumnMissing(t *testing.T) {
	db := newQRDBWithoutConfigs(t)
	if err := db.Migrator().DropTable(&QRCodeStat{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("CREATE TABLE `qr_code_stats` (`id` integer PRIMARY KEY AUTOINCREMENT,`size` integer,`created_at` datetime)").Error; err != nil {
		t.Fatal(err)
	}

	if err := backfillStatFingerprint(db); err != nil {
		t.Fatalf("缺 content 列时必须跳过而不是报错: %v", err)
	}
	if err := database.AutoMigrate(db); err != nil {
		t.Fatalf("这种库也要能继续 AutoMigrate: %v", err)
	}
}

// TestBackfillHandlesEmptyAndNullContent 老库里 content 为空串或 NULL 的脏行不许把迁移炸掉。
func TestBackfillHandlesEmptyAndNullContent(t *testing.T) {
	db := newLegacyQRDB(t)
	if err := db.Exec("INSERT INTO qr_code_stats (content, size, created_at) VALUES (?, 256, ?)",
		"", time.Now()).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO qr_code_stats (content, size, created_at) VALUES (NULL, 256, ?)",
		time.Now()).Error; err != nil {
		t.Log("这版 SQLite 拒绝 NULL content（列是 NOT NULL），跳过")
	}

	upgradeLegacy(t, db)

	var last QRCodeStat
	if err := db.Order("id desc").First(&last).Error; err != nil {
		t.Fatal(err)
	}
	if last.Fingerprint != "" {
		t.Fatalf("空原文不该被算出指纹（会把空值和真实内容混成一桶）: %+v", last)
	}
}

// TestMigrationVersionsAreOrdered 本轮新增迁移的版本号必须落在框架回填迁移 0.0.6 之后：
// upgrade.go 写死了「0.0.6 排在一切带 Module 的迁移之前」，靠 SemVer 升序保证。
// 这条测试挡住以后随手插一个 0.0.2 号段的模块迁移把不变式撞坏。
func TestMigrationVersionsAreOrdered(t *testing.T) {
	seen := map[string]bool{}
	for _, u := range database.Upgrades {
		if u.Module != moduleName {
			continue
		}
		key := u.Module + "@" + u.Version
		if seen[key] {
			t.Fatalf("模块 %s 重复声明版本 %s", u.Module, u.Version)
		}
		seen[key] = true
		cmp, err := version.Compare(u.Version, "0.0.6")
		if err != nil {
			t.Fatalf("版本号非法 %s: %v", u.Version, err)
		}
		if cmp <= 0 {
			t.Fatalf("模块迁移 %s 必须排在框架回填迁移 0.0.6 之后", key)
		}
		if u.Name == "" || u.Upgrade == nil {
			t.Fatalf("迁移 %s 缺 Name 或 Upgrade", key)
		}
	}
	if len(seen) != 2 {
		t.Fatalf("qrcode 模块应该有回填 + 掉索引两条迁移，实际 %d 条: %v", len(seen), seen)
	}
}

// TestLegacyUpgradeEndToEnd 把整条真实启动顺序跑一遍，验证要求 3：
// 老库 → AutoMigrate → RunUpgrades → InitDefaultConfigs → 出图 → 管理端统计 → 清理。
// 这条测试是整个改动最重要的回归：任何一环把存量库堵住（启动即失败）都会在这里红。
func TestLegacyUpgradeEndToEnd(t *testing.T) {
	// 1. 升级前的库：旧结构 + 两条带明文的旧行（旧行没有指纹列）。
	db := newQRDBWithoutConfigs(t)
	if err := db.Migrator().DropTable(&QRCodeStat{}); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range legacySchema {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatalf("建老表失败: %v", err)
		}
	}
	for _, content := range []string{secret, "https://techfunway.wycto.cn"} {
		if err := db.Exec("INSERT INTO qr_code_stats (content, size, created_at) VALUES (?, 256, ?)",
			content, time.Now().AddDate(0, 0, -10)).Error; err != nil {
			t.Fatalf("灌旧数据失败: %v", err)
		}
	}

	// 2. 底座启动顺序：AutoMigrate 加新列，RunUpgrades 跑数据迁移，再补默认配置。
	if err := database.AutoMigrate(db); err != nil {
		t.Fatalf("存量库 AutoMigrate 失败: %v", err)
	}
	if err := database.RunUpgrades(db, "0.1.0", database.Upgrades); err != nil {
		t.Fatalf("存量库 RunUpgrades 失败: %v", err)
	}
	if err := sysconfig.InitDefaultConfigs(db); err != nil {
		t.Fatalf("InitDefaultConfigs 失败: %v", err)
	}

	// 3. 旧行仍在，只被补出指纹与字节数，原文没被动过（此时开关还是默认的关）。
	var legacy []QRCodeStat
	if err := db.Order("id").Find(&legacy).Error; err != nil {
		t.Fatalf("升级后读旧行失败: %v", err)
	}
	if len(legacy) != 2 {
		t.Fatalf("旧行数 = %d, want 2", len(legacy))
	}
	if legacy[0].Fingerprint != fpSecret || legacy[0].Content != secret || legacy[0].ContentBytes != len(secret) {
		t.Fatalf("旧行不该被迁移改写: %+v", legacy[0])
	}

	// 4. 出图与统计链路照常，新行不留原文。
	newContent := "https://new-request.example"
	if w := doQR(t, newPublicRouter(db), "/api/qrcode?content="+urlQuery(newContent)); w.Code != http.StatusOK {
		t.Fatalf("升级后出图失败: %d %s", w.Code, w.Body.String())
	}
	rows := allStats(t, db)
	if len(rows) != 3 {
		t.Fatalf("升级后写入统计失败，行数 = %d", len(rows))
	}
	if rows[2].Content != "" || rows[2].Fingerprint != Fingerprint(newContent) {
		t.Fatalf("升级后新行口径不对: %+v", rows[2])
	}

	// 5. 管理端统计如实报出「库里还有 2 行历史明文」。
	data := decodeData(t, doQR(t, newAdminRouter(db), "/api/qrcode/admin/stats").Body.String())
	if data["rows_with_content"] != float64(2) {
		t.Fatalf("rows_with_content = %v, want 2", data["rows_with_content"])
	}

	// 6. 清理任务（默认开关关闭）抹掉历史明文，统计行本身保留。
	Cleanup(db)
	var remaining int64
	if err := db.Model(&QRCodeStat{}).Where("content <> ?", "").Count(&remaining).Error; err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("默认口径下清理后仍剩 %d 行明文", remaining)
	}
	if got := len(allStats(t, db)); got != 3 {
		t.Fatalf("清理不该删未过期统计行，剩 %d 行", got)
	}

	// 7. 清完再查管理端：0 行明文、3 行统计。
	data = decodeData(t, doQR(t, newAdminRouter(db), "/api/qrcode/admin/stats").Body.String())
	if data["rows_with_content"] != float64(0) || data["total"] != float64(3) {
		t.Fatalf("清理后的统计口径不对: %v", data)
	}
}

func countIndexes(t *testing.T, db *gorm.DB, name string) int {
	t.Helper()
	var count int64
	if err := db.Raw("SELECT count(*) FROM sqlite_master WHERE type = ? AND name = ?", "index", name).
		Scan(&count).Error; err != nil {
		t.Fatal(err)
	}
	return int(count)
}
