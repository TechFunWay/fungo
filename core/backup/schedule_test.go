package backup

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSchedulePreviousAndNextDaily(t *testing.T) {
	s := BackupSchedule{Enabled: true, Mode: "daily", Time: "03:00"}
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.Local)
	prev, ok := previousScheduleRun(now, s)
	if !ok || !prev.Equal(time.Date(2026, 12, 15, 3, 0, 0, 0, time.Local)) {
		t.Fatalf("previous daily = %v %v", prev, ok)
	}
	next, ok := nextScheduleRun(now, s)
	if !ok || !next.Equal(time.Date(2026, 12, 16, 3, 0, 0, 0, time.Local)) {
		t.Fatalf("next daily = %v %v", next, ok)
	}
	now2 := time.Date(2026, 12, 15, 2, 0, 0, 0, time.Local)
	prev2, _ := previousScheduleRun(now2, s)
	if !prev2.Equal(time.Date(2026, 12, 14, 3, 0, 0, 0, time.Local)) {
		t.Fatalf("previous before 03:00 = %v", prev2)
	}
	next2, _ := nextScheduleRun(now2, s)
	if !next2.Equal(time.Date(2026, 12, 15, 3, 0, 0, 0, time.Local)) {
		t.Fatalf("next before 03:00 = %v", next2)
	}
}

func TestScheduleWeekly(t *testing.T) {
	s := BackupSchedule{Enabled: true, Mode: "weekly", Time: "04:30", Weekday: 1} // 周一
	// 2026-12-15 是周二
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.Local)
	prev, ok := previousScheduleRun(now, s)
	if !ok || !prev.Equal(time.Date(2026, 12, 14, 4, 30, 0, 0, time.Local)) {
		t.Fatalf("previous weekly = %v %v", prev, ok)
	}
	next, ok := nextScheduleRun(now, s)
	if !ok || !next.Equal(time.Date(2026, 12, 21, 4, 30, 0, 0, time.Local)) {
		t.Fatalf("next weekly = %v %v", next, ok)
	}
	// 同一周一次的夏令时/跨年边界由 AddDate 处理
	now2 := time.Date(2026, 12, 14, 3, 0, 0, 0, time.Local)
	next2, _ := nextScheduleRun(now2, s)
	if !next2.Equal(time.Date(2026, 12, 14, 4, 30, 0, 0, time.Local)) {
		t.Fatalf("next weekly same day = %v", next2)
	}
}

func TestScheduleMonthlyClampsDay(t *testing.T) {
	s := BackupSchedule{Enabled: true, Mode: "monthly", Time: "02:00", Day: 31}
	// 2026-02 只有 28 天：2 月按 28 日
	now := time.Date(2026, 2, 20, 10, 0, 0, 0, time.Local)
	prev, ok := previousScheduleRun(now, s)
	if !ok || !prev.Equal(time.Date(2026, 1, 31, 2, 0, 0, 0, time.Local)) {
		t.Fatalf("previous monthly = %v %v", prev, ok)
	}
	next, ok := nextScheduleRun(now, s)
	if !ok || !next.Equal(time.Date(2026, 2, 28, 2, 0, 0, 0, time.Local)) {
		t.Fatalf("next monthly = %v %v", next, ok)
	}
	now2 := time.Date(2026, 3, 1, 10, 0, 0, 0, time.Local)
	prev2, _ := previousScheduleRun(now2, s)
	if !prev2.Equal(time.Date(2026, 2, 28, 2, 0, 0, 0, time.Local)) {
		t.Fatalf("previous monthly after clamp = %v", prev2)
	}
}

func TestScheduleEveryDaysAnchored(t *testing.T) {
	anchor := time.Date(2026, 12, 15, 3, 0, 0, 0, time.Local)
	s := BackupSchedule{Enabled: true, Mode: "every_days", Time: "03:00", IntervalDays: 3, Anchor: anchor.Format(scheduleAnchorLayout)}
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.Local)
	prev, ok := previousScheduleRun(now, s)
	if !ok || !prev.Equal(time.Date(2026, 12, 18, 3, 0, 0, 0, time.Local)) {
		t.Fatalf("previous every_days = %v %v", prev, ok)
	}
	next, ok := nextScheduleRun(now, s)
	if !ok || !next.Equal(time.Date(2026, 12, 21, 3, 0, 0, 0, time.Local)) {
		t.Fatalf("next every_days = %v %v", next, ok)
	}
	before, ok := previousScheduleRun(time.Date(2026, 12, 15, 2, 0, 0, 0, time.Local), s)
	if ok {
		t.Fatalf("previous before anchor should not exist, got %v", before)
	}
}

func TestScheduleEveryHoursAnchored(t *testing.T) {
	anchor := time.Date(2026, 12, 15, 2, 0, 0, 0, time.Local)
	s := BackupSchedule{Enabled: true, Mode: "every_hours", Time: "02:00", IntervalHours: 6, Anchor: anchor.Format(scheduleAnchorLayout)}
	now := time.Date(2026, 12, 15, 9, 0, 0, 0, time.Local)
	prev, ok := previousScheduleRun(now, s)
	if !ok || !prev.Equal(time.Date(2026, 12, 15, 8, 0, 0, 0, time.Local)) {
		t.Fatalf("previous every_hours = %v %v", prev, ok)
	}
	next, ok := nextScheduleRun(now, s)
	if !ok || !next.Equal(time.Date(2026, 12, 15, 14, 0, 0, 0, time.Local)) {
		t.Fatalf("next every_hours = %v %v", next, ok)
	}
}

func TestScheduleDueComparison(t *testing.T) {
	s := BackupSchedule{Enabled: true, Mode: "daily", Time: "03:00"}
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.Local)
	due := time.Date(2026, 12, 15, 3, 0, 0, 0, time.Local)
	if !backupScheduleDue(now, s, due.Add(-time.Second), true) {
		t.Fatal("backup older than due must be due")
	}
	if backupScheduleDue(now, s, due, true) {
		t.Fatal("backup exactly at due must not be due")
	}
	if !backupScheduleDue(now, s, time.Time{}, false) {
		t.Fatal("no backup must be due immediately")
	}
	s.Enabled = false
	if backupScheduleDue(now, s, time.Time{}, false) {
		t.Fatal("disabled schedule must not be due")
	}
}

func TestScheduleSaveAndGetAPI(t *testing.T) {
	r, _, _ := setup(t)
	body := `{"enabled":true,"mode":"weekly","time":"04:30","weekday":3,"day":1,"interval_days":1,"interval_hours":24,"keep_count":5}`
	req := httptest.NewRequest(http.MethodPut, "/api/backups/schedule", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("PUT schedule status = %d body = %s", resp.Code, resp.Body.String())
	}
	var put struct {
		Code int `json:"code"`
		Data struct {
			Schedule BackupSchedule `json:"schedule"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &put); err != nil {
		t.Fatal(err)
	}
	if put.Code != 0 || !put.Data.Schedule.Enabled || put.Data.Schedule.Mode != "weekly" || put.Data.Schedule.Time != "04:30" || put.Data.Schedule.Weekday != 3 || put.Data.Schedule.KeepCount != 5 {
		t.Fatalf("unexpected schedule: %+v", put.Data.Schedule)
	}

	resp2 := httptest.NewRecorder()
	r.ServeHTTP(resp2, httptest.NewRequest(http.MethodGet, "/api/backups", nil))
	if resp2.Code != http.StatusOK {
		t.Fatalf("GET backups status = %d", resp2.Code)
	}
	var get struct {
		Data struct {
			Schedule BackupSchedule `json:"schedule"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp2.Body.Bytes(), &get); err != nil {
		t.Fatal(err)
	}
	if get.Data.Schedule.Mode != "weekly" || get.Data.Schedule.Weekday != 3 || get.Data.Schedule.Time != "04:30" {
		t.Fatalf("schedule not persisted: %+v", get.Data.Schedule)
	}
	if get.Data.Schedule.NextRunAt == "" {
		t.Fatal("next_run_at should be present when enabled")
	}
}

func TestScheduleDisabledPersists(t *testing.T) {
	r, _, _ := setup(t)
	body := `{"enabled":false,"mode":"daily","time":"03:00","weekday":1,"day":1,"interval_days":1,"interval_hours":24,"keep_count":7}`
	req := httptest.NewRequest(http.MethodPut, "/api/backups/schedule", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("PUT disabled status = %d body = %s", resp.Code, resp.Body.String())
	}
	var put struct {
		Code int `json:"code"`
		Data struct {
			Schedule BackupSchedule `json:"schedule"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &put); err != nil {
		t.Fatal(err)
	}
	if put.Data.Schedule.Enabled || put.Data.Schedule.NextRunAt != "" {
		t.Fatalf("disabled schedule unexpected: %+v", put.Data.Schedule)
	}
}

func TestScheduleInvalidRejects(t *testing.T) {
	r, _, _ := setup(t)
	body := `{"enabled":true,"mode":"monthly","time":"25:00","day":40,"keep_count":7}`
	req := httptest.NewRequest(http.MethodPut, "/api/backups/schedule", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)
	if resp.Code != http.StatusBadRequest {
		t.Fatalf("invalid schedule status = %d body = %s", resp.Code, resp.Body.String())
	}
}
