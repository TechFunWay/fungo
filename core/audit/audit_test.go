package audit

import (
	"bytes"
	"encoding/csv"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/logger"
	"github.com/TechFunWay/fungo/core/sysconfig"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func setupAuditDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := database.InitDB(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.CloseDB(db) })
	if err := database.AutoMigrate(db); err != nil {
		t.Fatal(err)
	}
	if err := sysconfig.InitDefaultConfigs(db); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestMutationLoggerRecordsSuccessfulWritesOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := setupAuditDB(t)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("userID", uint(7))
		c.Set("username", "alice")
	})
	r.Use(MutationLogger(db))
	r.PUT("/api/profile", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	r.POST("/api/explicit", func(c *gin.Context) {
		Log(db, c, "profile_update", "user", 7, "updated profile")
		c.Status(http.StatusNoContent)
	})

	for _, request := range []struct {
		method string
		path   string
	}{
		{http.MethodPut, "/api/profile"},
		{http.MethodPost, "/api/explicit"},
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(request.method, request.path, nil))
		if w.Code != http.StatusNoContent {
			t.Fatalf("%s %s: status %d", request.method, request.path, w.Code)
		}
	}

	var rows []database.AuditLog
	if err := db.Order("id").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Action != "put_api_profile" || rows[1].Action != "profile_update" {
		t.Fatalf("unexpected audit rows: %#v", rows)
	}
}

func TestExportUsesSafeCSVCells(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := setupAuditDB(t)
	detail := "=HYPERLINK(\"https://example.test\",\"中文,引号\\\"\")"
	if err := db.Create(&database.AuditLog{
		UserID:     7,
		Username:   "alice",
		Action:     "note_update",
		TargetType: "note",
		TargetID:   42,
		Detail:     detail,
		IP:         "127.0.0.1",
	}).Error; err != nil {
		t.Fatal(err)
	}

	router := gin.New()
	router.GET("/export", handleExport(db))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/export", nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
	}
	if got := recorder.Header().Get("Content-Type"); got != "text/csv; charset=utf-8" {
		t.Fatalf("Content-Type = %q", got)
	}
	if got := recorder.Header().Get("Content-Disposition"); got != `attachment; filename="audit-log.csv"; filename*=UTF-8''audit-log.csv` {
		t.Fatalf("Content-Disposition = %q", got)
	}
	body := recorder.Body.Bytes()
	if !bytes.HasPrefix(body, []byte("\xEF\xBB\xBF")) {
		t.Fatalf("export is missing UTF-8 BOM: % x", body)
	}
	records, err := csv.NewReader(bytes.NewReader(body[3:])).ReadAll()
	if err != nil {
		t.Fatalf("reparse audit export: %v", err)
	}
	wantHeader := []string{"id", "user_id", "username", "action", "target_type", "target_id", "detail", "ip", "created_at"}
	if len(records) != 2 {
		t.Fatalf("exported records = %#v, want header plus one row", records)
	}
	if len(records[0]) != len(wantHeader) {
		t.Fatalf("header = %#v", records[0])
	}
	for i := range wantHeader {
		if records[0][i] != wantHeader[i] {
			t.Fatalf("header[%d] = %q, want %q", i, records[0][i], wantHeader[i])
		}
	}
	row := records[1]
	if len(row) != 9 {
		t.Fatalf("audit row = %#v", row)
	}
	if row[0] != "1" || row[1] != "7" || row[2] != "alice" || row[3] != "note_update" || row[4] != "note" || row[5] != "42" {
		t.Fatalf("audit row identifiers = %#v", row)
	}
	if row[6] != "'"+detail {
		t.Fatalf("detail was not safely escaped: %q", row[6])
	}
}

func TestCleanupRespectsRetentionDays(t *testing.T) {
	db := setupAuditDB(t)
	if err := sysconfig.UpdateConfig(db, "log_retention_days", "7", 0); err != nil {
		t.Fatal(err)
	}
	old := database.AuditLog{Action: "old", CreatedAt: time.Now().AddDate(0, 0, -8)}
	recent := database.AuditLog{Action: "recent", CreatedAt: time.Now().AddDate(0, 0, -6)}
	if err := db.Create(&old).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&recent).Error; err != nil {
		t.Fatal(err)
	}
	cleanup(db)
	var actions []string
	if err := db.Model(&database.AuditLog{}).Order("id").Pluck("action", &actions).Error; err != nil {
		t.Fatal(err)
	}
	if len(actions) != 1 || actions[0] != "recent" {
		t.Fatalf("retention cleanup kept %v, want [recent]", actions)
	}
}

func TestLogDBFailureStillWritesAuditFile(t *testing.T) {
	logDir := t.TempDir()
	if err := logger.Init(logDir, 0, false); err != nil {
		t.Fatalf("logger.Init: %v", err)
	}
	t.Cleanup(logger.Close)

	db := setupAuditDB(t)
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}

	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/api/profile", nil)
	c.Set("userID", uint(7))
	c.Set("username", "alice")
	Log(db, c, "profile_update", "user", 7, "updated profile")

	if c.GetBool("audit_logged") {
		t.Fatal("db write failure must leave audit_logged false for MutationLogger fallback")
	}

	var content strings.Builder
	if err := filepath.WalkDir(logDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		content.Write(data)
		return nil
	}); err != nil {
		t.Fatalf("walk logs: %v", err)
	}
	got := content.String()
	if !strings.Contains(got, "profile_update") || !strings.Contains(got, "db_write_failed") {
		t.Fatalf("audit file missing failed-write record: %q", got)
	}
}
