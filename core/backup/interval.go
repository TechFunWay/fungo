package backup

import (
	"strconv"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/TechFunWay/fungo/core/logger"
	"github.com/TechFunWay/fungo/core/sysconfig"
)

const (
	// backupIntervalKey 自动备份频率配置键（小时数字符串）。
	backupIntervalKey = "backup_interval_hours"

	// backupCheckInterval 是到期检查粒度；配置修改最迟在下一个 tick 生效。
	backupCheckInterval = 5 * time.Minute

	// dailyBackupHour 每天模式的备份时刻（本地时间，沿用框架的 03:00）。
	dailyBackupHour = 3

	// maxBackupIntervalHours 防止 time.Duration 乘法溢出；超出范围按非法值回退 0。
	maxBackupIntervalHours = int((1<<63 - 1) / int64(time.Hour))
)

type latestBackupFunc func(dataDir string) (time.Time, bool, error)

var (
	// 这三个依赖可在测试中替换，生产使用真实时钟、目录扫描与备份创建。
	autoBackupNow    = time.Now
	autoBackupLatest = latestBackup
	autoBackupCreate = Create

	// autoBackupTickMu 保证同一时刻只有一个到期检查/补跑流程。
	autoBackupTickMu sync.Mutex
)

// backupIntervalHours 读取频率配置（小时）：0 为每天 03:00，正数为每 N 小时。
// 缺失、非数字、负数及会溢出 Duration 的值都回退到 0。
func backupIntervalHours(db *gorm.DB) int {
	if db == nil {
		return 0
	}
	v, err := sysconfig.GetConfig(db, backupIntervalKey, 0)
	if err != nil || v == "" {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 || n > maxBackupIntervalHours {
		return 0
	}
	return n
}

// backupDueAt 返回“该备份了”的截止点：最新备份早于它就应该补跑。
//   - hours > 0：滚动窗口 now-hours
//   - hours = 0：最近一个已过去的本地 03:00；尚未到 03:00 时取昨天的
func backupDueAt(now time.Time, hours int) time.Time {
	if hours > 0 && hours <= maxBackupIntervalHours {
		return now.Add(-time.Duration(hours) * time.Hour)
	}
	t := time.Date(now.Year(), now.Month(), now.Day(), dailyBackupHour, 0, 0, 0, now.Location())
	if !now.After(t) {
		t = t.AddDate(0, 0, -1)
	}
	return t
}

// backupDue 根据最新备份时间判断是否到期；没有任何备份时立即到期。
func backupDue(now time.Time, hours int, latest time.Time, hasLatest bool) bool {
	if !hasLatest {
		return true
	}
	return latest.Before(backupDueAt(now, hours))
}

// latestBackup 返回备份目录中最新文件的时间。List 已按备份文件名倒序排列，
// 文件名包含创建时间，因此首项就是最新备份；CreatedAt 同时保留文件 mtime。
func latestBackup(dataDir string) (time.Time, bool, error) {
	items, err := List(dataDir)
	if err != nil {
		return time.Time{}, false, err
	}
	if len(items) == 0 {
		return time.Time{}, false, nil
	}
	return items[0].CreatedAt, true, nil
}

// autoBackupDue 使用可注入的时钟和最新备份查询判断是否到期。
func autoBackupDue(dataDir string, hours int) (bool, error) {
	latest, hasLatest, err := autoBackupLatest(dataDir)
	if err != nil {
		return false, err
	}
	return backupDue(autoBackupNow(), hours, latest, hasLatest), nil
}

// runAutoBackupInterval 每个检查周期调用一次：先看总开关，再按最新备份决定
// 是否补跑。TryLock 让并发 tick 直接跳过，避免重复创建同一次到期的备份。
func runAutoBackupInterval() {
	if !autoBackupTickMu.TryLock() {
		return
	}
	defer autoBackupTickMu.Unlock()

	db, dataDir := dbRef, dataRef
	if db == nil || dataDir == "" {
		return
	}
	if !autoEnabled(db) {
		return
	}

	var due bool
	if sched, hasNew := readSchedule(db); hasNew {
		if sched.Mode == "" || !sched.Enabled {
			return
		}
		latest, hasLatest, err := autoBackupLatest(dataDir)
		if err != nil {
			logger.Error("自动备份检查失败: %v", err)
			return
		}
		due = backupScheduleDue(autoBackupNow(), sched, latest, hasLatest)
	} else {
		hours := backupIntervalHours(db)
		var err error
		due, err = autoBackupDue(dataDir, hours)
		if err != nil {
			logger.Error("自动备份检查失败: %v", err)
			return
		}
	}
	if !due {
		return
	}

	name, err := autoBackupCreate(db, dataDir)
	if err != nil {
		logger.Error("自动备份失败: %v", err)
		return
	}
	if n, err := Prune(dataDir, keepCount(db)); err != nil {
		logger.Error("备份清理失败: %v", err)
	} else if n > 0 {
		logger.Info("自动备份 %s 完成，清理了 %d 个过期备份", name, n)
	} else {
		logger.Info("自动备份 %s 完成", name)
	}
}
