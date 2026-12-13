package migrate

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TechFunWay/fungo/core/feature"

	"github.com/gin-gonic/gin"
)

// 管理端三件套的行为：drivers 报本构建可用驱动；plan 只读；
// run 必须有 MIGRATE 确认词；DSN 错误一律脱敏（口令绝不回显）。
func TestAdminAPIFlow(t *testing.T) {
	src := openTmp(t, "src.db")
	dst := openTmp(t, "dst.db")
	seedWidgets(t, src, 6)
	if err := dst.AutoMigrate(&widget{}); err != nil {
		t.Fatal(err)
	}
	appCtx := &feature.Context{DB: src}
	engine := gin.New()
	admin := engine.Group("/api/admin")
	RegisterRoutes(admin, appCtx)

	// drivers：至少要有 sqlite（本测试二进制链接了默认驱动）
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/admin/migrate/drivers", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("drivers status = %d", w.Code)
	}
	var dv struct {
		Data struct {
			SourceDriver string   `json:"sourceDriver"`
			Drivers      []string `json:"drivers"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &dv); err != nil {
		t.Fatal(err)
	}
	if dv.Data.SourceDriver != "sqlite" || len(dv.Data.Drivers) == 0 {
		t.Fatalf("drivers 数据不对: %+v", dv.Data)
	}

	// 缺 DSN → 400 说人话
	w = httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/admin/migrate/plan", strings.NewReader(`{"driver":"sqlite"}`)))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("缺 DSN 应 400: %d %s", w.Code, w.Body.String())
	}

	// run 不带确认词必须被拒
	w = httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/admin/migrate/run", strings.NewReader(`{"driver":"sqlite","dsn":"x.db"}`)))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "MIGRATE") {
		t.Fatalf("确认词闸门失效: %d %s", w.Code, w.Body.String())
	}

	// sqlite 目标被引导去备份恢复（不是静默连上）
	w = httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/admin/migrate/run", strings.NewReader(`{"driver":"sqlite","dsn":"x.db","confirm":"MIGRATE"}`)))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "备份") {
		t.Fatalf("sqlite 目标应引导到备份恢复: %d %s", w.Code, w.Body.String())
	}
}

// 目标驱动必须归一化后再判：大小写、首尾空格、空串都不能绕过
// 「目标不能是 sqlite」，否则驱动回落会把整库写进任意可写的 SQLite 路径。
func TestOpenTargetRejectsSQLiteAliases(t *testing.T) {
	for _, driver := range []string{"sqlite", "SQLite", "  sqlite  ", ""} {
		if _, err := openTarget(targetRequest{Driver: driver, DSN: filepath.Join(t.TempDir(), "x.db")}); err == nil {
			t.Fatalf("driver %q 应被拒绝", driver)
		}
	}
}

// maskDSN 两种连接串风格的口令都必须抹掉。
func TestMaskDSN(t *testing.T) {
	a := maskDSN("af:secretpw@tcp(127.0.0.1:3307)/fungo?charset=utf8mb4")
	if strings.Contains(a, "secretpw") {
		t.Fatalf("mysql 口令泄露: %s", a)
	}
	b := maskDSN("host=127.0.0.1 user=pg password=topsecret dbname=x")
	if strings.Contains(b, "topsecret") {
		t.Fatalf("pg 口令泄露: %s", b)
	}
	if !strings.Contains(b, "host=127.0.0.1") {
		t.Fatalf("脱敏要保留定位信息: %s", b)
	}
}
