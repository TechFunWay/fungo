package drvpostgres

import (
	"errors"
	"strings"
	"testing"

	"github.com/TechFunWay/appforge/core/dbdriver"
)

// 没有真库可连时也必须能验的东西：登记名、能力表、缺 DSN 的报错，
// 以及"不支持物理快照"要说清楚该用什么替代（只回一句不支持，运维会卡在原地）。
func TestDriverRegistersItself(t *testing.T) {
	d, err := dbdriver.Get(DriverName)
	if err != nil {
		t.Fatalf("驱动没登记：%v（已登记：%v）", err, dbdriver.Names())
	}
	if d.Name() != "postgres" {
		t.Fatalf("驱动名 = %s", d.Name())
	}
	caps := d.Caps()
	if caps.DatabaseFile || caps.PhysicalSnapshot || caps.CheckpointBeforeSwap {
		t.Fatal("服务型库不该声称自己是文件库，否则整目录数据包会打出缺主库的包")
	}
	if !caps.MultiWriter {
		t.Fatal("服务型库应允许多写，连接池不该被限成 1")
	}
	if caps.StringEquality != "binary" {
		t.Fatalf("字符串比较语义 = %s，这条决定用户名唯一性行为", caps.StringEquality)
	}
	if caps.FulltextCJK {
		t.Fatal("中文全文检索要额外装扩展/解析器，没验过之前不许报 true")
	}
}

func TestOpenRequiresExplicitDSN(t *testing.T) {
	_, err := dbdriver.Open(DriverName, dbdriver.Options{Path: "/tmp/should-not-be-used.db"})
	if err == nil || !strings.Contains(err.Error(), "-db-dsn") {
		t.Fatalf("缺 DSN 必须直接拒绝并给出参数名，不许拿文件路径去猜连接串：%v", err)
	}
}

func TestSnapshotSaysWhatToUseInstead(t *testing.T) {
	d, err := dbdriver.Get(DriverName)
	if err != nil {
		t.Fatal(err)
	}
	err = d.Snapshot(nil, "/tmp/x")
	if !errors.Is(err, dbdriver.ErrUnsupported) {
		t.Fatalf("物理快照必须报 ErrUnsupported：%v", err)
	}
	if !strings.Contains(err.Error(), "dbmigrate") && !strings.Contains(err.Error(), "dump") {
		t.Fatalf("要指出替代路线：%v", err)
	}
	if err := d.Checkpoint(nil); !errors.Is(err, dbdriver.ErrUnsupported) {
		t.Fatalf("检查点同样应报不支持：%v", err)
	}
}
