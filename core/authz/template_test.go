package authz

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
)

// snapshotTemplateRegistry 保存并恢复模板注册表，防止用例间串扰
// （注册表是进程级全局，同包其他测试也会看到）。
func snapshotTemplateRegistry(t *testing.T) {
	t.Helper()
	tplMu.Lock()
	userCopy := make(map[string]Template, len(tplUser))
	for k, v := range tplUser {
		userCopy[k] = cloneTemplate(v)
	}
	orderCopy := append([]string(nil), tplOrder...)
	tplMu.Unlock()
	t.Cleanup(func() {
		tplMu.Lock()
		tplUser = userCopy
		tplOrder = orderCopy
		tplMu.Unlock()
	})
}

func TestBuiltinTemplatesFixedPrefix(t *testing.T) {
	snapshotTemplateRegistry(t)
	if err := RegisterTemplate("z_last", "垫底", []string{"item:view"}); err != nil {
		t.Fatal(err)
	}
	list := Templates()
	if len(list) != 4 {
		t.Fatalf("模板数 %d", len(list))
	}
	wantKeys := []string{TemplateFollowRole, TemplateNone, TemplateAll, "z_last"}
	for i, k := range wantKeys {
		if list[i].Key != k {
			t.Fatalf("第%d个模板应为 %s，实际 %s", i, k, list[i].Key)
		}
	}
	for i := 0; i < 3; i++ {
		if !list[i].Builtin {
			t.Fatalf("前三个必须 Builtin=true")
		}
		if len(list[i].Caps) != 0 {
			t.Fatalf("内置模板 Caps 应为空，展开由矩阵现算")
		}
	}
	if list[3].Builtin {
		t.Fatal("自定义模板不应是 Builtin")
	}
}

func TestBuiltinTemplatesCannotBeOverridden(t *testing.T) {
	snapshotTemplateRegistry(t)
	for _, k := range []string{TemplateFollowRole, TemplateNone, TemplateAll} {
		err := RegisterTemplate(k, "冒名", []string{"item:view"})
		if !errors.Is(err, ErrTemplateBuiltin) {
			t.Fatalf("内置键 %s 注册应报 ErrTemplateBuiltin：%v", k, err)
		}
		if err := ReplaceTemplate(k, "冒名", []string{"item:view"}); !errors.Is(err, ErrTemplateBuiltin) {
			t.Fatalf("内置键 %s 覆盖应报 ErrTemplateBuiltin：%v", k, err)
		}
		if err := UnregisterTemplate(k); !errors.Is(err, ErrTemplateBuiltin) {
			t.Fatalf("内置键 %s 删除应报 ErrTemplateBuiltin：%v", k, err)
		}
	}
	// 注册表内容不受失败注册影响
	if got := Templates(); len(got) != 3 {
		t.Fatalf("失败注册不应污染注册表，现在共 %d 个", len(got))
	}
	if !IsBuiltinTemplate(TemplateAll) || IsBuiltinTemplate("item:view") {
		t.Fatal("IsBuiltinTemplate 判定错")
	}
}

func TestRegisterTemplateValidationAndNormalize(t *testing.T) {
	snapshotTemplateRegistry(t)
	bad := []struct{ name, key, disp string }{
		{"空键", "", "x"},
		{"大写键", "ReadOnly", "x"},
		{"中划线键", "read-only", "x"},
		{"数字开头", "1read", "x"},
		{"单字符键", "r", "x"},
		{"含空格键", "read only", "x"},
		{"超 64 键", "a" + string(make([]byte, 64)), "x"},
		{"空显示名", "read_only", "  "},
		{"超长显示名", "read_only", string(make([]byte, MaxTemplateDisplayName+1))},
	}
	for _, tc := range bad {
		if err := RegisterTemplate(tc.key, tc.disp, []string{"item:view"}); !errors.Is(err, ErrTemplateInvalid) {
			t.Fatalf("%s 应报 ErrTemplateInvalid：%v", tc.name, err)
		}
	}
	// 能力键形状问题
	if err := RegisterTemplate("caps_blank", "含空白", []string{"item view"}); !errors.Is(err, ErrTemplateInvalid) {
		t.Fatalf("能力键含空格应报错：%v", err)
	}
	long := make([]byte, MaxTemplateCapKeyLen+1)
	for i := range long {
		long[i] = 'a'
	}
	if err := RegisterTemplate("caps_long", "超长键", []string{string(long)}); !errors.Is(err, ErrTemplateInvalid) {
		t.Fatalf("能力键超长应报错")
	}
	many := make([]string, MaxTemplateCaps+1)
	for i := range many {
		many[i] = fmt.Sprintf("item:view%d", i)
	}
	if err := RegisterTemplate("caps_many", "超量", many); !errors.Is(err, ErrTemplateInvalid) {
		t.Fatalf("能力键超上限应报错：%v", err)
	}
	// 正常登记：去空、去重、保输入顺序（矩阵顺序留给展开时排）
	if err := RegisterTemplate("read_only", " 只读 ", []string{" item:view ", "item:view", "", "member:view"}); err != nil {
		t.Fatal(err)
	}
	g, ok := GetTemplate("read_only")
	if !ok || g.DisplayName != "只读" || !reflect.DeepEqual(g.Caps, []string{"item:view", "member:view"}) {
		t.Fatalf("登记整理结果错：%+v", g)
	}
	// 重复键：ErrTemplateExists，先登记的保持不动
	if err := RegisterTemplate("read_only", "冒名", []string{"item:delete"}); !errors.Is(err, ErrTemplateExists) {
		t.Fatalf("重复键应报 ErrTemplateExists：%v", err)
	}
	if g, _ := GetTemplate("read_only"); g.DisplayName != "只读" {
		t.Fatal("失败注册不得改动已有模板")
	}
	// ReplaceTemplate 允许覆盖（Save/Load 的内存侧语义）
	if err := ReplaceTemplate("read_only", "只读v2", nil); err != nil {
		t.Fatal(err)
	}
	if g, _ := GetTemplate("read_only"); g.DisplayName != "只读v2" || len(g.Caps) != 0 {
		t.Fatalf("Replace 结果错：%+v", g)
	}
	// Unregister 后 Get 报不存在；再删也报不存在
	if err := UnregisterTemplate("read_only"); err != nil {
		t.Fatal(err)
	}
	if _, ok := GetTemplate("read_only"); ok {
		t.Fatal("删除后不应查得到")
	}
	if err := UnregisterTemplate("read_only"); !errors.Is(err, ErrTemplateNotFound) {
		t.Fatalf("重复删除应报 ErrTemplateNotFound：%v", err)
	}
}

func TestGetAndTemplatesAreCopies(t *testing.T) {
	snapshotTemplateRegistry(t)
	if err := RegisterTemplate("mutate", "防改", []string{"item:view"}); err != nil {
		t.Fatal(err)
	}
	g, _ := GetTemplate("mutate")
	g.Caps[0] = "item:delete"
	g.DisplayName = "污染"
	for _, v := range Templates() {
		if v.Key == "mutate" {
			v.Caps[0] = "item:edit"
		}
	}
	g2, _ := GetTemplate("mutate")
	if g2.Caps[0] != "item:view" || g2.DisplayName != "防改" {
		t.Fatalf("注册表被外部副本改动污染：%+v", g2)
	}
}

func TestTemplatePermissionsEquivalenceWithManualChecks(t *testing.T) {
	snapshotTemplateRegistry(t)
	m := demoMatrix(t)
	// 同一批勾选：一条走「手工勾选」Encode，一条走「模板展开」，必须逐字节一致
	manual := []string{"member:view", " item:view ", "item:view", "item:delete"}
	manualRaw, err := m.Encode(manual)
	if err != nil {
		t.Fatal(err)
	}
	if err := RegisterTemplate("t_eq", "等价组", manual); err != nil {
		t.Fatal(err)
	}
	tplRaw, err := m.TemplatePermissions("t_eq")
	if err != nil {
		t.Fatal(err)
	}
	if tplRaw != manualRaw {
		t.Fatalf("模板展开应与手工勾选逐字节一致：%s vs %s", tplRaw, manualRaw)
	}
	// 旧键：模板登记原样保留旧键，展开时与手工勾选同走 ExpandLegacy
	if err := RegisterTemplate("t_legacy", "旧键组", []string{"item"}); err != nil {
		t.Fatal(err)
	}
	legacyTpl, err := m.TemplatePermissions("t_legacy")
	if err != nil {
		t.Fatal(err)
	}
	legacyManual, err := m.Encode([]string{"item"})
	if err != nil {
		t.Fatal(err)
	}
	if legacyTpl != legacyManual || legacyTpl != `["item:view","item:create","item:edit","item:delete","member:view"]` {
		t.Fatalf("旧键展开不一致或结果错：%s vs %s", legacyTpl, legacyManual)
	}
	// 矩阵不认识的能力键：报错，绝不产出半套权限
	if err := RegisterTemplate("t_ghost", "坏键组", []string{"item:view", "ghost:key"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.TemplatePermissions("t_ghost"); !errors.Is(err, ErrTemplateInvalid) {
		t.Fatalf("含未知键模板应报 ErrTemplateInvalid：%v", err)
	}
	// 不存在的模板
	if _, err := m.TemplatePermissions("nope_not_here"); !errors.Is(err, ErrTemplateNotFound) {
		t.Fatalf("未知模板应报 ErrTemplateNotFound：%v", err)
	}
}

func TestTemplateBuiltinExpansionSemantics(t *testing.T) {
	m := demoMatrix(t)
	follow, err := m.TemplatePermissions(TemplateFollowRole)
	if err != nil || follow != "" {
		t.Fatalf("follow_role 应展开为空串：%q %v", follow, err)
	}
	none, err := m.TemplatePermissions(TemplateNone)
	if err != nil || none != "[]" {
		t.Fatalf("none 应展开为 []：%q %v", none, err)
	}
	all, err := m.TemplatePermissions(TemplateAll)
	if err != nil {
		t.Fatal(err)
	}
	wantAll, err := m.Encode(m.Keys())
	if err != nil || all != wantAll {
		t.Fatalf("all 应等于全键 Encode：%s vs %s (%v)", all, wantAll, err)
	}
	// 与判定语义的闭环：解析回来逐项对 Allowed
	if _, explicit := m.ParseOverride(follow); explicit {
		t.Fatal("follow_role 展开必须是非显式（跟随角色）")
	}
	keys, explicit := m.ParseOverride(none)
	if !explicit || len(keys) != 0 {
		t.Fatal("none 展开必须是显式空集")
	}
	allKeys, explicit := m.ParseOverride(all)
	if !explicit || !reflect.DeepEqual(allKeys, m.Keys()) {
		t.Fatal("all 展开应还原权威全量键")
	}
}

// TestAllowedEquivalenceAcrossRoles 钉死「用模板」与「手工勾选」在判定层的等价：
// 对全部角色 × 全部能力格，Allowed 结果必须一致。
func TestAllowedEquivalenceAcrossRoles(t *testing.T) {
	snapshotTemplateRegistry(t)
	m := demoMatrix(t)
	caps := []string{"item:view", "item:delete", "member:manage"}
	if err := RegisterTemplate("t_allowed", "判定等价", caps); err != nil {
		t.Fatal(err)
	}
	tplRaw, err := m.TemplatePermissions("t_allowed")
	if err != nil {
		t.Fatal(err)
	}
	manualRaw, err := m.Encode(caps)
	if err != nil {
		t.Fatal(err)
	}
	k1, e1 := m.ParseOverride(tplRaw)
	k2, e2 := m.ParseOverride(manualRaw)
	for _, role := range []string{"owner", "editor", "viewer", "restricted", "", "ghost"} {
		for _, key := range m.Keys() {
			if a, b := m.Allowed(role, k1, e1, key), m.Allowed(role, k2, e2, key); a != b {
				t.Fatalf("角色 %s 格 %s 判定不一致", role, key)
			}
			// 交叉验证一个已知期望值
			want := false
			switch role {
			case "owner":
				want = true
			case "editor", "viewer", "restricted", "", "ghost":
				want = key == "item:view" || key == "item:delete" || key == "member:manage"
			}
			if got := m.Allowed(role, k1, e1, key); got != want {
				t.Fatalf("角色 %s 格 %s 期望 %v 实际 %v", role, key, want, got)
			}
		}
	}
}

func TestTemplateFromPermissionsClone(t *testing.T) {
	snapshotTemplateRegistry(t)
	m := demoMatrix(t)
	// A 空间成员的显式勾选（乱序 + 重复 + 坏键，模拟界面多次编辑后的库值）
	aRaw := `["item:delete","item:view","item:delete","ghost:key"]`
	caps, err := m.TemplateFromPermissions(aRaw)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(caps, []string{"item:view", "item:delete"}) {
		t.Fatalf("克隆应整理成权威顺序可识别集：%v", caps)
	}
	// 登记成模板并应用到 B 空间成员
	if err := m.RegisterTemplateFromPermissions("t_clone", "从A克隆", aRaw); err != nil {
		t.Fatal(err)
	}
	bRaw, err := m.TemplatePermissions("t_clone")
	if err != nil {
		t.Fatal(err)
	}
	if bRaw != `["item:view","item:delete"]` {
		t.Fatalf("应用展开错：%s", bRaw)
	}
	// 判定等价：B 成员对每一格的可得性与 A 完全一致（同矩阵假设下跨空间同清单）
	kA, eA := m.ParseOverride(aRaw)
	kB, eB := m.ParseOverride(bRaw)
	for _, role := range []string{"", "member", "restricted", "editor", "viewer"} {
		for _, key := range m.Keys() {
			if m.Allowed(role, kA, eA, key) != m.Allowed(role, kB, eB, key) {
				t.Fatalf("跨空间克隆后判定漂移：%s/%s", role, key)
			}
		}
	}
	// 显式零权限可克隆（得到具名零权限模板）
	emptyCaps, err := m.TemplateFromPermissions("[]")
	if err != nil || len(emptyCaps) != 0 {
		t.Fatalf("[] 应克隆为空键集：%v %v", emptyCaps, err)
	}
	// 全坏键：识别部分是空集，仍是合法克隆（=显式零权限，与守卫看到的一致）
	if caps, err := m.TemplateFromPermissions(`["ghost:a"]`); err != nil || len(caps) != 0 {
		t.Fatalf("全坏键克隆应得空集：%v %v", caps, err)
	}
	// 旧键克隆：展开成新键（与手工勾选同源）
	caps, err = m.TemplateFromPermissions(`["item"]`)
	if err != nil || !reflect.DeepEqual(caps, []string{"item:view", "item:create", "item:edit", "item:delete", "member:view"}) {
		t.Fatalf("旧键克隆展开错：%v %v", caps, err)
	}
	// 空串（跟随角色）与脏数据不可克隆
	if _, err := m.TemplateFromPermissions(""); !errors.Is(err, ErrTemplateInvalid) {
		t.Fatalf("空串克隆应报 ErrTemplateInvalid：%v", err)
	}
	if _, err := m.TemplateFromPermissions("  "); !errors.Is(err, ErrTemplateInvalid) {
		t.Fatal("空白串同样不可克隆")
	}
	if _, err := m.TemplateFromPermissions("坏数据{{{"); !errors.Is(err, ErrTemplateInvalid) {
		t.Fatalf("脏数据克隆应报 ErrTemplateInvalid：%v", err)
	}
	if _, err := m.TemplateFromPermissions("null"); !errors.Is(err, ErrTemplateInvalid) {
		t.Fatalf("null 不是合法勾选数组，克隆应报 ErrTemplateInvalid：%v", err)
	}
}

func TestRegisterTemplateFromPermissionsErrors(t *testing.T) {
	snapshotTemplateRegistry(t)
	m := demoMatrix(t)
	// 克隆源合法但目标键撞内置 → ErrTemplateBuiltin
	if err := m.RegisterTemplateFromPermissions(TemplateNone, "冒名", `["item:view"]`); !errors.Is(err, ErrTemplateBuiltin) {
		t.Fatalf("%v", err)
	}
	// 克隆源非法 → 不占键
	if err := m.RegisterTemplateFromPermissions("t_src_bad", "坏源", ""); !errors.Is(err, ErrTemplateInvalid) {
		t.Fatalf("%v", err)
	}
	if _, ok := GetTemplate("t_src_bad"); ok {
		t.Fatal("失败克隆不应留下模板")
	}
}

// TestConcurrentTemplateRegistry 并发登记 / 覆盖 / 删除 / 展开 / 列表，-race 下必须干净。
func TestConcurrentTemplateRegistry(t *testing.T) {
	snapshotTemplateRegistry(t)
	m := demoMatrix(t)
	const workers, each = 8, 25
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < each; i++ {
				key := fmt.Sprintf("conc_%d_%d", w, i)
				if err := RegisterTemplate(key, "并发模板", []string{"item:view", "member:view"}); err != nil {
					t.Errorf("并发注册 %s 失败: %v", key, err)
					return
				}
				if err := ReplaceTemplate(key, "并发模板v2", []string{"item:view"}); err != nil {
					t.Errorf("并发覆盖失败: %v", err)
					return
				}
				if _, err := m.TemplatePermissions(key); err != nil {
					t.Errorf("并发展开失败: %v", err)
					return
				}
				if err := UnregisterTemplate(key); err != nil {
					t.Errorf("并发删除失败: %v", err)
					return
				}
			}
		}(w)
	}
	// 同时有读者
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				views := m.TemplateViews()
				if len(views) < 3 {
					t.Errorf("读到的列表过短: %d", len(views))
					return
				}
				_, _ = json.Marshal(views)
			}
		}()
	}
	wg.Wait()
	left := Templates()
	if len(left) != 3 {
		t.Fatalf("并发收尾后应只剩内置 3 个，实际 %d", len(left))
	}
}
