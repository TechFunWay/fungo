package qrcode

import (
	"fmt"

	"github.com/TechFunWay/appforge/core/database"
	"github.com/TechFunWay/appforge/core/logger"

	"gorm.io/gorm"
)

// 迁移分域口径（设计 3.2）：0.0.1 是 v0.0.6 之前就以框架域 ("app", "0.0.1")
// 落过记录的历史迁移，身份不能改；本轮新增的两条走模块自己的域
// (qrcode, 0.0.7 / 0.0.8)。带 Module 的迁移版本号必须高于框架的 0.0.6 回填迁移——
// core/database/upgrade.go 写死了「0.0.6 排在一切带 Module 的迁移之前」，靠 SemVer 升序保证。
const (
	migBackfillDigestVersion = "0.0.7"
	migDropContentIdxVersion = "0.0.8"
)

// legacyContentIndex 是老版本给 content 列建的索引名（GORM 命名策略 idx_<表>_<列>）。
// 原文在库文件里其实存了两份：表里一份、索引页一份；AutoMigrate 又永不掉索引，
// 所以「默认不留原文」必须把这条索引一起收掉，否则明文还能从索引页里捞出来。
const legacyContentIndex = "idx_qr_code_stats_content"

// backfillChunkSize 是回填历史行的分批大小：老库可能攒了几十万条统计，
// 一次全表读会把内存和写事务都拖长（SQLite 只有一个写连接）。
const backfillChunkSize = 500

func init() {
	// 0.0.1：只在新库（一张统计都没有）时补一行示范统计。
	//
	// 旧实现往 Content 里写死了一条站点 URL——那与「默认不留原文」自相矛盾，所以换成
	// newStat。这里改的是已发布迁移的函数体、没动版本号：跑过的库按 (module, version)
	// 判重不会重跑，函数体只影响全新库，目的是让范本从第一条数据起就不示范留原文。
	database.Upgrades = append(database.Upgrades, database.Upgrade{
		Version: "0.0.1",
		Name:    "qrcode_seed_default_stat",
		Upgrade: seedDefaultStat,
	})

	// 0.0.7：给 v0.0.6 之前逐请求写入的历史行补上指纹与字节数。
	database.Upgrades = append(database.Upgrades, database.Upgrade{
		Module:  moduleName,
		Version: migBackfillDigestVersion,
		Name:    "qrcode_stat_backfill_fingerprint",
		Upgrade: backfillStatFingerprint,
	})

	// 0.0.8：删掉 content 上的老索引。DDL 不包事务（同框架 0.0.6 与 rental 0.5.1 先例）。
	database.Upgrades = append(database.Upgrades, database.Upgrade{
		Module:  moduleName,
		Version: migDropContentIdxVersion,
		Name:    "qrcode_stat_drop_content_index",
		NoTx:    true,
		Upgrade: dropLegacyContentIndex,
	})
}

// seedDefaultStat 给全新库留一行示范统计（只落指纹，不落原文）。
func seedDefaultStat(db *gorm.DB) error {
	var count int64
	if err := db.Model(&QRCodeStat{}).Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	stat := newStat("https://techfunway.wycto.cn", defaultSizePx)
	return db.Create(&stat).Error
}

// backfillStatFingerprint 给历史行补 fingerprint / content_bytes。
//
// 只做加法：**不删原文、不改行、不丢数据**。存量明文交给保留期清理任务按策略收敛，
// 迁移本身因此永远可重跑、可回滚，不会因为一条坏配置就把人的历史数据洗掉。
//
// 兼容要点（存量库不许启动即失败）：
//   - 新列可空，老行读出来是 Go 零值（NULL 扫描已实测），所以这里同时判 = ? 与 IS NULL；
//   - content 列不存在（库被别的分支改过）时跳过并记 WARN，而不是报错挡死启动。
func backfillStatFingerprint(db *gorm.DB) error {
	if !db.Migrator().HasColumn(&QRCodeStat{}, "content") {
		logger.Warn("qrcode: 统计没有 content 列，跳过指纹回填")
		return nil
	}

	var lastID uint
	var touched int64
	for {
		var rows []QRCodeStat
		if err := db.Where("id > ? AND content <> ? AND (fingerprint = ? OR fingerprint IS NULL)",
			lastID, "", "").Order("id").Limit(backfillChunkSize).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			break
		}
		for i := range rows {
			row := rows[i]
			updates := map[string]interface{}{
				"fingerprint":   Fingerprint(row.Content),
				"content_bytes": len(row.Content),
			}
			if err := db.Model(&QRCodeStat{}).Where("id = ?", row.ID).Updates(updates).Error; err != nil {
				// 报错只带 id：迁移上下文里不许出现被处理的原文。
				return fmt.Errorf("回填二维码统计指纹 id=%d: %w", row.ID, err)
			}
		}
		touched += int64(len(rows))
		lastID = rows[len(rows)-1].ID
	}

	if touched > 0 {
		logger.Info("qrcode: 已为 %d 行历史统计补上内容指纹（原文不动，由保留期清理收敛）", touched)
	}
	return nil
}

// dropLegacyContentIndex 删掉 content 上的老索引。存在性判断让它在老库/新库都可重入；
// 索引不是数据，删掉不丢任何统计行。
func dropLegacyContentIndex(db *gorm.DB) error {
	// 原先裸写 DROP INDEX IF EXISTS：那是 SQLite/MariaDB 方言，MySQL 8 直接语法错。
	// Migrator 按方言翻译；传模型结构体而不是表名字符串——表名由 GORM NamingStrategy
	// 解析（本表实际是 qr_code_stats），手抄表名抄错一次就静默漏删（本轮真机踩过）。
	if !db.Migrator().HasIndex(&QRCodeStat{}, legacyContentIndex) {
		return nil
	}
	return db.Migrator().DropIndex(&QRCodeStat{}, legacyContentIndex)
}
