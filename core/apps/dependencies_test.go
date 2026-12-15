package apps

import (
	"strings"
	"testing"

	"gorm.io/gorm"
)

// withRegistry 在测试里临时替换全局注册表，结束自动还原：
// 装配协议的正确性必须在受控的模块集合上验证，不能依赖其它测试的残留注册。
func withRegistry(t *testing.T, items ...App) {
	t.Helper()
	saved := registered
	registered = append([]App(nil), items...)
	t.Cleanup(func() { registered = saved })
}

// setDisabled 通过注入的 DisabledLoader 重设「被停用模块」快照，测试不依赖数据库。
func setDisabled(t *testing.T, set map[string]bool) {
	t.Helper()
	prev := DisabledLoader
	t.Cleanup(func() { DisabledLoader = prev; state.disabled = map[string]bool{} })
	DisabledLoader = func(*gorm.DB) (map[string]bool, error) { return cloneMap(set), nil }
	state.load()
}

func TestOrderedFollowsDependencies(t *testing.T) {
	withRegistry(t,
		App{Name: "notify_x", Requires: []string{"space_x"}},
		App{Name: "space_x"},
		App{Name: "chores_x", Requires: []string{"space_x", "notify_x"}},
	)
	var order []string
	for _, a := range Ordered() {
		order = append(order, a.Name)
	}
	joined := strings.Join(order, ",")
	if !strings.HasPrefix(joined, "space_x,") {
		t.Fatalf("被依赖的模块必须排在前面：%v", order)
	}
	at := map[string]int{}
	for i, name := range order {
		at[name] = i
	}
	if !(at["space_x"] < at["notify_x"] && at["notify_x"] < at["chores_x"]) {
		t.Fatalf("依赖链顺序错误：%v", order)
	}
	// 两次调用结果必须一致（稳定排序，不随 map 遍历顺序抖动）。
	again := []string{}
	for _, a := range Ordered() {
		again = append(again, a.Name)
	}
	if strings.Join(again, ",") != joined {
		t.Fatalf("Ordered 结果不稳定：%v vs %v", order, again)
	}
}

func TestOrderedKeepsRegistrationOrderWithoutDependencies(t *testing.T) {
	withRegistry(t, App{Name: "b"}, App{Name: "a"}, App{Name: "c"})
	got := []string{}
	for _, a := range Ordered() {
		got = append(got, a.Name)
	}
	if strings.Join(got, ",") != "b,a,c" {
		t.Fatalf("没有依赖时应保持注册顺序：%v", got)
	}
}

func TestCheckReportsAssemblyErrors(t *testing.T) {
	cases := []struct {
		name string
		apps []App
		want string
	}{
		{"缺少 ID", []App{{Name: "  "}}, "缺少 Name"},
		{"ID 重复", []App{{Name: "dup"}, {Name: "dup"}}, "重复注册"},
		{"依赖不存在", []App{{Name: "a", Requires: []string{"ghost"}}}, "依赖了不存在的模块"},
		{"自我依赖", []App{{Name: "a", Requires: []string{"a"}}}, "依赖了自己"},
		{"成环", []App{{Name: "a", Requires: []string{"b"}}, {Name: "b", Requires: []string{"a"}}}, "成环"},
		{"路由前缀冲突", []App{{Name: "a", RoutePrefix: "/x"}, {Name: "b", RoutePrefix: "/x"}}, "路由前缀冲突"},
		{"事件主题不合规", []App{{Name: "a", Events: []EventSpec{{Topic: "bare"}}}}, "模块.实体.动作"},
		{"事件主题两段", []App{{Name: "a", Events: []EventSpec{{Topic: "chores.created"}}}}, "模块.实体.动作"},
		{"事件主题空段", []App{{Name: "a", Events: []EventSpec{{Topic: "chores..created"}}}}, "模块.实体.动作"},
		{"事件主题大写", []App{{Name: "a", Events: []EventSpec{{Topic: "Chores.task.created"}}}}, "模块.实体.动作"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withRegistry(t, tc.apps...)
			err := Check()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("应报出 %q，实际 %v", tc.want, err)
			}
		})
	}
}

func TestCheckReportsSeveralProblemsAtOnce(t *testing.T) {
	withRegistry(t,
		App{Name: "dup"}, App{Name: "dup"},
		App{Name: "a", Requires: []string{"ghost"}},
	)
	err := Check()
	if err == nil {
		t.Fatal("应返回错误")
	}
	text := err.Error()
	for _, want := range []string{"重复注册", "依赖了不存在的模块"} {
		if !strings.Contains(text, want) {
			t.Fatalf("应一次报全，缺 %q：%s", want, text)
		}
	}
	if strings.Count(text, "  - ") < 2 {
		t.Fatalf("多个问题应分行列出：%s", text)
	}
}

func TestCheckPassesOnValidRegistry(t *testing.T) {
	withRegistry(t,
		App{Name: "space"},
		App{Name: "chores", Requires: []string{"space"}, Events: []EventSpec{{Topic: "chores.task.created", Publish: true}}, Jobs: []JobSpec{{Name: "chores_due"}}},
		// 重复声明与空串要在归一化时被抹掉，不该报错（自我依赖是另一回事，见上面的用例）。
		App{Name: "ledger", Requires: []string{"space", "space", "  "}},
	)
	if err := Check(); err != nil {
		t.Fatalf("合法注册表不该报错：%v", err)
	}
	if deps := DependencyGraph()["ledger"]; len(deps) != 1 || deps[0] != "space" {
		t.Fatalf("依赖应去空、去重，实际 %v", deps)
	}
}

func TestUnavailablePropagatesAlongDependencies(t *testing.T) {
	withRegistry(t,
		App{Name: "core"},
		App{Name: "mid", Requires: []string{"core"}},
		App{Name: "leaf", Requires: []string{"mid"}},
	)
	setDisabled(t, map[string]bool{"core": true})

	for _, name := range []string{"core", "mid", "leaf"} {
		if !Unavailable(name) {
			t.Fatalf("%s 应随依赖链一起不可用", name)
		}
	}
	if IsDisabled("leaf") {
		t.Fatal("leaf 自身没被停用，只有 Unavailable 该为真——两者语义必须分开")
	}

	setDisabled(t, map[string]bool{})
	for _, name := range []string{"core", "mid", "leaf"} {
		if Unavailable(name) {
			t.Fatalf("%s 在依赖全启用时应可用", name)
		}
	}

	// 依赖没注册（装配缺失）同样算不可用；不存在的模块本身返回 false，交给调用方判存在性。
	withRegistry(t, App{Name: "orphan", Requires: []string{"ghost"}})
	setDisabled(t, map[string]bool{})
	if !Unavailable("orphan") {
		t.Fatal("依赖缺失时应不可用")
	}
	if Unavailable("ghost") {
		t.Fatal("未注册的模块不该被判不可用")
	}

	// 成环表在 Check 之前也可能被调用：必须靠 visited 防环，不能栈溢出。
	withRegistry(t, App{Name: "c1", Requires: []string{"c2"}}, App{Name: "c2", Requires: []string{"c1"}})
	setDisabled(t, map[string]bool{"c1": true})
	if !Unavailable("c1") || !Unavailable("c2") {
		t.Fatal("环上节点应照常判定，且不得无限递归")
	}
}

func TestMissingDependenciesListsDisabledAndMissing(t *testing.T) {
	withRegistry(t,
		App{Name: "space"},
		App{Name: "chores", Requires: []string{"space", "ghost", "paid"}},
		App{Name: "paid"},
	)
	setDisabled(t, map[string]bool{"paid": true})
	got := strings.Join(MissingDependencies("chores"), ",")
	if got != "ghost,paid" {
		t.Fatalf("应列出缺失与已停用的依赖，实际 %q", got)
	}
	if MissingDependencies("space") != nil {
		t.Fatal("无依赖的模块应返回 nil")
	}
	if MissingDependencies("nope") != nil {
		t.Fatal("未注册模块应返回 nil，由调用方判存在性")
	}
}

func TestOrderedFallsBackOnBrokenGraph(t *testing.T) {
	withRegistry(t, App{Name: "a", Requires: []string{"b"}}, App{Name: "b", Requires: []string{"a"}})
	order := []string{}
	for _, m := range Ordered() {
		order = append(order, m.Name)
	}
	if strings.Join(order, ",") != "a,b" {
		t.Fatalf("坏图上 Ordered 必须退回注册顺序而不是丢模块：%v", order)
	}
}

// TestListModuleViewsCarriesAssemblyMetadata 锁死模块管理页要能自解释：
// 依赖、事件、定时任务、可用性与缺失依赖都必须在 /api/modules 里给出，
// 前端不必翻代码就知道「这个模块是什么、为什么要它不可用」。
func TestListModuleViewsCarriesAssemblyMetadata(t *testing.T) {
	withRegistry(t,
		App{Name: "core", DisplayName: "内核", Summary: "被大家依赖"},
		App{
			Name: "chores", DisplayName: "家务", RoutePrefix: "/chores", NavPosition: 20,
			Summary:  "家务轮值与积分",
			Requires: []string{"core", "core", " "},
			Events: []EventSpec{
				{Topic: "chores.task.created", Publish: true, Description: "新建任务"},
				{Topic: "points.point.awarded", Publish: false, Description: "订阅积分发放"},
			},
			Jobs: []JobSpec{{Name: "chores_daily", Schedule: "每天 03:30", Description: "生成当日任务"}},
		},
	)
	setDisabled(t, map[string]bool{"core": true})

	views := listModuleViews()
	byID := map[string]ModuleView{}
	for _, v := range views {
		byID[v.ID] = v
	}
	// core 被停用：两态都应为 false。
	core := byID["core"]
	if core.Enabled || core.Available {
		t.Fatalf("被停用的模块 Enabled/Available 都应为 false：%+v", core)
	}
	chores := byID["chores"]
	if !chores.Enabled {
		t.Fatal("chores 自身未被停用，Enabled 应为 true")
	}
	if chores.Available {
		t.Fatal("依赖被停用，Available 必须为 false（Enabled/Available 两态不能合并）")
	}
	if got := strings.Join(chores.Missing, ","); got != "core" {
		t.Fatalf("Missing = %q, want core", got)
	}
	if got := strings.Join(chores.Requires, ","); got != "core" {
		t.Fatalf("Requires 应去空去重，实际 %q", got)
	}
	if chores.Summary != "家务轮值与积分" || chores.DisplayName != "家务" || chores.RoutePrefix != "/chores" {
		t.Fatalf("基础元数据丢失：%+v", chores)
	}
	if len(chores.Events) != 2 || chores.Events[0].Topic != "chores.task.created" || !chores.Events[0].Publish {
		t.Fatalf("事件声明未透出：%+v", chores.Events)
	}
	if chores.Events[1].Publish {
		t.Fatalf("订阅项 publish 应为 false：%+v", chores.Events[1])
	}
	if len(chores.Jobs) != 1 || chores.Jobs[0].Name != "chores_daily" || chores.Jobs[0].Schedule != "每天 03:30" {
		t.Fatalf("定时任务声明未透出：%+v", chores.Jobs)
	}
}
