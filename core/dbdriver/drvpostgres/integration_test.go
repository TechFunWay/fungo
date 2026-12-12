//go:build integration

package drvpostgres

// 真库集成测试：**没有 DSN 环境变量就整体跳过**，CI 与日常开发不受影响；
// 本机用 OrbStack 起实例后显式开启（README「数据库驱动」一节有一行命令）。
//
//	AF_TEST_PG_DSN="host=127.0.0.1 port=5433 user=postgres password=afpass dbname=appforge sslmode=disable" \
//	  go test -tags integration ./core/dbdriver/drvpostgres/

import (
	"os"
	"strings"
	"testing"

	"github.com/TechFunWay/appforge/core/dbdriver"
)

func dsn(t *testing.T) string {
	t.Helper()
	v := strings.TrimSpace(os.Getenv("AF_TEST_PG_DSN"))
	if v == "" {
		t.Skip("未设置 AF_TEST_PG_DSN，跳过真库集成测试")
	}
	return v
}

// 真库链路：连接（含 DDL 后再查询——正是 cached plan 崩溃的场景，靠
// describe_exec 修复）→ 结构指纹对索引变化敏感 → 物理快照按能力明确报错。
func TestIntegrationPostgres(t *testing.T) {
	db, err := dbdriver.Open("postgres", dbdriver.Options{DSN: dsn(t)})
	if err != nil {
		t.Fatalf("连不上 PostgreSQL（实例起了吗）：%v", err)
	}
	if err := db.Exec("DROP TABLE IF EXISTS af_it_widgets").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("CREATE TABLE af_it_widgets (id BIGSERIAL PRIMARY KEY, name VARCHAR(64) NOT NULL)").Error; err != nil {
		t.Fatal(err)
	}
	// DDL 之后立即查询同表两次：曾经 prepared plan 缓存会报
	// 「cached plan must not change result type」（真机 19:22 复现过）。
	for i := 0; i < 2; i++ {
		var n int64
		if err := db.Raw("SELECT count(*) FROM af_it_widgets").Scan(&n).Error; err != nil {
			t.Fatalf("第 %d 次查询失败：%v", i+1, err)
		}
	}
	if err := db.Exec("ALTER TABLE af_it_widgets ADD COLUMN note VARCHAR(64)").Error; err != nil {
		t.Fatal(err)
	}
	var n int64
	if err := db.Raw("SELECT count(*) FROM af_it_widgets").Scan(&n).Error; err != nil {
		t.Fatalf("ALTER 之后查询触发 cached plan（describe_exec 没生效？）：%v", err)
	}
	first, err := dbdriver.Fingerprint(db)
	if err != nil || len(first) != 64 {
		t.Fatalf("PG 结构指纹失败：%q %v", first, err)
	}
	if err := db.Exec("CREATE INDEX af_it_widgets_name_idx ON af_it_widgets (name)").Error; err != nil {
		t.Fatal(err)
	}
	second, err := dbdriver.Fingerprint(db)
	if err != nil {
		t.Fatal(err)
	}
	if second == first {
		t.Fatal("只加索引指纹必须变化（迁移前快照的触发依据）")
	}
	if _, err := dbdriver.CountTables(db); err != nil {
		t.Fatal(err)
	}
	if err := dbdriver.Snapshot(db, "/tmp/af-pg-snap"); err == nil || !strings.Contains(err.Error(), "导出") {
		t.Fatalf("PG 物理快照必须明确报不支持并指路逻辑导出：%v", err)
	}
}
