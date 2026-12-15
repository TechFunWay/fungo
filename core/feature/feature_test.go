package feature

import (
	"errors"
	"strings"
	"testing"
)

// 每个用例用自己的件 ID，结束把注册表还原——注册表是包级状态，
// 不清干净的话下一个测试会看到上一轮的件（这类"测试互相喂状态"的坑，
// 底座在 kit/apps 那边已经踩过一次）。
func snapshot(t *testing.T) {
	t.Helper()
	mu.Lock()
	oldRegistry, oldDisabled := registry, disabled
	// 先清空：注册表是包级状态，不清就会看到上一个用例登记的件。
	registry = map[string]*Feature{}
	disabled = map[string]bool{}
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		registry, disabled = oldRegistry, oldDisabled
		mu.Unlock()
	})
}

func ids(items []*Feature) string {
	out := make([]string, 0, len(items))
	for _, f := range items {
		out = append(out, f.ID)
	}
	return strings.Join(out, ",")
}

func TestRegisterRejectsDuplicatesAndEmptyID(t *testing.T) {
	snapshot(t)
	Register(Feature{ID: "alpha", Name: "甲"})
	defer func() {
		if recover() == nil {
			t.Fatal("同 ID 重复登记必须 panic（装配顺序会决定行为，必须当场炸）")
		}
	}()
	Register(Feature{ID: "alpha", Name: "冒充的甲"})
}

func TestRegisterRejectsEmptyID(t *testing.T) {
	snapshot(t)
	defer func() {
		if recover() == nil {
			t.Fatal("空 ID 必须 panic")
		}
	}()
	Register(Feature{ID: "   ", Name: "没有名字"})
}

// Needs 决定装配顺序：被依赖的先装配（例如 timeline 需要 space，space 必须在前）。
func TestAllSortsByNeeds(t *testing.T) {
	snapshot(t)
	Register(Feature{ID: "timeline", Name: "时间线", Needs: []string{"space"}})
	Register(Feature{ID: "space", Name: "空间"})
	Register(Feature{ID: "search", Name: "搜索"})
	if got := ids(All()); got != "search,space,timeline" {
		t.Fatalf("装配顺序不对：%s（space 必须排在 timeline 之前）", got)
	}
}

func TestCheckReportsMissingAndUnknown(t *testing.T) {
	snapshot(t)
	Register(Feature{ID: "timeline", Name: "时间线", Needs: []string{"space"}})
	if err := Check(); err == nil || !strings.Contains(err.Error(), "space") {
		t.Fatalf("缺件必须报出来：%v", err)
	}

	snapshot(t)
	Register(Feature{ID: "space", Name: "空间"})
	Disable("spcae") // 故意拼错
	if err := Check(); err == nil || !strings.Contains(err.Error(), "不存在的件") {
		t.Fatalf("拼错开关名必须报错，不能静默无效：%v", err)
	}
}

// Disable 之后：不装配、不报缺件（关掉的件不算需要满足的依赖）。
func TestDisableSkipsMountAndNeeds(t *testing.T) {
	snapshot(t)
	mounted := ""
	Register(Feature{ID: "a", Name: "甲", Mount: func(ctx *Context) { mounted += "a" }})
	Register(Feature{ID: "b", Name: "乙", Needs: []string{"a"}, Mount: func(ctx *Context) { mounted += "b" }})
	if err := Check(); err != nil {
		t.Fatalf("依赖齐全不该报错：%v", err)
	}
	RunMount(&Context{})
	if mounted != "ab" {
		t.Fatalf("装配顺序错：%s", mounted)
	}

	snapshot(t)
	mounted = ""
	Register(Feature{ID: "a", Name: "甲", Mount: func(ctx *Context) { mounted += "a" }})
	Register(Feature{ID: "b", Name: "乙", Needs: []string{"a"}, Mount: func(ctx *Context) { mounted += "b" }})
	Disable("a")
	if Enabled("a") {
		t.Fatal("Disable 未生效")
	}
	RunMount(&Context{})
	if mounted != "" {
		t.Fatalf("关掉一个件之后，依赖它的件也不该偷偷装上：%s", mounted)
	}
}

// 钩子缺失是合法的（很多件只需要 Mount），且 AfterMigrate 的错误必须带上件名。
func TestHooksAreOptionalAndErrorsNamed(t *testing.T) {
	snapshot(t)
	Register(Feature{ID: "only-mount", Name: "只挂路由", Mount: func(*Context) {}})
	Register(Feature{ID: "broken", Name: "会失败", AfterMigrate: func(*Context) error { return errors.New("库不通") }})
	if err := RunAfterMigrate(&Context{}); err == nil || !strings.Contains(err.Error(), "broken") {
		t.Fatalf("件失败要能看出是哪个件：%v", err)
	}
	RunStart(&Context{}) // 没有 Run 钩子的件必须安静跳过
}

// Shutdown 按装配逆序：后装的先收尾（与 apps 的关停口径一致）。
func TestShutdownRunsInReverse(t *testing.T) {
	snapshot(t)
	order := ""
	Register(Feature{ID: "a", Name: "甲", Shutdown: func(*Context) { order += "a" }})
	Register(Feature{ID: "b", Name: "乙", Needs: []string{"a"}, Shutdown: func(*Context) { order += "b" }})
	RunShutdown(&Context{})
	if order != "ba" {
		t.Fatalf("关停应逆序：%s", order)
	}
}

// Statuses 要把被关掉的件也列出来（否则管理页看不到"原来还有这件"）。
func TestStatusesListsDisabledToo(t *testing.T) {
	snapshot(t)
	Register(Feature{ID: "on", Name: "开着"})
	Register(Feature{ID: "off", Name: "关着"})
	Disable("off")
	views := Statuses()
	if len(views) != 2 {
		t.Fatalf("应列出全部两件：%+v", views)
	}
	for _, v := range views {
		if v.ID == "off" && v.Enabled {
			t.Fatal("被关掉的件必须显示 enabled=false")
		}
	}
}

// 依赖链级联停用必须如实反映：Enabled 是「是否参与本次装配」，Note 要说明被哪条依赖挡住。
func TestStatusesReportsCascadedDisable(t *testing.T) {
	snapshot(t)
	Register(Feature{ID: "a", Name: "甲"})
	Register(Feature{ID: "b", Name: "乙", Needs: []string{"a"}})
	Register(Feature{ID: "c", Name: "丙", Needs: []string{"b"}})
	Register(Feature{ID: "d", Name: "丁"})
	Disable("a")

	byID := map[string]View{}
	for _, v := range Statuses() {
		byID[v.ID] = v
	}
	if byID["a"].Enabled || byID["b"].Enabled || byID["c"].Enabled {
		t.Fatalf("级联停用的件必须报告 enabled=false：%+v", byID)
	}
	if !byID["d"].Enabled {
		t.Fatalf("无关件应保持 enabled=true：%+v", byID["d"])
	}
	if !strings.Contains(byID["a"].Note, "已被显式关闭") {
		t.Fatalf("a 的 note 应说明被显式关闭：%+v", byID["a"])
	}
	if !strings.Contains(byID["b"].Note, "a") {
		t.Fatalf("b 的 note 应指向停用的依赖 a：%+v", byID["b"])
	}
	if !strings.Contains(byID["c"].Note, "b") {
		t.Fatalf("c 的 note 应指向不可用的依赖 b：%+v", byID["c"])
	}
	if byID["d"].Note != "" {
		t.Fatalf("正常件不该有 note：%+v", byID["d"])
	}
}

// BeforeMigrate 是"改结构前的最后一道闸"：任一件失败必须带着件名返回，
// 且顺序按 Needs 拓扑（备份件要在别的件之前把快照拍掉）。
func TestBeforeMigrateRunsInOrderAndNamesFailure(t *testing.T) {
	snapshot(t)
	order := ""
	Register(Feature{ID: "backup", Name: "备份", BeforeMigrate: func(*Context) error { order += "backup"; return nil }})
	Register(Feature{ID: "space", Name: "空间", Needs: []string{"backup"}, BeforeMigrate: func(*Context) error { order += "space"; return nil }})
	if err := RunBeforeMigrate(&Context{}); err != nil {
		t.Fatal(err)
	}
	if order != "backupspace" {
		t.Fatalf("迁移前钩子顺序错：%s", order)
	}

	snapshot(t)
	Register(Feature{ID: "guard", Name: "守卫", BeforeMigrate: func(*Context) error { return errors.New("磁盘只读") }})
	Register(Feature{ID: "later", Name: "后面的", BeforeMigrate: func(*Context) error { t.Error("前一件已失败，不该继续跑"); return nil }})
	if err := RunBeforeMigrate(&Context{}); err == nil || !strings.Contains(err.Error(), "guard") {
		t.Fatalf("要能看出是哪个件挡的：%v", err)
	}
}

// 没登记 BeforeMigrate 的件必须安静跳过（多数件都不关心结构变更）。
func TestBeforeMigrateSkipsNilHooks(t *testing.T) {
	snapshot(t)
	Register(Feature{ID: "quiet", Name: "没有迁移前钩子"})
	if err := RunBeforeMigrate(&Context{}); err != nil {
		t.Fatal(err)
	}
}
