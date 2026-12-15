package backup

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/TechFunWay/fungo/core/audit"
	"github.com/TechFunWay/fungo/core/response"
	"github.com/TechFunWay/fungo/core/sysconfig"
)

// 自动备份计划（2026-12-15）：在旧「每 N 小时」基础上增加每天/每隔 N 天/
// 每周/每月/每隔 N 小时（从选定时间起算）五种计划。旧配置键 backup_interval_hours
// 继续保留作兼容：没有 backup_schedule_mode 时完全走旧逻辑，familyhub 与其他调用方不受影响。
const (
	backupScheduleModeKey          = "backup_schedule_mode"
	backupScheduleTimeKey          = "backup_schedule_time"
	backupScheduleWeekdayKey       = "backup_schedule_weekday"
	backupScheduleDayKey           = "backup_schedule_day"
	backupScheduleIntervalDaysKey  = "backup_schedule_interval_days"
	backupScheduleIntervalHoursKey = "backup_schedule_interval_hours"
	backupScheduleAnchorKey        = "backup_schedule_anchor"
	defaultScheduleTime            = "03:00"
	scheduleAnchorLayout           = "2006-01-02 15:04"
)

// BackupSchedule 是自动备份计划的对外视图，也作为保存接口的请求体。
type BackupSchedule struct {
	Enabled       bool   `json:"enabled"`
	Mode          string `json:"mode"`    // daily / every_days / weekly / monthly / every_hours
	Time          string `json:"time"`    // HH:mm（every_hours 为起始时间）
	Weekday       int    `json:"weekday"` // 1=周一 … 7=周日
	Day           int    `json:"day"`     // 1..31（超过当月天数按当月最后一天）
	IntervalDays  int    `json:"interval_days"`
	IntervalHours int    `json:"interval_hours"`
	Anchor        string `json:"anchor"` // 本地时间 "2006-01-02 15:04"（每隔 N 天 / 每隔 N 小时起算点）
	KeepCount     int    `json:"keep_count"`
	NextRunAt     string `json:"next_run_at,omitempty"`
}

type scheduleRequest struct {
	Enabled       bool   `json:"enabled"`
	Mode          string `json:"mode"`
	Time          string `json:"time"`
	Weekday       int    `json:"weekday"`
	Day           int    `json:"day"`
	IntervalDays  int    `json:"interval_days"`
	IntervalHours int    `json:"interval_hours"`
	KeepCount     int    `json:"keep_count"`
}

func scheduleInt(db *gorm.DB, key string, def int) int {
	if db == nil {
		return def
	}
	v, err := sysconfig.GetConfig(db, key, 0)
	if err != nil || strings.TrimSpace(v) == "" {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return def
	}
	return n
}

func scheduleString(db *gorm.DB, key string) string {
	if db == nil {
		return ""
	}
	v, err := sysconfig.GetConfig(db, key, 0)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(v)
}

func validScheduleMode(mode string) bool {
	switch mode {
	case "daily", "every_days", "weekly", "monthly", "every_hours":
		return true
	}
	return false
}

// parseClock 解析 HH:mm；不合法返回 false。
func parseClock(s string) (hour, minute int, ok bool) {
	s = strings.TrimSpace(s)
	parts := strings.Split(s, ":")
	if len(parts) != 2 || len(parts[0]) > 2 || len(parts[1]) > 2 || parts[0] == "" || parts[1] == "" {
		return 0, 0, false
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, 0, false
	}
	return h, m, true
}

func scheduleClock(s string) (int, int) {
	if h, m, ok := parseClock(s); ok {
		return h, m
	}
	return 3, 0
}

func parseScheduleAnchor(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	t, err := time.ParseInLocation(scheduleAnchorLayout, s, time.Local)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// clampDay 返回指定年月的第 day 天；day 超过当月天数时取当月最后一天。
func clampDay(year int, month time.Month, day int) int {
	last := time.Date(year, month+1, 0, 0, 0, 0, 0, time.Local).Day()
	if day > last {
		return last
	}
	if day < 1 {
		return 1
	}
	return day
}

func isoWeekday(t time.Time) int {
	if t.Weekday() == time.Sunday {
		return 7
	}
	return int(t.Weekday())
}

// previousScheduleRun 返回 now 之前（含 now）最近一次计划触发时刻。
func previousScheduleRun(now time.Time, s BackupSchedule) (time.Time, bool) {
	h, m := scheduleClock(s.Time)
	loc := now.Location()
	switch s.Mode {
	case "daily":
		cand := time.Date(now.Year(), now.Month(), now.Day(), h, m, 0, 0, loc)
		if cand.After(now) {
			cand = cand.AddDate(0, 0, -1)
		}
		return cand, true
	case "weekly":
		wd := s.Weekday
		if wd < 1 || wd > 7 {
			wd = 1
		}
		delta := (isoWeekday(now) - wd + 7) % 7
		cand := time.Date(now.Year(), now.Month(), now.Day(), h, m, 0, 0, loc).AddDate(0, 0, -delta)
		if cand.After(now) {
			cand = cand.AddDate(0, 0, -7)
		}
		return cand, true
	case "monthly":
		d := s.Day
		if d < 1 || d > 31 {
			d = 1
		}
		year, month := now.Year(), now.Month()
		for i := 0; i < 2; i++ {
			cand := time.Date(year, month, clampDay(year, month, d), h, m, 0, 0, loc)
			if !cand.After(now) {
				return cand, true
			}
			month--
			if month < 1 {
				month = 12
				year--
			}
		}
		return time.Time{}, false
	case "every_days":
		anchor, ok := parseScheduleAnchor(s.Anchor)
		if !ok {
			return time.Time{}, false
		}
		if now.Before(anchor) {
			return time.Time{}, false
		}
		days := int(now.Sub(anchor).Hours() / 24)
		if days < 0 {
			return time.Time{}, false
		}
		step := s.IntervalDays
		if step < 1 {
			step = 1
		}
		// 按本地日期差算天数，避免夏令时/时分秒偏移影响边界。
		anchorDate := time.Date(anchor.Year(), anchor.Month(), anchor.Day(), 0, 0, 0, 0, loc)
		nowDate := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
		calendarDays := int(nowDate.Sub(anchorDate).Hours() / 24)
		if calendarDays < 0 {
			return time.Time{}, false
		}
		k := calendarDays / step
		cand := anchor.AddDate(0, 0, k*step)
		for cand.After(now) && k > 0 {
			k--
			cand = anchor.AddDate(0, 0, k*step)
		}
		if cand.After(now) {
			return time.Time{}, false
		}
		return cand, true
	case "every_hours":
		step := s.IntervalHours
		if step < 1 {
			step = 24
		}
		if anchor, ok := parseScheduleAnchor(s.Anchor); ok {
			if now.Before(anchor) {
				return time.Time{}, false
			}
			diff := now.Sub(anchor)
			k := int64(diff / (time.Duration(step) * time.Hour))
			return anchor.Add(time.Duration(k) * time.Duration(step) * time.Hour), true
		}
		// 旧配置（锚点缺失）：滚动窗口，和旧逻辑一致。
		return now.Add(-time.Duration(step) * time.Hour), true
	}
	return time.Time{}, false
}

// nextScheduleRun 返回 now 之后（严格晚于 now）的下一次触发时刻。
func nextScheduleRun(now time.Time, s BackupSchedule) (time.Time, bool) {
	h, m := scheduleClock(s.Time)
	loc := now.Location()
	switch s.Mode {
	case "daily":
		cand := time.Date(now.Year(), now.Month(), now.Day(), h, m, 0, 0, loc)
		if !cand.After(now) {
			cand = cand.AddDate(0, 0, 1)
		}
		return cand, true
	case "weekly":
		wd := s.Weekday
		if wd < 1 || wd > 7 {
			wd = 1
		}
		delta := (wd - isoWeekday(now) + 7) % 7
		cand := time.Date(now.Year(), now.Month(), now.Day(), h, m, 0, 0, loc).AddDate(0, 0, delta)
		if !cand.After(now) {
			cand = cand.AddDate(0, 0, 7)
		}
		return cand, true
	case "monthly":
		d := s.Day
		if d < 1 || d > 31 {
			d = 1
		}
		year, month := now.Year(), now.Month()
		for i := 0; i < 3; i++ {
			cand := time.Date(year, month, clampDay(year, month, d), h, m, 0, 0, loc)
			if cand.After(now) {
				return cand, true
			}
			month++
			if month > 12 {
				month = 1
				year++
			}
		}
		return time.Time{}, false
	case "every_days":
		anchor, ok := parseScheduleAnchor(s.Anchor)
		if !ok {
			return time.Time{}, false
		}
		if anchor.After(now) {
			return anchor, true
		}
		step := s.IntervalDays
		if step < 1 {
			step = 1
		}
		anchorDate := time.Date(anchor.Year(), anchor.Month(), anchor.Day(), 0, 0, 0, 0, loc)
		nowDate := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
		calendarDays := int(nowDate.Sub(anchorDate).Hours() / 24)
		k := calendarDays / step
		cand := anchor.AddDate(0, 0, k*step)
		if !cand.After(now) {
			k++
			cand = anchor.AddDate(0, 0, k*step)
		}
		return cand, true
	case "every_hours":
		step := s.IntervalHours
		if step < 1 {
			step = 24
		}
		if anchor, ok := parseScheduleAnchor(s.Anchor); ok {
			if anchor.After(now) {
				return anchor, true
			}
			diff := now.Sub(anchor)
			k := int64(diff/(time.Duration(step)*time.Hour)) + 1
			return anchor.Add(time.Duration(k) * time.Duration(step) * time.Hour), true
		}
		return now.Add(time.Duration(step) * time.Hour), true
	}
	return time.Time{}, false
}

// readSchedule 从配置读取当前计划。第二个返回值表示是否使用新计划配置
// （没有 backup_schedule_mode 时为 false，调度走旧的小时逻辑）。
func readSchedule(db *gorm.DB) (BackupSchedule, bool) {
	keep := keepCount(db)
	s := BackupSchedule{Enabled: autoEnabled(db), Mode: "daily", Time: defaultScheduleTime, Weekday: 1, Day: 1, IntervalDays: 1, IntervalHours: 24, KeepCount: keep}
	mode := scheduleString(db, backupScheduleModeKey)
	if mode == "" {
		// 旧配置：interval_hours=0 表示每天 03:00，正数表示每 N 小时（滚动窗口）。
		if h := backupIntervalHours(db); h > 0 {
			s.Mode = "every_hours"
			s.Time = "00:00"
			s.IntervalHours = h
		}
		return s, false
	}
	if !validScheduleMode(mode) {
		mode = "daily"
	}
	s.Mode = mode
	if t := scheduleString(db, backupScheduleTimeKey); t != "" {
		if _, _, ok := parseClock(t); ok {
			s.Time = t
		}
	}
	s.Weekday = scheduleInt(db, backupScheduleWeekdayKey, 1)
	if s.Weekday < 1 || s.Weekday > 7 {
		s.Weekday = 1
	}
	s.Day = scheduleInt(db, backupScheduleDayKey, 1)
	if s.Day < 1 || s.Day > 31 {
		s.Day = 1
	}
	s.IntervalDays = scheduleInt(db, backupScheduleIntervalDaysKey, 1)
	if s.IntervalDays < 1 {
		s.IntervalDays = 1
	}
	s.IntervalHours = scheduleInt(db, backupScheduleIntervalHoursKey, 24)
	if s.IntervalHours < 1 {
		s.IntervalHours = 24
	}
	s.Anchor = scheduleString(db, backupScheduleAnchorKey)
	s.KeepCount = keep
	return s, true
}

// scheduleView 生成带下次执行时间的展示视图。
func scheduleView(db *gorm.DB) BackupSchedule {
	s, _ := readSchedule(db)
	if s.Enabled {
		if next, ok := nextScheduleRun(autoBackupNow(), s); ok {
			s.NextRunAt = next.Format(time.RFC3339)
		}
	}
	return s
}

// backupScheduleDue 判断新计划是否到期；没有任何备份时立即到期（与旧行为一致）。
func backupScheduleDue(now time.Time, s BackupSchedule, latest time.Time, hasLatest bool) bool {
	if !s.Enabled {
		return false
	}
	if !hasLatest {
		return true
	}
	due, ok := previousScheduleRun(now, s)
	if !ok {
		return false
	}
	return latest.Before(due)
}

func validateScheduleRequest(req scheduleRequest) (BackupSchedule, string) {
	s := BackupSchedule{Enabled: req.Enabled}
	mode := strings.TrimSpace(req.Mode)
	if !validScheduleMode(mode) {
		return s, "请选择备份频率（每天 / 每隔几天 / 每周 / 每月 / 每隔几小时）"
	}
	s.Mode = mode
	tm := strings.TrimSpace(req.Time)
	if tm == "" {
		tm = defaultScheduleTime
	}
	if _, _, ok := parseClock(tm); !ok {
		return s, "备份时间格式应为 HH:mm，例如 03:00"
	}
	s.Time = tm
	switch mode {
	case "weekly":
		if req.Weekday < 1 || req.Weekday > 7 {
			return s, "每周备份请选择星期（周一到周日）"
		}
		s.Weekday = req.Weekday
	case "monthly":
		if req.Day < 1 || req.Day > 31 {
			return s, "每月备份日期需在 1 到 31 之间"
		}
		s.Day = req.Day
	case "every_days":
		if req.IntervalDays < 1 || req.IntervalDays > 365 {
			return s, "间隔天数需在 1 到 365 之间"
		}
		s.IntervalDays = req.IntervalDays
	case "every_hours":
		if req.IntervalHours < 1 || req.IntervalHours > 720 {
			return s, "间隔小时需在 1 到 720 之间"
		}
		s.IntervalHours = req.IntervalHours
	}
	keep := req.KeepCount
	if keep == 0 {
		keep = 7
	}
	if keep < 1 || keep > 100 {
		return s, "备份保留数量需在 1 到 100 之间"
	}
	s.KeepCount = keep
	return s, ""
}

func saveSchedule(db *gorm.DB, s BackupSchedule, now time.Time) error {
	h, m := scheduleClock(s.Time)
	updates := map[string]string{
		"backup_auto_enabled":          strconv.FormatBool(s.Enabled),
		"backup_keep_count":            strconv.Itoa(s.KeepCount),
		backupScheduleModeKey:          s.Mode,
		backupScheduleTimeKey:          s.Time,
		backupScheduleWeekdayKey:       strconv.Itoa(s.Weekday),
		backupScheduleDayKey:           strconv.Itoa(s.Day),
		backupScheduleIntervalDaysKey:  strconv.Itoa(s.IntervalDays),
		backupScheduleIntervalHoursKey: strconv.Itoa(s.IntervalHours),
		backupScheduleAnchorKey:        now.Format("2006-01-02") + " " + fmt.Sprintf("%02d:%02d", h, m),
	}
	switch s.Mode {
	case "every_hours":
		updates[backupIntervalKey] = strconv.Itoa(s.IntervalHours)
	case "daily", "every_days", "weekly", "monthly":
		updates[backupIntervalKey] = "0"
	}
	for k, v := range updates {
		if err := sysconfig.UpdateConfig(db, k, v, 0); err != nil {
			return err
		}
	}
	return nil
}

// handleUpdateBackupSchedule 保存自动备份计划：开关、频率、时间与保留数量。
func handleUpdateBackupSchedule(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req scheduleRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			response.ErrorBadRequest(c, "请求参数无效")
			return
		}
		s, msg := validateScheduleRequest(req)
		if msg != "" {
			response.ErrorBadRequest(c, msg)
			return
		}
		now := autoBackupNow()
		if err := saveSchedule(db, s, now); err != nil {
			response.ErrorInternal(c, "保存自动备份计划失败")
			return
		}
		audit.Log(db, c, "backup_schedule_update", "backup", 0, fmt.Sprintf("%s 模式=%s 时间=%s 保留=%d", map[bool]string{true: "开启", false: "关闭"}[s.Enabled], s.Mode, s.Time, s.KeepCount))
		response.Success(c, gin.H{"ok": true, "schedule": scheduleView(db)})
	}
}
