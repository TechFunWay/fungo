package sysconfig

import (
	"path/filepath"
	"testing"

	"gorm.io/gorm"

	"github.com/TechFunWay/fungo/core/database"
)

// setupTestDB opens a fresh temp-dir SQLite database with all models migrated.
func setupTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := database.InitDB(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("init db: %v", err)
	}
	if err := database.AutoMigrate(db); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

func findDef(defs []ConfigDef, key string) (ConfigDef, bool) {
	for _, d := range defs {
		if d.Key == key {
			return d, true
		}
	}
	return ConfigDef{}, false
}

// TestRegistryContainsBuiltins locks the built-in config definitions:
// system-scope (site_title, site_description, allow_register, require_login,
// log_retention_days, login_expiry_days, jwt_secret) and user-scope (theme_mode).
func TestRegistryContainsBuiltins(t *testing.T) {
	// Given: the built-in registrations from init()
	// When: listing each scope
	system := ListConfigs(ScopeSystem)
	user := ListConfigs(ScopeUser)

	// Then: all built-ins are present in their scope
	for _, key := range []string{"site_title", "site_description", "allow_register", "require_login", "log_retention_days", "login_expiry_days", "jwt_secret"} {
		if _, ok := findDef(system, key); !ok {
			t.Fatalf("system registry missing built-in %q", key)
		}
	}
	if _, ok := findDef(user, "theme_mode"); !ok {
		t.Fatalf("user registry missing built-in %q", "theme_mode")
	}

	// Then: spot-check metadata of the most safety-relevant defs
	allowReg, _ := findDef(system, "allow_register")
	if allowReg.Type != TypeBool || !allowReg.Public || allowReg.Default != "true" || allowReg.Group != "访问" {
		t.Fatalf("allow_register def wrong: %+v", allowReg)
	}
	secret, _ := findDef(system, "jwt_secret")
	if !secret.Internal {
		t.Fatalf("jwt_secret must be internal: %+v", secret)
	}
	theme, _ := findDef(user, "theme_mode")
	if theme.Type != TypeSelect || theme.Default != "system" || theme.Group != "外观" {
		t.Fatalf("theme_mode def wrong: %+v", theme)
	}
	if len(theme.Options) != 3 {
		t.Fatalf("theme_mode options = %v, want 3 entries", theme.Options)
	}
	retention, ok := findDef(system, "log_retention_days")
	if !ok || retention.Type != TypeInt || retention.Default != "30" {
		t.Fatalf("log_retention_days def wrong: %+v", retention)
	}
	if Validate(retention, "-1") == nil {
		t.Fatal("negative log retention should be rejected")
	}
	expiry, ok := findDef(system, "login_expiry_days")
	if !ok || expiry.Type != TypeInt || !expiry.Public || expiry.Default != "7" {
		t.Fatalf("login_expiry_days def wrong: %+v", expiry)
	}
	if Validate(expiry, "0") == nil || Validate(expiry, "366") == nil {
		t.Fatal("login_expiry_days outside 1-365 should be rejected")
	}
	if Validate(expiry, "30") != nil {
		t.Fatal("login_expiry_days 30 should be accepted")
	}
}

// TestRegisterConfigDuplicatePanics ensures the registry refuses ambiguous
// double-registration of the same key.
func TestRegisterConfigDuplicatePanics(t *testing.T) {
	// Given: a key that is already registered (uses a test-only scope so the
	// extra entry cannot affect built-in listings)
	RegisterConfig(ConfigDef{Key: "test_duplicate_key", Scope: Scope("test"), Type: TypeString})

	// When/Then: registering the same key again panics
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic on duplicate RegisterConfig")
		}
	}()
	RegisterConfig(ConfigDef{Key: "test_duplicate_key", Scope: Scope("test"), Type: TypeString})
}

// TestInitDefaultConfigsSeedsSystemConfigs verifies a fresh database gets one
// non-empty row per registered system config.
func TestInitDefaultConfigsSeedsSystemConfigs(t *testing.T) {
	// Given: an empty migrated database
	db := setupTestDB(t)

	// When: seeding defaults
	if err := InitDefaultConfigs(db); err != nil {
		t.Fatalf("init defaults: %v", err)
	}

	// Then: every registered system config exists with a non-empty value
	for _, key := range []string{"site_title", "site_description", "allow_register", "require_login", "log_retention_days", "login_expiry_days", "jwt_secret"} {
		value, err := GetConfig(db, key, 0)
		if err != nil {
			t.Fatalf("seeded config %q missing: %v", key, err)
		}
		if value == "" {
			t.Fatalf("seeded config %q is empty", key)
		}
	}
}

// TestInitDefaultConfigsPreservesAdminEdits runs the seeder twice: values an
// admin changed between runs must survive, and no duplicate rows may appear.
func TestInitDefaultConfigsPreservesAdminEdits(t *testing.T) {
	// Given: a seeded database where the admin edited site_title
	db := setupTestDB(t)
	if err := InitDefaultConfigs(db); err != nil {
		t.Fatalf("first seed: %v", err)
	}
	if err := UpdateConfig(db, "site_title", "Edited Title", 0); err != nil {
		t.Fatalf("edit: %v", err)
	}

	// When: the seeder runs again (restart)
	if err := InitDefaultConfigs(db); err != nil {
		t.Fatalf("second seed: %v", err)
	}

	// Then: the admin edit survives and no rows are duplicated
	value, err := GetConfig(db, "site_title", 0)
	if err != nil {
		t.Fatal(err)
	}
	if value != "Edited Title" {
		t.Fatalf("admin edit overwritten, site_title = %q", value)
	}
	var count int64
	if err := db.Model(&database.SystemConfig{}).Where("user_id = 0").Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 7 {
		t.Fatalf("system config rows = %d, want 7 (no duplicates)", count)
	}
}

// TestInitDefaultConfigsRandomSeedsJWTSecret proves two independent installs
// get distinct JWT secrets.
func TestInitDefaultConfigsRandomSeedsJWTSecret(t *testing.T) {
	// Given: two independent fresh installs
	db1 := setupTestDB(t)
	db2 := setupTestDB(t)

	// When: seeding both
	if err := InitDefaultConfigs(db1); err != nil {
		t.Fatal(err)
	}
	if err := InitDefaultConfigs(db2); err != nil {
		t.Fatal(err)
	}

	// Then: each gets a non-empty, distinct jwt_secret
	s1, err1 := GetConfig(db1, "jwt_secret", 0)
	s2, err2 := GetConfig(db2, "jwt_secret", 0)
	if err1 != nil || err2 != nil {
		t.Fatalf("jwt_secret not seeded: %v / %v", err1, err2)
	}
	if s1 == "" || s2 == "" {
		t.Fatal("jwt_secret seeded empty")
	}
	if s1 == s2 {
		t.Fatalf("jwt_secret not random: both %q", s1)
	}
}

// Public 是代码侧属性：已有行要跟随注册定义同步，否则改为私有后老库仍会公开暴露。
func TestInitDefaultConfigsSyncsPublicFlag(t *testing.T) {
	def := ConfigDef{
		Key: "public_flag_sync", Scope: ScopeSystem, Type: TypeString,
		Default: "v", Public: true, Group: "测试", Label: "公开标记",
	}
	RegisterConfig(def)
	t.Cleanup(func() { delete(configRegistry, def.Key) })

	db := setupTestDB(t)
	if err := InitDefaultConfigs(db); err != nil {
		t.Fatal(err)
	}
	read := func() database.SystemConfig {
		t.Helper()
		var row database.SystemConfig
		if err := db.Where(map[string]interface{}{"user_id": 0, "key": def.Key}).First(&row).Error; err != nil {
			t.Fatal(err)
		}
		return row
	}
	if row := read(); !row.Public {
		t.Fatalf("初始 Public 应为 true: %+v", row)
	}
	// 模拟老库 public 列漂移：改回 false 后再跑 InitDefaultConfigs 应恢复为代码定义 true。
	if err := db.Model(&database.SystemConfig{}).Where(map[string]interface{}{"user_id": 0, "key": def.Key}).
		Update("public", false).Error; err != nil {
		t.Fatal(err)
	}
	if err := InitDefaultConfigs(db); err != nil {
		t.Fatal(err)
	}
	if row := read(); !row.Public {
		t.Fatalf("InitDefaultConfigs 应把 Public 同步回 true: %+v", row)
	}

	// 代码侧改为非公开：同步行标记，并且公开接口必须立即排除。
	configRegistry[def.Key] = ConfigDef{
		Key: def.Key, Scope: ScopeSystem, Type: TypeString,
		Default: "v", Public: false, Group: "测试", Label: "公开标记",
	}
	if err := InitDefaultConfigs(db); err != nil {
		t.Fatal(err)
	}
	if row := read(); row.Public {
		t.Fatalf("代码改为非公开后库中 Public 应同步 false: %+v", row)
	}
	publics, err := GetPublicConfigs(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := publics[def.Key]; ok {
		t.Fatal("非公开配置不应出现在公开接口")
	}
}

// 公开接口只取 user_id=0 且注册定义为 Public 的项，并且与数据库 public 列取交集。
func TestGetPublicConfigsUserIdAndRegistryIntersection(t *testing.T) {
	def := ConfigDef{
		Key: "public_intersection", Scope: ScopeSystem, Type: TypeString,
		Default: "system", Public: true, Group: "测试", Label: "交集测试",
	}
	RegisterConfig(def)
	t.Cleanup(func() { delete(configRegistry, def.Key) })
	db := setupTestDB(t)
	if err := InitDefaultConfigs(db); err != nil {
		t.Fatal(err)
	}
	// 用户行同 key 且 public=true 不能覆盖/冒充系统公开配置。
	if err := db.Create(&database.SystemConfig{UserID: 7, Key: def.Key, Value: "user-leak", Public: true}).Error; err != nil {
		t.Fatal(err)
	}
	// 未注册的 public 行也不能暴露。
	if err := db.Create(&database.SystemConfig{UserID: 0, Key: "ghost_public", Value: "ghost", Public: true}).Error; err != nil {
		t.Fatal(err)
	}
	// 数据库仍是 public=true，但注册定义已改为非公开：接口取交集后必须排除。
	configRegistry[def.Key] = ConfigDef{
		Key: def.Key, Scope: ScopeSystem, Type: TypeString,
		Default: "system", Public: false, Group: "测试", Label: "交集测试",
	}
	publics, err := GetPublicConfigs(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := publics[def.Key]; ok {
		t.Fatalf("注册定义 Public=false 时不应公开: %v", publics[def.Key])
	}
	if _, ok := publics["ghost_public"]; ok {
		t.Fatal("未注册的 public 行不应公开")
	}
	if got := publics["site_description"]; got == "" || got == "user-leak" {
		t.Fatalf("用户行不应影响系统公开配置: %q", got)
	}
}

// TestValidateRejectsInvalidValues covers bool/int/select mismatches.
func TestValidateRejectsInvalidValues(t *testing.T) {
	cases := []struct {
		name  string
		def   ConfigDef
		value string
	}{
		{"bool rejects maybe", ConfigDef{Key: "b", Type: TypeBool}, "maybe"},
		{"bool rejects 1", ConfigDef{Key: "b", Type: TypeBool}, "1"},
		{"int rejects abc", ConfigDef{Key: "i", Type: TypeInt}, "abc"},
		{"int rejects 1.5", ConfigDef{Key: "i", Type: TypeInt}, "1.5"},
		{"select rejects unknown option", ConfigDef{Key: "s", Type: TypeSelect, Options: []string{"a", "b"}}, "c"},
		{"select rejects empty", ConfigDef{Key: "s", Type: TypeSelect, Options: []string{"a", "b"}}, ""},
	}
	for _, tc := range cases {
		// When/Then: an ill-typed value is rejected
		if err := Validate(tc.def, tc.value); err == nil {
			t.Fatalf("%s: Validate(%q) accepted", tc.name, tc.value)
		}
	}
}

// TestValidateAcceptsValidValues covers the happy paths for every type.
func TestValidateAcceptsValidValues(t *testing.T) {
	cases := []struct {
		name  string
		def   ConfigDef
		value string
	}{
		{"string accepts anything", ConfigDef{Key: "s", Type: TypeString}, "whatever"},
		{"string accepts empty", ConfigDef{Key: "s", Type: TypeString}, ""},
		{"bool accepts true", ConfigDef{Key: "b", Type: TypeBool}, "true"},
		{"bool accepts false", ConfigDef{Key: "b", Type: TypeBool}, "false"},
		{"int accepts positive", ConfigDef{Key: "i", Type: TypeInt}, "42"},
		{"int accepts negative", ConfigDef{Key: "i", Type: TypeInt}, "-7"},
		{"select accepts listed option", ConfigDef{Key: "s", Type: TypeSelect, Options: []string{"a", "b"}}, "a"},
	}
	for _, tc := range cases {
		// When/Then: a well-typed value passes
		if err := Validate(tc.def, tc.value); err != nil {
			t.Fatalf("%s: Validate(%q) = %v", tc.name, tc.value, err)
		}
	}
}

// TestListConfigsSortsBySort 锁定渲染顺序：Sort 小的在前，同 Sort 按 Key。
// 分组顺序取组内最小 Sort，所以内建项必须「基础 → 访问 → 系统」。
func TestListConfigsSortsBySort(t *testing.T) {
	system := ListConfigs(ScopeSystem)
	index := make(map[string]int, len(system))
	for i, def := range system {
		index[def.Key] = i
	}
	if !(index["site_title"] < index["allow_register"] &&
		index["allow_register"] < index["require_login"] &&
		index["require_login"] < index["login_expiry_days"] &&
		index["login_expiry_days"] < index["log_retention_days"]) {
		t.Fatalf("system configs order wrong: %v", index)
	}
}

// TestBuildConfigGroupsPreservesOrder 锁定分组清单：按条目出现顺序汇总，重复分组不拆开。
func TestBuildConfigGroupsPreservesOrder(t *testing.T) {
	metas := []ConfigMeta{
		{Key: "a", Group: "基础"},
		{Key: "b", Group: "基础"},
		{Key: "c", Group: "访问"},
		{Key: "d", Group: "基础"},
	}
	groups := BuildConfigGroups(metas)
	if len(groups) != 2 {
		t.Fatalf("groups = %+v, want 2 项", groups)
	}
	if groups[0].Name != "基础" || groups[0].Count != 3 {
		t.Fatalf("第一组 = %+v，want 基础/3", groups[0])
	}
	if groups[1].Name != "访问" || groups[1].Count != 1 {
		t.Fatalf("第二组 = %+v，want 访问/1", groups[1])
	}
	if empty := BuildConfigGroups(nil); empty == nil || len(empty) != 0 {
		t.Fatalf("空输入应返回非 nil 空切片，得到 %#v", empty)
	}
}

// TestNormalizePerType 锁定六种类型的落库形态：不合法的值必须在写库前被拒绝，
// 合法的值统一成一种规范写法（同样的选择不会产生两种库值）。
func TestNormalizePerType(t *testing.T) {
	intDef := ConfigDef{Key: "count", Label: "数量", Type: TypeInt, Min: ptrInt(1), Max: ptrInt(10)}
	multiDef := ConfigDef{Key: "tags", Label: "标签", Type: TypeMultiselect, Options: []string{"a", "b", "c"}}
	jsonDef := ConfigDef{Key: "meta", Label: "元数据", Type: TypeJSON}
	selectDef := ConfigDef{Key: "mode", Label: "模式", Type: TypeSelect, Options: []string{"x", "y"}}

	cases := []struct {
		name string
		def  ConfigDef
		in   string
		want string
		ok   bool
	}{
		{"text keeps spaces", ConfigDef{Key: "t", Label: "文本", Type: TypeString}, "  hi  ", "  hi  ", true},
		{"bool trims", ConfigDef{Key: "b", Label: "开关", Type: TypeBool}, " true ", "true", true},
		{"bool rejects other", ConfigDef{Key: "b", Label: "开关", Type: TypeBool}, "yes", "", false},
		{"int canonicalizes", intDef, "007", "7", true},
		{"int rejects below min", intDef, "0", "", false},
		{"int rejects above max", intDef, "11", "", false},
		{"int rejects decimal", intDef, "1.5", "", false},
		{"select trims", selectDef, " x ", "x", true},
		{"select rejects unknown", selectDef, "z", "", false},
		{"multiselect orders and dedupes", multiDef, `["c","a","c"]`, `["a","c"]`, true},
		{"multiselect allows explicit empty", multiDef, `[]`, `[]`, true},
		{"multiselect rejects unknown", multiDef, `["d"]`, "", false},
		{"multiselect rejects non-array", multiDef, `"a"`, "", false},
		{"multiselect rejects empty string", multiDef, "  ", "", false},
		{"json compacts", jsonDef, `{ "b": 1, "a": [2, 3] }`, `{"a":[2,3],"b":1}`, true},
		{"json rejects array", jsonDef, `[1,2]`, "", false},
		{"json rejects broken", jsonDef, `{"a":`, "", false},
		{"json rejects empty", jsonDef, "", "", false},
	}
	for _, tc := range cases {
		got, err := Normalize(tc.def, tc.in)
		if tc.ok {
			if err != nil {
				t.Fatalf("%s: Normalize(%q) = %v, want %q", tc.name, tc.in, err, tc.want)
			}
			if got != tc.want {
				t.Fatalf("%s: Normalize(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
			}
			continue
		}
		if err == nil {
			t.Fatalf("%s: Normalize(%q) 应被拒绝，得到 %q", tc.name, tc.in, got)
		}
	}
}

// TestNormalizeJSONModes 锁定 JSON 的三种结构：
// fixed 只能改声明的字段值，hybrid 可加动态键，dynamic 任意对象。
func TestNormalizeJSONModes(t *testing.T) {
	fields := []JSONField{
		{Key: "title", Label: "标题", Type: TypeString, Default: `"系统通知"`},
		{Key: "silent", Label: "静默", Type: TypeBool, Default: `false`},
		{Key: "channel", Label: "渠道", Type: TypeSelect, Options: []string{"站内", "邮件"}, Default: `"站内"`},
		{Key: "version", Label: "版本", Type: TypeInt, Default: `1`, Readonly: true},
	}
	fixed := ConfigDef{Key: "tpl", Label: "通知模板", Type: TypeJSON, JSONMode: JSONModeFixed, JSONFields: fields}
	hybrid := ConfigDef{Key: "tpl2", Label: "通知模板", Type: TypeJSON, JSONMode: JSONModeHybrid, JSONFields: fields}
	dynamic := ConfigDef{Key: "tpl3", Label: "通知模板", Type: TypeJSON}

	cases := []struct {
		name string
		def  ConfigDef
		in   string
		want string
		ok   bool
	}{
		{
			name: "fixed accepts declared keys and sorts them",
			def:  fixed,
			in:   `{"version":1,"channel":"邮件","silent":true,"title":"升级"}`,
			want: `{"channel":"邮件","silent":true,"title":"升级","version":1}`,
			ok:   true,
		},
		{"fixed rejects missing field", fixed, `{"title":"x","silent":true,"version":1}`, "", false},
		{"fixed rejects extra field", fixed, `{"title":"x","silent":true,"channel":"站内","version":1,"extra":1}`, "", false},
		{"fixed rejects readonly change", fixed, `{"title":"x","silent":true,"channel":"站内","version":2}`, "", false},
		{"fixed rejects wrong type", fixed, `{"title":"x","silent":"true","channel":"站内","version":1}`, "", false},
		{"fixed rejects unknown option", fixed, `{"title":"x","silent":true,"channel":"短信","version":1}`, "", false},
		{"hybrid accepts dynamic key", hybrid, `{"title":"x","silent":true,"channel":"站内","version":1,"shop_id":"s1"}`, `{"channel":"站内","shop_id":"s1","silent":true,"title":"x","version":1}`, true},
		{"hybrid rejects invalid dynamic key", hybrid, `{"title":"x","silent":true,"channel":"站内","version":1,"Bad-Key":1}`, "", false},
		{"dynamic accepts any object", dynamic, `{"anything":[1,2],"ok":true}`, `{"anything":[1,2],"ok":true}`, true},
	}
	for _, tc := range cases {
		got, err := Normalize(tc.def, tc.in)
		if tc.ok {
			if err != nil {
				t.Fatalf("%s: Normalize(%s) = %v, want %s", tc.name, tc.in, err, tc.want)
			}
			if got != tc.want {
				t.Fatalf("%s: Normalize(%s) = %s, want %s", tc.name, tc.in, got, tc.want)
			}
			continue
		}
		if err == nil {
			t.Fatalf("%s: Normalize(%s) 应被拒绝，得到 %s", tc.name, tc.in, got)
		}
	}
}

// TestRegisterConfigRejectsInvalidDef 锁定注册期校验：类型、候选项、JSON 结构写错直接 panic，
// 且失败的定义不会进注册表。
func TestRegisterConfigRejectsInvalidDef(t *testing.T) {
	bad := []ConfigDef{
		{Key: "bad_mode", Type: TypeJSON, JSONMode: "whatever", JSONFields: []JSONField{{Key: "a", Label: "A", Type: TypeString, Default: `"x"`}}},
		{Key: "no_fields", Type: TypeJSON, JSONMode: JSONModeFixed},
		{Key: "bad_field_key", Type: TypeJSON, JSONMode: JSONModeFixed, JSONFields: []JSONField{{Key: "Bad", Label: "B", Type: TypeString, Default: `"x"`}}},
		{Key: "bad_field_default", Type: TypeJSON, JSONMode: JSONModeFixed, JSONFields: []JSONField{{Key: "a", Label: "A", Type: TypeBool, Default: `"not-bool"`}}},
		{Key: "bad_select", Type: TypeSelect},
	}
	for _, def := range bad {
		func() {
			defer func() {
				if recover() == nil {
					t.Fatalf("配置 %q 应 panic", def.Key)
				}
			}()
			RegisterConfig(def)
		}()
		if _, ok := GetConfigDef(def.Key); ok {
			t.Fatalf("非法配置 %q 不应进注册表", def.Key)
		}
	}
}
