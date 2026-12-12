//go:build integration

package migrate

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/TechFunWay/appforge/core/dbdriver"

	_ "github.com/TechFunWay/appforge/core/dbdriver/drvmysql"
	_ "github.com/TechFunWay/appforge/core/dbdriver/drvpostgres"

	"gorm.io/gorm"
)

// 真库集成测试：引擎的方言无关必须拿真库证明——逻辑类型映射、值形态转换、
// 序列重置都是 sqlite→sqlite 单测覆盖不到的。开启方式见 README「数据库驱动」。
func TestIntegrationSQLiteToPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("AF_TEST_PG_DSN"))
	if dsn == "" {
		t.Skip("未设置 AF_TEST_PG_DSN")
	}
	src := openTmp(t, "src.db")
	dst, err := dbdriverOpenWith("postgres", dsn)
	if err != nil {
		t.Fatalf("连不上 PostgreSQL: %v", err)
	}
	defer dbClose(dst)
	roundTrip(t, src, dst, "postgres")
}

func TestIntegrationSQLiteToMySQL(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("AF_TEST_MYSQL_DSN"))
	if dsn == "" {
		t.Skip("未设置 AF_TEST_MYSQL_DSN")
	}
	src := openTmp(t, "src.db")
	dst, err := dbdriverOpenWith("mysql", dsn)
	if err != nil {
		t.Fatalf("连不上 MySQL: %v", err)
	}
	defer dbClose(dst)
	roundTrip(t, src, dst, "mysql")
}

// roundTrip：目标建表（模拟新驱动启动过一次）→ 迁移 → 值回读 → 序列不撞号 → 重跑被挡。
func roundTrip(t *testing.T, src, dst *gorm.DB, name string) {
	t.Helper()
	if err := dst.AutoMigrate(&widget{}); err != nil {
		t.Fatalf("目标建表失败: %v", err)
	}
	defer func() { _ = dst.Migrator().DropTable(&widget{}) }()
	seedWidgets(t, src, 12)
	plan, err := Run(src, dst, Options{})
	if err != nil {
		t.Fatalf("迁移到 %s 失败: %v", name, err)
	}
	var done bool
	for _, tp := range plan.Tables {
		if tp.Table == "mig_widgets" && tp.Action == ActionDone && tp.Copied == 12 {
			done = true
		}
	}
	if !done {
		t.Fatalf("12 行应全部到位: %+v", plan.Tables)
	}
	var got widget
	if err := dst.First(&got, 2).Error; err != nil {
		t.Fatal(err)
	}
	if got.Pointer != nil {
		t.Fatal("NULL 到目标应保持 NULL")
	}
	var head widget
	if err := dst.First(&head, 1).Error; err != nil {
		t.Fatal(err)
	}
	if head.Pointer == nil || *head.Pointer != "pointer-value-emoji" || !head.Active {
		t.Fatalf("值损坏: %+v", head)
	}
	if len(head.Raw) != 3 || head.Raw[2] != 0xFF {
		t.Fatalf("bytes 损坏: %v", head.Raw)
	}
	// 序列撞号检查：不重置自增计数器的话这条插入会主键冲突
	// SeenAt 必须给真值：MySQL DATETIME 不接受零值时间（驱动会写成 0000-00-00 被拒），
	// 这正是迁移后应用插数据的真实约束，测试按同样规矩写。
	fresh := widget{Name: "after-seq", Note: "sequence check", Active: true, SeenAt: time.Now().UTC()}
	if err := dst.Create(&fresh).Error; err != nil {
		t.Fatalf("迁移后插入撞了自增主键（序列没重置？）: %v", err)
	}
	if fresh.ID <= 12 {
		t.Fatalf("新行 id=%d 应大于已迁移的 12", fresh.ID)
	}
	// 重跑必须被目标非空挡下
	if _, err := Run(src, dst, Options{Tables: []string{"mig_widgets"}}); err == nil {
		t.Fatal("重跑应因目标非空被拒绝")
	}
}

func dbdriverOpenWith(driver, dsn string) (*gorm.DB, error) {
	return dbdriver.Open(driver, dbdriver.Options{DSN: dsn})
}

func dbClose(db *gorm.DB) {
	if db == nil {
		return
	}
	if sqlDB, err := db.DB(); err == nil {
		_ = sqlDB.Close()
	}
}
