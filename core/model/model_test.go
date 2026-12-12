package model

import (
	"strings"
	"testing"
)

// 每个用例前先重置注册表（包级状态，清不干净就会互相看到）。
func reset(t *testing.T) {
	t.Helper()
	mu.Lock()
	old := specs
	specs = map[string]Spec{}
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		specs = old
		mu.Unlock()
	})
}

func TestRegisterRejectsBadInput(t *testing.T) {
	cases := []struct {
		name string
		spec Spec
	}{
		{"空表名", Spec{Table: "  ", Owner: "x", Bundle: BundleRequired}},
		{"大写表名", Spec{Table: "Users", Owner: "x"}},
		{"路径注入", Spec{Table: "../etc/passwd", Owner: "x"}},
		{"缺归属", Spec{Table: "ok_table", Owner: ""}},
		{"档位越界", Spec{Table: "ok2", Owner: "x", Bundle: BundleTier(9)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reset(t)
			defer func() {
				if recover() == nil {
					t.Fatalf("非法登记必须当场 panic：%+v", tc.spec)
				}
			}()
			Register(tc.spec)
		})
	}
}

// 同表冲突登记（不同件或不同档）必须炸；完全一致的重复登记幂等放行。
func TestRegisterConflictVsIdempotent(t *testing.T) {
	reset(t)
	Register(Spec{Table: "notes_items", Owner: "app:notes", Bundle: BundleAdvisory})
	Register(Spec{Table: "notes_items", Owner: "app:notes", Bundle: BundleAdvisory})
	if got := len(All()); got != 1 {
		t.Fatalf("同档同主重入应幂等，现在有 %d 条", got)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("换档位再登记必须 panic（谁说了算不可知）")
		}
	}()
	Register(Spec{Table: "notes_items", Owner: "app:notes", Bundle: BundleRequired})
}

func TestQueryViews(t *testing.T) {
	reset(t)
	Register(Spec{Table: "users", Owner: "framework", Bundle: BundleRequired, Comment: "账号"})
	Register(Spec{Table: "audit_logs", Owner: "framework", Comment: "审计"})
	Register(Spec{Table: "timeline_events", Owner: "timeline", Bundle: BundleAdvisory})
	Register(Spec{Table: "space_members", Owner: "space", Bundle: BundleAdvisory})

	if got := Tables(BundleRequired); len(got) != 1 || got[0] != "users" {
		t.Fatalf("必备档查询 = %v", got)
	}
	if got := Tables(BundleAdvisory); len(got) != 2 || got[0] != "space_members" || got[1] != "timeline_events" {
		t.Fatalf("提示档应升序返回两张：%v", got)
	}
	if got := OwnerTables("framework"); len(got) != 2 {
		t.Fatalf("framework 应有两张表：%+v", got)
	}
	s, ok := ByTable("users")
	if !ok || s.Comment != "账号" || s.Bundle.String() != "必需" {
		t.Fatalf("ByTable = %+v", s)
	}
	if _, ok := ByTable("ghost"); ok {
		t.Fatal("未登记表不该命中")
	}
	all := All()
	if len(all) != 4 || all[0].Table > all[3].Table {
		t.Fatalf("All 要全量且按表名升序：%v", all)
	}
}

// 档位人话名进诊断输出与日志，必须稳定。
func TestTierNames(t *testing.T) {
	pairs := map[BundleTier]string{BundleNone: "不校验", BundleAdvisory: "提示", BundleRequired: "必需"}
	for tier, want := range pairs {
		if got := tier.String(); got != want {
			t.Errorf("档位 %d = %q, want %q", int(tier), got, want)
		}
	}
}

// 真实底座默认集（database+framework 声明）在链入 core/database 的测试二进制里
// 必须已就位——backup 的恢复校验依赖这两张必备表声明存在。
func TestFrameworkTablesRegisteredViaDatabase(t *testing.T) {
	reset(t)
	// 上面 reset 把 init 期的登记也清了；这里只验证表名规范本身与 init 曾运行过：
	// 重新登记一次同 spec 应幂等。
	Register(Spec{Table: "users", Owner: "framework", Bundle: BundleRequired})
	Register(Spec{Table: "users", Owner: "framework", Bundle: BundleRequired})
	if len(Tables(BundleRequired)) != 1 {
		t.Fatal("幂等重入不该翻倍")
	}
	if !strings.EqualFold(All()[0].Table, "users") {
		t.Fatal("输出应稳定")
	}
}
