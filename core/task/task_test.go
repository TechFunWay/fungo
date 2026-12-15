package task

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

var (
	cancelRaceRuns    atomic.Int32
	cancelCtxObserved atomic.Int32
)

func init() {
	Register("test.success", func(ctx context.Context, run *Run) error {
		run.Progress(50, "生成中")
		return run.WriteArtifact("out.txt", []byte("hello-artifact"))
	})
	Register("test.fail", func(ctx context.Context, run *Run) error {
		return errors.New("boom")
	})
	Register("test.slow", func(ctx context.Context, run *Run) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
			return nil
		}
	})
	Register("test.payload", func(ctx context.Context, run *Run) error {
		return run.WriteArtifact("payload.json", run.Payload)
	})
	Register("test.cancelrace", func(ctx context.Context, run *Run) error {
		cancelRaceRuns.Add(1)
		return nil
	})
	Register("test.cancelctx", func(ctx context.Context, run *Run) error {
		<-ctx.Done()
		cancelCtxObserved.Store(1)
		return ctx.Err()
	})
}

type taskEnv struct {
	m    *Manager
	db   *gorm.DB
	r    *gin.Engine
	root string
}

func newTaskEnv(t *testing.T) *taskEnv {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&Task{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	root := t.TempDir()
	m := NewManager(db, root, Options{Workers: 2})
	m.Start()
	t.Cleanup(m.Stop)

	gin.SetMode(gin.TestMode)
	g := gin.New()
	auth := g.Group("/api", func(c *gin.Context) {
		uid := uint(7)
		if raw := c.GetHeader("X-User"); raw != "" {
			fmt.Sscanf(raw, "%d", &uid)
		}
		c.Set("userID", uid)
		c.Next()
	})
	RegisterRoutes(auth, db, m)
	return &taskEnv{m: m, db: db, r: g, root: root}
}

func (e *taskEnv) do(t *testing.T, method, path, body string, user uint) (int, string) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if user != 0 {
		req.Header.Set("X-User", fmt.Sprint(user))
	}
	w := httptest.NewRecorder()
	e.r.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func (e *taskEnv) create(t *testing.T, body string) uint {
	t.Helper()
	code, resp := e.do(t, http.MethodPost, "/api/tasks", body, 7)
	if code != http.StatusOK {
		t.Fatalf("create task: %d %s", code, resp)
	}
	var out struct {
		Data struct {
			ID uint `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(resp), &out); err != nil || out.Data.ID == 0 {
		t.Fatalf("create response: %v %s", err, resp)
	}
	return out.Data.ID
}

func (e *taskEnv) waitStatus(t *testing.T, id uint, want string) Task {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var cur Task
		if err := e.db.First(&cur, id).Error; err == nil {
			if cur.Status == want {
				return cur
			}
			if isTerminal(cur.Status) {
				t.Fatalf("task %d reached %s, want %s (%s)", id, cur.Status, want, cur.Error)
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("task %d did not reach %s in time", id, want)
	return Task{}
}

func isTerminal(status string) bool {
	return status == StatusSucceeded || status == StatusFailed || status == StatusCanceled
}

func TestTaskSuccessAndDownload(t *testing.T) {
	env := newTaskEnv(t)
	id := env.create(t, `{"kind":"test.success","title":"导出账单"}`)
	done := env.waitStatus(t, id, StatusSucceeded)
	if done.Progress != 50 { // handler 上报的进度要被保留
		t.Fatalf("progress = %d", done.Progress)
	}

	code, body := env.do(t, http.MethodGet, fmt.Sprintf("/api/tasks/%d/download", id), "", 7)
	if code != http.StatusOK || body != "hello-artifact" {
		t.Fatalf("download: %d %q", code, body)
	}
	if code, _ := env.do(t, http.MethodGet, fmt.Sprintf("/api/tasks/%d/download", id), "", 8); code != http.StatusNotFound {
		t.Fatalf("other user download = %d, want 404", code)
	}
	code, list := env.do(t, http.MethodGet, "/api/tasks", "", 7)
	if code != http.StatusOK || !strings.Contains(list, `"kind":"test.success"`) {
		t.Fatalf("list: %d %s", code, list)
	}
}

func TestTaskFailure(t *testing.T) {
	env := newTaskEnv(t)
	id := env.create(t, `{"kind":"test.fail"}`)
	done := env.waitStatus(t, id, StatusFailed)
	if !strings.Contains(done.Error, "boom") {
		t.Fatalf("error = %q", done.Error)
	}
	if code, _ := env.do(t, http.MethodGet, fmt.Sprintf("/api/tasks/%d/download", id), "", 7); code != http.StatusBadRequest {
		t.Fatalf("failed task download = %d, want 400", code)
	}
}

func TestTaskCancelRunning(t *testing.T) {
	env := newTaskEnv(t)
	id := env.create(t, `{"kind":"test.slow"}`)
	env.waitStatus(t, id, StatusRunning)
	if code, body := env.do(t, http.MethodPost, fmt.Sprintf("/api/tasks/%d/cancel", id), "", 7); code != http.StatusOK {
		t.Fatalf("cancel: %d %s", code, body)
	}
	done := env.waitStatus(t, id, StatusCanceled)
	if done.FinishedAt == nil {
		t.Fatal("canceled task should have finished_at")
	}
}

func TestCancelPendingBeforeWorkerStarts(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&Task{}); err != nil {
		t.Fatal(err)
	}
	cancelRaceRuns.Store(0)
	m := NewManager(db, t.TempDir(), Options{Workers: 1})
	created, err := m.Enqueue(7, 0, "test.cancelrace", "cancel pending", nil)
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if err := m.Cancel(7, created.ID); err != nil {
		t.Fatalf("Cancel pending: %v", err)
	}
	m.Start()
	defer m.Stop()
	time.Sleep(100 * time.Millisecond)
	var got Task
	if err := db.First(&got, created.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusCanceled {
		t.Fatalf("pending task status = %q, want canceled", got.Status)
	}
	if cancelRaceRuns.Load() != 0 {
		t.Fatalf("handler ran %d times after pending cancel", cancelRaceRuns.Load())
	}
}

func TestCancelRunningSignalsHandlerContext(t *testing.T) {
	cancelCtxObserved.Store(0)
	env := newTaskEnv(t)
	id := env.create(t, `{"kind":"test.cancelctx"}`)
	env.waitStatus(t, id, StatusRunning)
	if code, body := env.do(t, http.MethodPost, fmt.Sprintf("/api/tasks/%d/cancel", id), "", 7); code != http.StatusOK {
		t.Fatalf("cancel: %d %s", code, body)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && cancelCtxObserved.Load() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if cancelCtxObserved.Load() == 0 {
		t.Fatal("handler context was not canceled")
	}
	env.waitStatus(t, id, StatusCanceled)
}

func TestTaskPayloadAndKinds(t *testing.T) {
	env := newTaskEnv(t)
	id := env.create(t, `{"kind":"test.payload","payload":{"month":"2026-12"}}`)
	env.waitStatus(t, id, StatusSucceeded)
	code, body := env.do(t, http.MethodGet, fmt.Sprintf("/api/tasks/%d/download", id), "", 7)
	if code != http.StatusOK || !strings.Contains(body, `2026-12`) {
		t.Fatalf("payload artifact: %d %s", code, body)
	}
	code, kinds := env.do(t, http.MethodGet, "/api/tasks/kinds", "", 7)
	if code != http.StatusOK || !strings.Contains(kinds, "test.success") {
		t.Fatalf("kinds: %d %s", code, kinds)
	}
}

func TestUnknownKind(t *testing.T) {
	env := newTaskEnv(t)
	if code, body := env.do(t, http.MethodPost, "/api/tasks", `{"kind":"nope"}`, 7); code != http.StatusBadRequest {
		t.Fatalf("unknown kind = %d %s", code, body)
	}
}

func TestRecoverInterrupted(t *testing.T) {
	env := newTaskEnv(t)
	env.m.Stop()
	row := Task{UserID: 7, Kind: "test.success", Status: StatusRunning}
	if err := env.db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	m := NewManager(env.db, env.root, Options{Workers: 1})
	m.Start()
	defer m.Stop()
	var got Task
	if err := env.db.First(&got, row.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusFailed || !strings.Contains(got.Error, "重启") {
		t.Fatalf("recovered = %+v", got)
	}
}

func TestCleanupExpired(t *testing.T) {
	env := newTaskEnv(t)
	row := Task{UserID: 7, Kind: "test.success", Status: StatusSucceeded}
	if err := env.db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(env.root, "tasks", fmt.Sprint(row.ID))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := env.db.Exec("UPDATE tasks SET updated_at = ? WHERE id = ?", old, row.ID).Error; err != nil {
		t.Fatal(err)
	}
	cleanup(env.db, filepath.Join(env.root, "tasks"), 24*time.Hour)
	var count int64
	env.db.Model(&Task{}).Where("id = ?", row.ID).Count(&count)
	if count != 0 {
		t.Fatalf("expired task not deleted: %d", count)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("expired artifact dir not removed: %v", err)
	}
}

func TestSafeArtifactName(t *testing.T) {
	if _, err := safeArtifactName("../escape.txt"); err == nil {
		t.Fatal("path traversal should be rejected")
	}
	if _, err := safeArtifactName("ok.txt"); err != nil {
		t.Fatalf("valid name rejected: %v", err)
	}
}
