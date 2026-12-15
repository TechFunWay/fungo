// tablename_test.go：表名派生、回退、RequiredTables、Migrate 幂等、RegisterDefaults 唯一键。
package businessconfig

import (
	"strings"
	"testing"

	"gorm.io/gorm"
)

// 应用短名 → 表名：常见应用短名是标准形态。
func TestTableNameDerivesFromIdentity(t *testing.T) {
	cases := []struct {
		name  string
		ident string
		want  string
	}{
		{name: "标准 techfunway-", ident: "techfunway-widgets", want: "widgets_business_configs"},
		{name: "标准 techfunway.", ident: "techfunway.familyhub", want: "familyhub_business_configs"},
		{name: "无前缀", ident: "widgets", want: "widgets_business_configs"},
		{name: "含空格", ident: "My App!", want: "my_app_business_configs"},
		{name: "混合大小写", ident: "techfunway-Bookmarks", want: "bookmarks_business_configs"},
		{name: "库默认身份", ident: "fungo-app", want: "fungo_business_configs"},
		{name: "空身份", ident: "", want: "fungo_business_configs"},
		{name: "数字开头", ident: "123app", want: "fungo_business_configs"},
		{name: "只有符号", ident: "!!!", want: "fungo_business_configs"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setIdentityForTest(t, tc.ident)
			if got := TableName(); got != tc.want {
				t.Fatalf("TableName(%q) = %q, want %q", tc.ident, got, tc.want)
			}
		})
	}
}

// 未 Configure 时也能安全返回中性表名（对齐底座默认值规矩）。
func TestTableNameFallsBackWhenIdentityNotConfigured(t *testing.T) {
	// 不 setIdentityForTest——直接用库默认。
	if TableName() != "fungo_business_configs" {
		t.Fatalf("默认身份应走中性表名, got %q", TableName())
	}
}

// Entity.TableName 必须与包级 TableName 一致，GORM 才会把表建对。
func TestEntityTableNameMatchesPackageTableName(t *testing.T) {
	setIdentityForTest(t, "techfunway-demo")
	if (Entity{}).TableName() != TableName() {
		t.Fatalf("Entity.TableName %q != TableName %q", (Entity{}).TableName(), TableName())
	}
}

// RequiredTables 是备份必备表清单的输入；本件只贡献一张表。
func TestRequiredTablesReturnsSingleEntry(t *testing.T) {
	setIdentityForTest(t, "techfunway-widgets")
	got := RequiredTables()
	if len(got) != 1 || got[0] != "widgets_business_configs" {
		t.Fatalf("RequiredTables = %v, want [widgets_business_configs]", got)
	}
}

func TestValidateKey(t *testing.T) {
	for _, good := range []string{"a", "a1", "a_b", "a_b_c", strings.Repeat("a", MaxKeyLen)} {
		if err := ValidateKey(good); err != nil {
			t.Errorf("合法 key %q 被拒: %v", good, err)
		}
	}
	for _, bad := range []string{"", "A", "_a", "1a", "a-b", "a.b", "a b", strings.Repeat("a", MaxKeyLen+1)} {
		if err := ValidateKey(bad); err == nil {
			t.Errorf("非法 key %q 应被拒", bad)
		}
	}
}

// Migrate 幂等回填：同一个 key 只落一行，管理员改过的值再跑 Migrate 不会被覆盖。
func TestMigrateIsIdempotentAndPreservesAdminValue(t *testing.T) {
	resetRegistryForTest(t)
	RegisterDefaults(Def{
		Key: "demo_switch", Name: "演示开关", Type: TypeSwitch,
		Default: "false", Enabled: true, Sort: 1, Description: "默认关闭=保持现有行为",
	})
	db := newTestDB(t)
	if err := Migrate(db); err != nil {
		t.Fatalf("migrate 1: %v", err)
	}
	var count int64
	if err := db.Model(&Entity{}).Where("`key` = ?", "demo_switch").Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("migrate 后行数 = %d err=%v, want 1", count, err)
	}
	// 模拟管理员改了值。
	if err := db.Model(&Entity{}).Where("`key` = ?", "demo_switch").Update("value", "true").Error; err != nil {
		t.Fatalf("管理员改值: %v", err)
	}
	// 再跑 Migrate 一次，值不能被覆盖回默认。
	if err := Migrate(db); err != nil {
		t.Fatalf("migrate 2: %v", err)
	}
	if err := db.Model(&Entity{}).Where("`key` = ?", "demo_switch").Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("重复 migrate 后行数 = %d err=%v, want 1（幂等）", count, err)
	}
	var row Entity
	if err := db.Where("`key` = ?", "demo_switch").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.Value != "true" {
		t.Fatalf("管理员改过的值被覆盖: %q", row.Value)
	}
}

// Migrate 同步展示元数据：代码改了名称/分组/排序/说明，旧库要跟上；值一律不动，
// 没有变化时也不能刷新 updated_at（Migrate 每次启动都跑）。
func TestMigrateSyncsDisplayMetadata(t *testing.T) {
	resetRegistryForTest(t)
	RegisterDefaults(Def{
		Key: "demo_text", Name: "旧名称", Type: TypeText, Group: "旧分组",
		Default: "v", Enabled: true, Sort: 1, Description: "旧说明",
	})
	db := newTestDB(t)
	if err := Migrate(db); err != nil {
		t.Fatalf("migrate 1: %v", err)
	}
	if err := db.Model(&Entity{}).Where("`key` = ?", "demo_text").Update("value", "custom").Error; err != nil {
		t.Fatalf("模拟管理员改值: %v", err)
	}

	// 模拟应用在代码里重新归类。
	registryMu.Lock()
	defs["demo_text"] = Def{
		Key: "demo_text", Name: "新名称", Type: TypeText, Group: "新分组",
		Default: "v", Enabled: true, Sort: 9, Description: "新说明",
	}
	registryMu.Unlock()
	if err := Migrate(db); err != nil {
		t.Fatalf("migrate 2: %v", err)
	}
	var row Entity
	if err := db.Where("`key` = ?", "demo_text").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.Name != "新名称" || row.Group != "新分组" || row.Sort != 9 || row.Description != "新说明" {
		t.Fatalf("展示元数据未同步: %+v", row)
	}
	if row.Value != "custom" {
		t.Fatalf("值被 Migrate 覆盖: %q", row.Value)
	}

	// 再跑一次 Migrate：元数据已一致，不应再写库（updated_at 不变）。
	before := row.UpdatedAt
	if err := Migrate(db); err != nil {
		t.Fatalf("migrate 3: %v", err)
	}
	if err := db.Where("`key` = ?", "demo_text").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if !row.UpdatedAt.Equal(before) {
		t.Fatalf("无变化时不应刷新 updated_at: %v -> %v", before, row.UpdatedAt)
	}
}

// Migrate 必须同步代码侧的 Enabled/Options/System/Type，否则升级后管理页、
// 业务 helper 和 PUT 校验会看到两套不一致的元数据；同类型时管理员改过的值不能被覆盖。
func TestMigrateSyncsCodeOwnedMetadata(t *testing.T) {
	resetRegistryForTest(t)
	RegisterDefaults(Def{
		Key: "meta_num", Name: "数值", Type: TypeNumber, Group: "g",
		Default: "3", Enabled: true, System: false, Sort: 1,
		Options: Options{Unit: "元"},
	})
	db := newTestDB(t)
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&Entity{}).Where("`key` = ?", "meta_num").Update("value", "3.5").Error; err != nil {
		t.Fatal(err)
	}

	// 代码侧修改元数据：停用、标系统项、更新 options。
	registryMu.Lock()
	defs["meta_num"] = Def{
		Key: "meta_num", Name: "数值", Type: TypeNumber, Group: "g",
		Default: "3", Enabled: false, System: true, Sort: 1,
		Options: Options{Unit: "元", Min: ptrFloat(0), Max: ptrFloat(9)},
	}
	registryMu.Unlock()
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	var row Entity
	if err := db.Where("`key` = ?", "meta_num").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.Enabled {
		t.Fatalf("Enabled 未同步为 false: %+v", row)
	}
	if !row.System {
		t.Fatalf("System 未同步为 true: %+v", row)
	}
	if !strings.Contains(row.Options, `"unit":"元"`) || !strings.Contains(row.Options, `"min":0`) {
		t.Fatalf("Options 未同步: %q", row.Options)
	}
	if row.Value != "3.5" {
		t.Fatalf("同类型时管理员值被覆盖: %q", row.Value)
	}

	// 代码侧更换类型：旧值无法按新类型解析时回落新默认值，并同步 Type。
	registryMu.Lock()
	defs["meta_num"] = Def{
		Key: "meta_num", Name: "开关", Type: TypeSwitch, Group: "g",
		Default: "true", Enabled: true, Sort: 1,
	}
	registryMu.Unlock()
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	if err := db.Where("`key` = ?", "meta_num").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.Type != string(TypeSwitch) || row.Value != "true" {
		t.Fatalf("Type/Value 未按新类型同步: type=%q value=%q", row.Type, row.Value)
	}
}

// Migrate 对每种类型都能补种（走一遍 NormalizeInput，注册期写错 default 立即暴露）。
func TestMigrateSeedsAllTypes(t *testing.T) {
	resetRegistryForTest(t)
	RegisterDefaults(
		Def{Key: "s_text", Name: "T", Type: TypeText, Default: "hello", Enabled: true},
		Def{Key: "s_switch", Name: "S", Type: TypeSwitch, Default: "true", Enabled: true},
		Def{Key: "s_number", Name: "N", Type: TypeNumber, Default: "42", Enabled: true},
		Def{Key: "s_radio", Name: "R", Type: TypeRadio, Enabled: true, Default: "a",
			Options: Options{Options: []Option{{Label: "甲", Value: "a"}, {Label: "乙", Value: "b"}}}},
		Def{Key: "s_multi", Name: "M", Type: TypeMultiselect, Enabled: true, Default: `["a"]`,
			Options: Options{Options: []Option{{Label: "甲", Value: "a"}, {Label: "乙", Value: "b"}}}},
		Def{Key: "s_json", Name: "J", Type: TypeJSON, Enabled: true, Default: `{"show":true}`,
			Options: Options{Mode: JSONModeFixed, Fields: []JSONField{{
				Key: "show", Label: "是否显示", Type: TypeSwitch, Default: jsonRawTrue,
			}}}},
	)
	db := newTestDB(t)
	if err := Migrate(db); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	var rows int64
	if err := db.Model(&Entity{}).Count(&rows).Error; err != nil || rows != 6 {
		t.Fatalf("migrate rows = %d err=%v, want 6", rows, err)
	}
}

// Migrate 拒绝非法默认值（配置错误启动期暴露，而不是把脏数据塞进表）。
func TestMigrateRejectsInvalidDefault(t *testing.T) {
	resetRegistryForTest(t)
	RegisterDefaults(Def{
		Key: "bad_radio", Name: "R", Type: TypeRadio, Default: "zzz", Enabled: true,
		Options: Options{Options: []Option{{Label: "甲", Value: "a"}}},
	})
	db := newTestDB(t)
	err := Migrate(db)
	if err == nil || !strings.Contains(err.Error(), "默认值非法") {
		t.Fatalf("非法默认值应报错, got %v", err)
	}
}

// RegisterDefaults 重复 key 立即 panic（对齐 sysconfig）。
func TestRegisterDefaultsPanicsOnDuplicate(t *testing.T) {
	resetRegistryForTest(t)
	RegisterDefaults(Def{Key: "dup", Name: "A", Type: TypeText, Default: "x", Enabled: true})
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("重复 key 应 panic")
		}
	}()
	RegisterDefaults(Def{Key: "dup", Name: "B", Type: TypeText, Default: "y", Enabled: true})
}

// RegisterDefaults 对静态错误立刻 panic：非法 key、空 name、未知类型、缺默认值。
func TestRegisterDefaultsPanicsOnBadDefinition(t *testing.T) {
	cases := []struct {
		name string
		def  Def
	}{
		{name: "非法 key", def: Def{Key: "Bad-Key", Name: "A", Type: TypeText, Default: "x"}},
		{name: "空 name", def: Def{Key: "ok", Name: "", Type: TypeText, Default: "x"}},
		{name: "未知类型", def: Def{Key: "ok", Name: "A", Type: Type("date"), Default: "x"}},
		{name: "缺默认值", def: Def{Key: "ok", Name: "A", Type: TypeText}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetRegistryForTest(t)
			defer func() {
				if r := recover(); r == nil {
					t.Fatalf("%s 应 panic", tc.name)
				}
			}()
			RegisterDefaults(tc.def)
		})
	}
}

// DefaultFunc 在 Migrate 时才求值（对齐 core/sysconfig DefaultFunc 规矩）。
func TestMigrateUsesDefaultFuncLazily(t *testing.T) {
	resetRegistryForTest(t)
	calls := 0
	RegisterDefaults(Def{
		Key: "lazy_switch", Name: "L", Type: TypeSwitch,
		DefaultFunc: func() string { calls++; return "true" },
		Enabled:     true,
	})
	if calls != 0 {
		t.Fatalf("注册期不应求值, calls = %d", calls)
	}
	db := newTestDB(t)
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	if calls == 0 {
		t.Fatal("Migrate 应对 DefaultFunc 求值")
	}
	var row Entity
	if err := db.Where("`key` = ?", "lazy_switch").First(&row).Error; err != nil || row.Value != "true" {
		t.Fatalf("DefaultFunc 未生效: %+v err=%v", row, err)
	}
}

// db 为 nil 时 Migrate 直接报错，不 panic。
func TestMigrateRejectsNilDB(t *testing.T) {
	resetRegistryForTest(t)
	RegisterDefaults(Def{Key: "any", Name: "A", Type: TypeText, Default: "x"})
	var nilDB *gorm.DB
	if err := Migrate(nilDB); err == nil {
		t.Fatal("nil db 应报错")
	}
}

// sanitizeIdent 边界：数字开头补下划线，超长截断。
func TestSanitizeIdent(t *testing.T) {
	// 首字符非字母时补前导 _，保证是合法 SQL 标识符。
	if got := sanitizeIdent("1abc"); got != "_1abc" {
		t.Errorf("开头数字应补 _, got %q", got)
	}
	long := strings.Repeat("a", 60)
	if got := sanitizeIdent(long); len(got) > 40 {
		t.Errorf("长度未截断: got %d", len(got))
	}
	if got := sanitizeIdent("!!!"); got != "" {
		t.Errorf("全符号应归零, got %q", got)
	}
}
