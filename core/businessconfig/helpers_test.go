// helpers_test.go：读取端 helper 的默认值等于旧行为 + 非法值回落 + 只读启用行。
package businessconfig

import (
	"encoding/json"
	"testing"
)

// 缺省 = 现有行为：库里没有这条配置（或 Migrate 还没跑到），helper 应回落到 Def.Default。
func TestHelpersFallBackToRegisteredDefault(t *testing.T) {
	resetRegistryForTest(t)
	RegisterDefaults(
		Def{Key: "h_bool", Name: "B", Type: TypeSwitch, Default: "false", Enabled: true},
		Def{Key: "h_int", Name: "I", Type: TypeNumber, Default: "7", Enabled: true},
		Def{Key: "h_float", Name: "F", Type: TypeNumber, Default: "3.14", Enabled: true},
		Def{Key: "h_str", Name: "S", Type: TypeText, Default: "old-behavior", Enabled: true},
		Def{Key: "h_radio", Name: "R", Type: TypeRadio, Default: "a", Enabled: true,
			Options: Options{Options: []Option{{Label: "甲", Value: "a"}, {Label: "乙", Value: "b"}}}},
		Def{Key: "h_multi", Name: "M", Type: TypeMultiselect, Default: `["a"]`, Enabled: true,
			Options: Options{Options: []Option{{Label: "甲", Value: "a"}, {Label: "乙", Value: "b"}}}},
	)
	db := newTestDB(t)
	// 没 Migrate 也能读；表空的，helper 应回落到注册默认值。
	if Bool(db, "h_bool") {
		t.Fatal("Bool 应回落到 false")
	}
	if Int(db, "h_int") != 7 {
		t.Fatalf("Int 应回落到 7, got %d", Int(db, "h_int"))
	}
	if Float(db, "h_float") != 3.14 {
		t.Fatalf("Float 应回落到 3.14, got %v", Float(db, "h_float"))
	}
	if String(db, "h_str") != "old-behavior" {
		t.Fatalf("String 应回落到注册默认")
	}
	v, l := Choice(db, "h_radio")
	if v != "a" || l != "甲" {
		t.Fatalf("Choice 应回落并给出 label, got (%q,%q)", v, l)
	}
	if got := Strings(db, "h_multi"); len(got) != 1 || got[0] != "a" {
		t.Fatalf("Strings 应回落到 [a], got %v", got)
	}
}

// 未注册的 key：helper 走零值回落（Bool=false，Int=0，String=""，Strings=[]，JSON={}）。
func TestHelpersUnknownKeyReturnZeroValues(t *testing.T) {
	resetRegistryForTest(t)
	db := newTestDB(t)
	if Bool(db, "nope") {
		t.Fatal("未注册 Bool 应为 false")
	}
	if Int(db, "nope") != 0 {
		t.Fatal("未注册 Int 应为 0")
	}
	if String(db, "nope") != "" {
		t.Fatal("未注册 String 应为空")
	}
	if got := Strings(db, "nope"); len(got) != 0 {
		t.Fatalf("未注册 Strings 应为空数组, got %v", got)
	}
	if got := JSON(db, "nope"); len(got) != 0 {
		t.Fatalf("未注册 JSON 应为空 map, got %v", got)
	}
}

// 存量非法值回落：DB 里存了不合法的字符串（比如手工 SQL 写坏 / 类型迁移漏了），
// helper 不 panic、不 500，按注册默认值回落；业务代码继续跑老行为。
func TestHelpersRecoverFromInvalidStoredValue(t *testing.T) {
	resetRegistryForTest(t)
	RegisterDefaults(
		Def{Key: "bad_multi", Name: "M", Type: TypeMultiselect, Default: `["a"]`, Enabled: true,
			Options: Options{Options: []Option{{Label: "甲", Value: "a"}}}},
		Def{Key: "bad_json", Name: "J", Type: TypeJSON, Default: `{"show":true}`, Enabled: true,
			Options: Options{Mode: JSONModeFixed, Fields: []JSONField{{
				Key: "show", Label: "S", Type: TypeSwitch, Default: jsonRawTrue,
			}}}},
		Def{Key: "bad_int", Name: "I", Type: TypeNumber, Default: "5", Enabled: true},
	)
	db := newTestDB(t)
	if err := db.Create(&Entity{Key: "bad_multi", Name: "M", Type: "multiselect", Value: `"not-array"`, Enabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&Entity{Key: "bad_json", Name: "J", Type: "json", Value: `not-json`, Enabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&Entity{Key: "bad_int", Name: "I", Type: "number", Value: `abc`, Enabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	if got := Strings(db, "bad_multi"); len(got) != 1 || got[0] != "a" {
		t.Fatalf("脏 multiselect 应回落到默认 [a], got %v", got)
	}
	if got := JSON(db, "bad_json"); got["show"] != true {
		t.Fatalf("脏 json 应回落到注册默认 {\"show\":true}, got %v", got)
	}
	if got := Int(db, "bad_int"); got != 5 {
		t.Fatalf("脏 number 应回落到注册默认 5, got %d", got)
	}
}

// Enabled=false 的行不算数：即使有值也不给业务读；helper 回落到注册默认。
// 与首个应用参考实现 businessConfigRawValue 语义一致。
func TestHelpersIgnoreDisabledRows(t *testing.T) {
	resetRegistryForTest(t)
	RegisterDefaults(Def{Key: "off_bool", Name: "B", Type: TypeSwitch, Default: "true", Enabled: true})
	db := newTestDB(t)
	if err := db.Create(&Entity{Key: "off_bool", Name: "B", Type: "switch", Value: "false", Enabled: false}).Error; err != nil {
		t.Fatal(err)
	}
	if !Bool(db, "off_bool") {
		t.Fatal("停用行不应覆盖业务读取；应回落到注册默认 true")
	}
}

// 只取一个 json 字段（BoolField / IntField）；缺字段回落到调用方给的默认。
func TestHelpersJSONFields(t *testing.T) {
	resetRegistryForTest(t)
	combo := Def{
		Key: "combo", Name: "组合", Type: TypeJSON,
		Default: `{"show_unit":true,"decimals":2,"unit_name":"位"}`,
		Enabled: true,
	}
	combo.Options.Mode = JSONModeFixed
	combo.Options.Fields = []JSONField{
		{Key: "show_unit", Label: "显示单位", Type: TypeSwitch, Default: jsonRawTrue},
		{Key: "decimals", Label: "小数位", Type: TypeNumber, Default: json.RawMessage("2")},
		{Key: "unit_name", Label: "单位", Type: TypeText, Default: json.RawMessage(`"位"`)},
	}
	RegisterDefaults(combo)
	db := newTestDB(t)
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	if !BoolField(db, "combo", "show_unit", false) {
		t.Fatal("show_unit 应为 true")
	}
	if IntField(db, "combo", "decimals", -1) != 2 {
		t.Fatal("decimals 应为 2")
	}
	if IntField(db, "combo", "not_there", 9) != 9 {
		t.Fatal("缺字段应回落到调用方默认 9")
	}
}

// intFieldFromValue 独立测试：JSON 数字、字符串数字、非法值都能正确回落。
func TestIntFieldFromValue(t *testing.T) {
	cases := []struct {
		name string
		in   interface{}
		want int
	}{
		{name: "json.Number", in: json.Number("2"), want: 2},
		{name: "float64", in: float64(3), want: 3},
		{name: "int", in: int(4), want: 4},
		{name: "string int", in: "5", want: 5},
		{name: "string float", in: "6.7", want: 0},
		{name: "bad string", in: "abc", want: 0},
		{name: "nil", in: nil, want: 0},
		{name: "bool", in: true, want: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := intFieldFromValue(tc.in, 0); got != tc.want {
				t.Errorf("intFieldFromValue(%T %v) = %d, want %d", tc.in, tc.in, got, tc.want)
			}
		})
	}
}

// nil db 传给 helper 也不崩——统一走注册默认。
func TestHelpersNilDBDoesNotPanic(t *testing.T) {
	resetRegistryForTest(t)
	RegisterDefaults(Def{Key: "n_bool", Name: "B", Type: TypeSwitch, Default: "true", Enabled: true})
	if !Bool(nil, "n_bool") {
		t.Fatal("nil db + Bool 应回落到 true")
	}
}
