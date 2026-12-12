//go:build integration

package drvmysql

// 真库集成测试：**没有 DSN 环境变量就整体跳过**，CI 与日常开发不受影响；
// 本机用 OrbStack 起实例后显式开启（README「数据库驱动」一节有一行命令）。
//
//	AF_TEST_MYSQL_DSN="af:afpass@tcp(127.0.0.1:3307)/appforge?charset=utf8mb4&parseTime=True&loc=Local" \
//	  go test -tags integration ./core/dbdriver/drvmysql/

import (
	"os"
	"strings"
	"testing"

	"github.com/TechFunWay/appforge/core/dbdriver"
)

func dsn(t *testing.T) string {
	t.Helper()
	v := strings.TrimSpace(os.Getenv("AF_TEST_MYSQL_DSN"))
	if v == "" {
		t.Skip("未设置 AF_TEST_MYSQL_DSN，跳过真库集成测试")
	}
	return v
}

const itTable = "af_it_cfg"

// cfg 显式绑到测试表：不写 TableName 的话 GORM 会解析成 cfgs，
// 建表/写入/查索引各去各的表，断言再紧也测不到东西（本轮踩过）。
type cfg struct {
	ID  uint   `gorm:"primaryKey" json:"id"`
	Usr uint   `gorm:"column:user_id" json:"usr"`
	Key string `gorm:"column:key" json:"key"`
	Val string `gorm:"column:value" json:"val"`
}

func (cfg) TableName() string { return itTable }

// 覆盖本轮真机踩过的点：保留字列名、索引存在性判断、utf8mb4 中文往返、快照能力报错。
func TestIntegrationMySQL(t *testing.T) {
	db, err := dbdriver.Open("mysql", dbdriver.Options{DSN: dsn(t)})
	if err != nil {
		t.Fatalf("连不上 MySQL（实例起了吗）：%v", err)
	}
	if err := db.Exec("DROP TABLE IF EXISTS " + itTable).Error; err != nil {
		t.Fatal(err)
	}
	// ① 保留字列名：裸写 key 在 MySQL 必 1064；map 条件必须跑得通（sysconfig 核心路径）。
	create := "CREATE TABLE " + itTable + " (id BIGINT PRIMARY KEY AUTO_INCREMENT, user_id BIGINT, `key` VARCHAR(128), value TEXT)"
	if err := db.Exec(create).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&cfg{Usr: 0, Key: "jwt_secret", Val: "x"}).Error; err != nil {
		t.Fatal(err)
	}
	var got cfg
	if err := db.Where(map[string]interface{}{"user_id": 0, "key": "jwt_secret"}).First(&got).Error; err != nil {
		t.Fatalf("map 条件查保留字列失败（门禁要求的写法跑不通？）：%v", err)
	}
	// ② 索引存在性：MySQL 没有 CREATE/DROP INDEX IF EXISTS，Migrator 判断必须准。
	if db.Migrator().HasIndex(&cfg{}, "af_it_key_idx") {
		t.Fatal("索引还没建就报存在")
	}
	createIdx := "CREATE UNIQUE INDEX af_it_key_idx ON " + itTable + " (user_id, `key`)"
	if err := db.Exec(createIdx).Error; err != nil {
		t.Fatal(err)
	}
	if !db.Migrator().HasIndex(&cfg{}, "af_it_key_idx") {
		t.Fatal("建完索引 HasIndex 必须为 true（qrcode/database 迁移守卫的依据）")
	}
	// ③ utf8mb4：中文与 emoji 原样往返。
	if err := db.Create(&cfg{Usr: 1, Key: "中文😀", Val: "值"}).Error; err != nil {
		t.Fatal(err)
	}
	var back cfg
	if err := db.Where(map[string]interface{}{"user_id": 1}).First(&back).Error; err != nil {
		t.Fatal(err)
	}
	if back.Key != "中文😀" || back.Val != "值" {
		t.Fatalf("utf8mb4 往返损坏：%+v", back)
	}
	if err := dbdriver.Snapshot(db, "/tmp/af-my-snap"); err == nil || !strings.Contains(err.Error(), "导出") {
		t.Fatalf("MySQL 物理快照必须报不支持并指路 mysqldump：%v", err)
	}
}

// DSN 缺 charset=utf8mb4 必须被驱动拒绝（真机踩过中文写坏的坑）。
func TestIntegrationMySQLRejectsBadDSN(t *testing.T) {
	dsn(t)
	if _, err := dbdriver.Open("mysql", dbdriver.Options{DSN: "af:afpass@tcp(127.0.0.1:3307)/appforge"}); err == nil || !strings.Contains(err.Error(), "utf8mb4") {
		t.Fatalf("缺 charset=utf8mb4 的 DSN 必须报错：%v", err)
	}
}
