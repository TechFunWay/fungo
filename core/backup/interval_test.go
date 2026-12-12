package backup

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/TechFunWay/appforge/core/scheduler"
	"github.com/TechFunWay/appforge/core/sysconfig"
)

func preserveAutoBackupDeps(t *testing.T) {
	t.Helper()
	oldNow, oldLatest, oldCreate := autoBackupNow, autoBackupLatest, autoBackupCreate
	oldDB, oldDataDir := dbRef, dataRef
	t.Cleanup(func() {
		autoBackupNow, autoBackupLatest, autoBackupCreate = oldNow, oldLatest, oldCreate
		dbRef, dataRef = oldDB, oldDataDir
	})
}

func TestBackupIntervalConfigRegistered(t *testing.T) {
	def, ok := sysconfig.GetConfigDef(backupIntervalKey)
	if !ok {
		t.Fatalf("config %q is not registered", backupIntervalKey)
	}
	if def.Scope != sysconfig.ScopeSystem || def.Type != sysconfig.TypeSelect || def.Default != "0" {
		t.Fatalf("unexpected config definition: %+v", def)
	}
}

func TestBackupIntervalHours(t *testing.T) {
	_, db, _ := setup(t)
	preserveAutoBackupDeps(t)

	tests := []struct {
		value string
		want  int
	}{
		{value: "0", want: 0},
		{value: "1", want: 1},
		{value: "24", want: 24},
		{value: "168", want: 168},
		{value: "not-a-number", want: 0},
		{value: "-1", want: 0},
		{value: "", want: 0},
		{value: "999999999", want: 0},
	}
	for _, tt := range tests {
		if err := sysconfig.UpdateConfig(db, backupIntervalKey, tt.value, 0); err != nil {
			t.Fatalf("update interval %q: %v", tt.value, err)
		}
		if got := backupIntervalHours(db); got != tt.want {
			t.Errorf("backupIntervalHours(%q) = %d, want %d", tt.value, got, tt.want)
		}
	}
	if got := backupIntervalHours(nil); got != 0 {
		t.Errorf("backupIntervalHours(nil) = %d, want 0", got)
	}
}

func TestBackupDueAtDaily(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*60*60)
	tests := []struct {
		name string
		now  time.Time
		want time.Time
	}{
		{
			name: "before 03:00 uses yesterday",
			now:  time.Date(2026, 11, 27, 2, 59, 59, 0, loc),
			want: time.Date(2026, 11, 26, 3, 0, 0, 0, loc),
		},
		{
			name: "exactly 03:00 still uses yesterday",
			now:  time.Date(2026, 11, 27, 3, 0, 0, 0, loc),
			want: time.Date(2026, 11, 26, 3, 0, 0, 0, loc),
		},
		{
			name: "after 03:00 uses today",
			now:  time.Date(2026, 11, 27, 3, 0, 1, 0, loc),
			want: time.Date(2026, 11, 27, 3, 0, 0, 0, loc),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := backupDueAt(tt.now, 0); !got.Equal(tt.want) {
				t.Fatalf("backupDueAt(%v, 0) = %v, want %v", tt.now, got, tt.want)
			}
		})
	}
}

func TestBackupDueAtHourly(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	for _, hours := range []int{1, 24} {
		want := now.Add(-time.Duration(hours) * time.Hour)
		if got := backupDueAt(now, hours); !got.Equal(want) {
			t.Errorf("backupDueAt(%v, %d) = %v, want %v", now, hours, got, want)
		}
	}
}

func TestBackupDueHourlyBoundaries(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name   string
		hours  int
		latest time.Time
		want   bool
	}{
		{name: "1h older", hours: 1, latest: now.Add(-time.Hour - time.Second), want: true},
		{name: "1h exact", hours: 1, latest: now.Add(-time.Hour), want: false},
		{name: "1h newer", hours: 1, latest: now.Add(-time.Hour + time.Second), want: false},
		{name: "24h older", hours: 24, latest: now.Add(-24*time.Hour - time.Second), want: true},
		{name: "24h exact", hours: 24, latest: now.Add(-24 * time.Hour), want: false},
		{name: "24h newer", hours: 24, latest: now.Add(-24*time.Hour + time.Second), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := backupDue(now, tt.hours, tt.latest, true); got != tt.want {
				t.Fatalf("backupDue(%d, %v) = %v, want %v", tt.hours, tt.latest, got, tt.want)
			}
		})
	}
	if !backupDue(now, 1, time.Time{}, false) {
		t.Fatal("no backup must be due immediately")
	}
}

func TestLatestBackupUsesNewestFilenameAndMTime(t *testing.T) {
	preserveAutoBackupDeps(t)
	dir := t.TempDir()
	oldTime := time.Date(2026, 11, 27, 1, 0, 0, 0, time.UTC)
	newTime := time.Date(2026, 11, 27, 3, 0, 0, 0, time.UTC)
	oldName := "backup_20261127_010000.db"
	newName := "backup_20261127_030000.db"
	for name, mtime := range map[string]time.Time{oldName: oldTime, newName: newTime} {
		path := filepath.Join(Dir(dir), name)
		if err := os.WriteFile(path, []byte("backup"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(Dir(dir), "unrelated.db"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	got, ok, err := latestBackup(dir)
	if err != nil || !ok {
		t.Fatalf("latestBackup() = %v, %v, %v", got, ok, err)
	}
	if !got.Equal(newTime) {
		t.Fatalf("latest backup time = %v, want %v", got, newTime)
	}

	now := newTime.Add(time.Hour)
	autoBackupNow = func() time.Time { return now }
	due, err := autoBackupDue(dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	if due {
		t.Fatal("backup exactly at the 1h cutoff must not be due")
	}
	now = now.Add(time.Second)
	due, err = autoBackupDue(dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !due {
		t.Fatal("backup older than the 1h cutoff must be due")
	}
}

func TestAutoBackupSchedulerRegistration(t *testing.T) {
	for _, job := range scheduler.All() {
		if job.Name != "auto_backup" {
			continue
		}
		if job.Interval != backupCheckInterval {
			t.Errorf("auto_backup interval = %v, want %v", job.Interval, backupCheckInterval)
		}
		if job.Daily != "03:00" {
			t.Errorf("auto_backup daily = %q, want 03:00", job.Daily)
		}
		if !job.RunAtStart {
			t.Error("auto_backup must check at startup so a missing backup is created immediately")
		}
		if job.Run == nil {
			t.Error("auto_backup has no run function")
		}
		return
	}
	t.Fatal("auto_backup job is not registered")
}

func TestAutoBackupIntervalDisabled(t *testing.T) {
	_, db, dir := setup(t)
	preserveAutoBackupDeps(t)
	if err := sysconfig.UpdateConfig(db, "backup_auto_enabled", "false", 0); err != nil {
		t.Fatal(err)
	}
	if err := sysconfig.UpdateConfig(db, backupIntervalKey, "1", 0); err != nil {
		t.Fatal(err)
	}

	calls := 0
	autoBackupNow = func() time.Time { return time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC) }
	autoBackupLatest = func(string) (time.Time, bool, error) { return time.Time{}, false, nil }
	autoBackupCreate = func(*gorm.DB, string) (string, error) {
		calls++
		return "backup_disabled.db", nil
	}

	runAutoBackupInterval()
	if calls != 0 {
		t.Fatalf("disabled auto backup created %d backups", calls)
	}
	items, err := List(dir)
	if err != nil || len(items) != 0 {
		t.Fatalf("disabled auto backup left files: items=%v err=%v", items, err)
	}
}

func TestAutoBackupIntervalInvalidFallsBackToDaily(t *testing.T) {
	_, db, _ := setup(t)
	preserveAutoBackupDeps(t)
	if err := sysconfig.UpdateConfig(db, backupIntervalKey, "invalid", 0); err != nil {
		t.Fatal(err)
	}
	if got := backupIntervalHours(db); got != 0 {
		t.Fatalf("invalid interval = %d, want daily fallback 0", got)
	}

	now := time.Date(2026, 11, 27, 2, 30, 0, 0, time.UTC)
	latest := time.Date(2026, 11, 26, 3, 30, 0, 0, time.UTC)
	autoBackupNow = func() time.Time { return now }
	autoBackupLatest = func(string) (time.Time, bool, error) { return latest, true, nil }
	calls := 0
	autoBackupCreate = func(*gorm.DB, string) (string, error) {
		calls++
		return "backup_invalid.db", nil
	}

	// 昨天 03:30 的备份已经满足“每天 03:00”；若把非法值误解成 1 小时则会误跑。
	runAutoBackupInterval()
	if calls != 0 {
		t.Fatalf("invalid interval did not fall back to daily semantics: calls=%d", calls)
	}
}

func TestAutoBackupIntervalNoBackupRunsImmediately(t *testing.T) {
	_, db, dir := setup(t)
	preserveAutoBackupDeps(t)
	if err := sysconfig.UpdateConfig(db, backupIntervalKey, "1", 0); err != nil {
		t.Fatal(err)
	}
	autoBackupNow = func() time.Time { return time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC) }

	runAutoBackupInterval()
	items, err := List(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("no-backup tick created %d backups, want 1", len(items))
	}
}

func TestAutoBackupIntervalDailyCatchesUp(t *testing.T) {
	_, db, dir := setup(t)
	preserveAutoBackupDeps(t)
	if err := sysconfig.UpdateConfig(db, backupIntervalKey, "0", 0); err != nil {
		t.Fatal(err)
	}

	latest := time.Date(2026, 11, 26, 2, 0, 0, 0, time.UTC)
	path := filepath.Join(Dir(dir), "backup_20261126_020000.db")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, latest, latest); err != nil {
		t.Fatal(err)
	}
	autoBackupNow = func() time.Time { return time.Date(2026, 11, 27, 4, 0, 0, 0, time.UTC) }

	runAutoBackupInterval()
	items, err := List(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("daily catch-up left %d backups, want 2", len(items))
	}
}

func TestAutoBackupIntervalResumesFromLatestAfterRestart(t *testing.T) {
	_, db, _ := setup(t)
	preserveAutoBackupDeps(t)
	if err := sysconfig.UpdateConfig(db, backupIntervalKey, "1", 0); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	latest := now.Add(-2 * time.Hour)
	autoBackupNow = func() time.Time { return now }
	autoBackupLatest = func(string) (time.Time, bool, error) { return latest, true, nil }
	calls := 0
	autoBackupCreate = func(*gorm.DB, string) (string, error) {
		calls++
		latest = now
		return "backup_restart.db", nil
	}

	runAutoBackupInterval()
	if calls != 1 {
		t.Fatalf("initial catch-up calls = %d, want 1", calls)
	}

	// 模拟重启：没有进程内计时器，仅凭磁盘上的最新备份时间续算。
	now = now.Add(30 * time.Minute)
	runAutoBackupInterval()
	if calls != 1 {
		t.Fatalf("restart within interval created another backup: calls=%d", calls)
	}

	now = now.Add(2 * time.Hour)
	runAutoBackupInterval()
	if calls != 2 {
		t.Fatalf("restart after interval did not catch up: calls=%d", calls)
	}
}

func TestAutoBackupIntervalConcurrentTicks(t *testing.T) {
	_, db, _ := setup(t)
	preserveAutoBackupDeps(t)
	if err := sysconfig.UpdateConfig(db, backupIntervalKey, "1", 0); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	latest := now.Add(-2 * time.Hour)
	autoBackupNow = func() time.Time { return now }
	autoBackupLatest = func(string) (time.Time, bool, error) { return latest, true, nil }

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	var calls int32
	autoBackupCreate = func(*gorm.DB, string) (string, error) {
		atomic.AddInt32(&calls, 1)
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		latest = now
		return "backup_concurrent.db", nil
	}

	firstDone := make(chan struct{})
	go func() {
		runAutoBackupInterval()
		close(firstDone)
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("first tick did not enter backup creation")
	}

	secondDone := make(chan struct{})
	go func() {
		runAutoBackupInterval()
		close(secondDone)
	}()
	select {
	case <-secondDone:
	case <-time.After(time.Second):
		t.Fatal("concurrent tick blocked instead of skipping")
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("concurrent ticks created %d backups before release, want 1", got)
	}

	close(release)
	select {
	case <-firstDone:
	case <-time.After(time.Second):
		t.Fatal("first tick did not finish")
	}

	// 首次完成后最新备份已更新，后续 tick 不应重复创建。
	runAutoBackupInterval()
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("ticks after completion created %d backups, want 1", got)
	}
}
