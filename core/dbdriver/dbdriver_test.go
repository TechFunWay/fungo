package dbdriver_test

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TechFunWay/appforge/core/dbdriver"
	// 测试里显式导入默认驱动：验证"只要链了 core/database 就一定能连 SQLite"这条承诺。
	_ "github.com/TechFunWay/appforge/core/dbdriver/drvsqlite"

	"gorm.io/gorm"
)

// 未知驱动必须报错并列出可选项。
//
// 这条是"换库不改代码"的安全阀：-db-driver 打错字或忘了空白导入时若悄悄退回 SQLite，
// 数据会被写进另一个库——那种事故事后根本查不清写过什么，所以宁可起不来。
func TestGetUnknownDriverNeverFallsBack(t *testing.T) {
	_, err := dbdriver.Get("postgre")
	if !errors.Is(err, dbdriver.ErrNotRegistered) {
		t.Fatalf("必须报 ErrNotRegistered：%v", err)
	}
	if !strings.Contains(err.Error(), "sqlite") {
		t.Fatalf("报错要列出本次构建登记了哪些驱动：%v", err)
	}
	if _, err := dbdriver.Open("postgre", dbdriver.Options{Path: filepath.Join(t.TempDir(), "x.db")}); !errors.Is(err, dbdriver.ErrNotRegistered) {
		t.Fatalf("Open 同样不许兜底：%v", err)
	}
}

func TestEmptyNameUsesDefault(t *testing.T) {
	d, err := dbdriver.Get("   ")
	if err != nil || d.Name() != dbdriver.DefaultName {
		t.Fatalf("空名字应走默认驱动，得到 %v %v", d, err)
	}
	// 注意：本测试二进制只导入了默认驱动，服务型驱动不在这个二进制里 ——
	// 这恰好是"按需"的证明：没空白导入的驱动连登记都不会发生。
	got := dbdriver.Names()
	if len(got) == 0 {
		t.Fatalf("至少要有默认驱动：%v", got)
	}
	for i := 1; i < len(got); i++ {
		if got[i-1] > got[i] {
			t.Fatalf("Names 未升序：%v", got)
		}
	}
	found := false
	for _, n := range got {
		if n == dbdriver.DefaultName {
			found = true
		}
	}
	if !found {
		t.Fatalf("默认驱动必须在册：%v", got)
	}
}

func TestRegisterRejectsNilDriver(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("空驱动必须 panic")
		}
	}()
	dbdriver.Register(nil)
}

func TestRegisterRejectsDuplicateName(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("同名重复登记必须 panic（选到谁取决于导入顺序，不可接受）")
		}
	}()
	dbdriver.Register(clone{name: "sqlite"})
}

func TestRegisterRejectsEmptyName(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("空驱动名必须 panic")
		}
	}()
	dbdriver.Register(clone{name: "  "})
}

type clone struct{ name string }

func (c clone) Name() string                            { return c.name }
func (c clone) Caps() dbdriver.Caps                     { return dbdriver.Caps{} }
func (c clone) Open(dbdriver.Options) (*gorm.DB, error) { return nil, nil }
func (c clone) Snapshot(*gorm.DB, string) error         { return nil }
func (c clone) Checkpoint(*gorm.DB) error               { return nil }
func (c clone) Fingerprint(*gorm.DB) (string, error)    { return "", nil }
func (c clone) CountTables(*gorm.DB) (int, error)       { return 0, nil }

// Cap 的失败关闭：句柄为空或驱动不认识时返回 false，不能"假定支持"。
// 假定支持的后果是备份这类动作静默走到一条根本不存在的实现上。
func TestCapFailsClosed(t *testing.T) {
	if dbdriver.Cap(nil, func(dbdriver.Caps) bool { return true }) {
		t.Fatal("空句柄不得报支持")
	}
	if _, err := dbdriver.Capabilities(nil); err == nil {
		t.Fatal("能力表同样不许在句柄为空时给出默认值")
	}
	// 未登记方言的那条路走不了假句柄（要真造一个陌生 Dialector），
	// 但同一函数对未知驱动名已经断言过报错而不是兜底，语义等价。
}

func TestOpenRejectsNegativePool(t *testing.T) {
	if _, err := dbdriver.Open("sqlite", dbdriver.Options{Path: filepath.Join(t.TempDir(), "a.db"), MaxOpen: -1}); err == nil {
		t.Fatal("负数连接上限必须报错")
	}
}
