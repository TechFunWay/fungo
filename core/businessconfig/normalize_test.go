// normalize_test.go：值与 options 校验的迁移用例（对齐首个应用参考实现的同名测试）。
// 关键约束：类型合法 / 候选项 / 范围 / 大小上限 / json 三模式 / 只读字段 / 数字与字符串等价比较。
package businessconfig

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestNormalizeInputTypes(t *testing.T) {
	choices := json.RawMessage(`{"options":[{"label":"甲","value":"a"},{"label":"乙","value":"b"}]}`)
	longText, _ := json.Marshal(strings.Repeat("x", MaxTextBytes+1))
	longJSON := json.RawMessage(`{"mode":"dynamic","fields":[],"padding":"` + strings.Repeat("x", MaxJSONBytes) + `"}`)
	cases := []struct {
		name      string
		key       string
		typ       string
		options   json.RawMessage
		value     json.RawMessage
		wantValue string
		wantErr   string
	}{
		{name: "text 保留原文", key: "t1", typ: "text", value: json.RawMessage(`"  hello  "`), wantValue: "  hello  "},
		{name: "switch true", key: "s1", typ: "switch", value: json.RawMessage(`true`), wantValue: "true"},
		{name: "switch false", key: "s1", typ: "switch", value: json.RawMessage(`false`), wantValue: "false"},
		{name: "switch 拒绝字符串", key: "s1", typ: "switch", value: json.RawMessage(`"true"`), wantErr: "必须是布尔值"},
		{name: "radio 合法", key: "r1", typ: "radio", options: choices, value: json.RawMessage(`"a"`), wantValue: "a"},
		{name: "radio 拒绝未知", key: "r1", typ: "radio", options: choices, value: json.RawMessage(`"c"`), wantErr: "不在 options"},
		{name: "radio 要求字符串", key: "r1", typ: "radio", options: choices, value: json.RawMessage(`1`), wantErr: "必须是字符串"},
		{name: "multiselect 合法", key: "m1", typ: "multiselect", options: choices, value: json.RawMessage(`["a","b"]`), wantValue: `["a","b"]`},
		{name: "multiselect 空数组", key: "m1", typ: "multiselect", options: choices, value: json.RawMessage(`[]`), wantValue: `[]`},
		{name: "multiselect 拒绝未知", key: "m1", typ: "multiselect", options: choices, value: json.RawMessage(`["a","c"]`), wantErr: "不在 options"},
		{name: "multiselect 拒绝标量", key: "m1", typ: "multiselect", options: choices, value: json.RawMessage(`"a"`), wantErr: "必须是数组"},
		{name: "json dynamic 任意对象", key: "j1", typ: "json", options: json.RawMessage(`{"mode":"dynamic","fields":[]}`), value: json.RawMessage(`{"anything":[1,true]}`), wantValue: `{"anything":[1,true]}`},
		{name: "json 拒绝数组", key: "j1", typ: "json", options: json.RawMessage(`{"mode":"dynamic","fields":[]}`), value: json.RawMessage(`[]`), wantErr: "必须是对象"},
		{name: "非法 key", key: "Bad-Key", typ: "text", value: json.RawMessage(`"x"`), wantErr: "key 必须匹配"},
		{name: "未知类型", key: "u1", typ: "date", value: json.RawMessage(`"x"`), wantErr: "不支持的业务配置类型"},
		{name: "text 大小上限", key: "t2", typ: "text", value: longText, wantErr: "文本值大小不能超过"},
		{name: "json 大小上限", key: "j2", typ: "json", options: json.RawMessage(`{"mode":"dynamic","fields":[]}`), value: longJSON, wantErr: "JSON 值大小不能超过"},
		{name: "number 整数", key: "n1", typ: "number", value: json.RawMessage(`42`), wantValue: "42"},
		{name: "number 小数", key: "n1", typ: "number", value: json.RawMessage(`3.14`), wantValue: "3.14"},
		{name: "number 负值", key: "n1", typ: "number", value: json.RawMessage(`-7`), wantValue: "-7"},
		{name: "number 拒绝字符串", key: "n1", typ: "number", value: json.RawMessage(`"1"`), wantErr: "必须是数字"},
		{name: "number 拒绝 NaN", key: "n1", typ: "number", value: json.RawMessage(`null`), wantErr: "必须是数字"},
		{name: "number min 边界", key: "n1", typ: "number", options: json.RawMessage(`{"min":1,"max":10}`), value: json.RawMessage(`0`), wantErr: "不能小于 1"},
		{name: "number max 边界", key: "n1", typ: "number", options: json.RawMessage(`{"min":1,"max":10}`), value: json.RawMessage(`11`), wantErr: "不能大于 10"},
		{name: "number precision 整数", key: "n1", typ: "number", options: json.RawMessage(`{"precision":0}`), value: json.RawMessage(`1.5`), wantErr: "必须是整数"},
		{name: "number precision 小数位", key: "n1", typ: "number", options: json.RawMessage(`{"precision":1}`), value: json.RawMessage(`1.25`), wantErr: "小数位不能超过 1 位"},
		{name: "number 范围内合法", key: "n1", typ: "number", options: json.RawMessage(`{"min":1,"max":10,"precision":1}`), value: json.RawMessage(`5.5`), wantValue: "5.5"},
		// 浮点误差回归：0.29*100 / 1.15*100 在 float64 下略小于整数，不能误判为超精度。
		{name: "number 0.29 precision 2", key: "n1", typ: "number", options: json.RawMessage(`{"precision":2}`), value: json.RawMessage(`0.29`), wantValue: "0.29"},
		{name: "number 1.15 precision 2", key: "n1", typ: "number", options: json.RawMessage(`{"precision":2}`), value: json.RawMessage(`1.15`), wantValue: "1.15"},
		{name: "number trailing zero precision 1", key: "n1", typ: "number", options: json.RawMessage(`{"precision":1}`), value: json.RawMessage(`1.50`), wantValue: "1.50"},
		{name: "number exponent precision 0", key: "n1", typ: "number", options: json.RawMessage(`{"precision":0}`), value: json.RawMessage(`1.5e1`), wantValue: "1.5e1"},
		{name: "number exponent precision exceeded", key: "n1", typ: "number", options: json.RawMessage(`{"precision":1}`), value: json.RawMessage(`1.25e0`), wantErr: "小数位不能超过 1 位"},
		{name: "value 为空拒绝", key: "e1", typ: "text", value: json.RawMessage(``), wantErr: "value 不能为空"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotValue, _, err := NormalizeInput(tc.key, tc.typ, tc.options, tc.value)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("normalize: %v", err)
			}
			if gotValue != tc.wantValue {
				t.Fatalf("value = %q, want %q", gotValue, tc.wantValue)
			}
		})
	}
}

func TestNormalizeInputJSONModes(t *testing.T) {
	fixed := json.RawMessage(`{"mode":"fixed","fields":[
		{"key":"title","label":"标题","type":"text","default":"x"},
		{"key":"count","label":"数量","type":"number","default":1,"min":0,"max":10},
		{"key":"enabled","label":"启用","type":"switch","default":true},
		{"key":"choice","label":"选择","type":"radio","options":[{"label":"甲","value":"a"}],"default":"a"},
		{"key":"locked","label":"锁定","type":"number","default":2,"readonly":true}]}`)
	hybrid := json.RawMessage(strings.Replace(string(fixed), `"mode":"fixed"`, `"mode":"hybrid"`, 1))
	cases := []struct {
		name    string
		options json.RawMessage
		value   json.RawMessage
		wantErr string
	}{
		{name: "fixed 键完全匹配", options: fixed, value: json.RawMessage(`{"title":"ok","count":3,"enabled":false,"choice":"a","locked":2}`)},
		{name: "fixed 缺字段", options: fixed, value: json.RawMessage(`{"title":"ok","count":3,"enabled":false,"choice":"a"}`), wantErr: "缺少固定字段"},
		{name: "fixed 多字段", options: fixed, value: json.RawMessage(`{"title":"ok","count":3,"enabled":false,"choice":"a","locked":2,"extra":1}`), wantErr: "未声明字段"},
		{name: "fixed 只读不符", options: fixed, value: json.RawMessage(`{"title":"ok","count":3,"enabled":false,"choice":"a","locked":3}`), wantErr: "只读字段"},
		{name: "fixed 字段类型错", options: fixed, value: json.RawMessage(`{"title":"ok","count":"3","enabled":false,"choice":"a","locked":2}`), wantErr: "必须是数字"},
		{name: "fixed 数字超范围", options: fixed, value: json.RawMessage(`{"title":"ok","count":11,"enabled":false,"choice":"a","locked":2}`), wantErr: "不能大于 10"},
		{name: "hybrid 允许额外键", options: hybrid, value: json.RawMessage(`{"title":"ok","count":3,"enabled":false,"choice":"a","locked":2,"extra":{"x":1}}`)},
		{name: "hybrid 拒绝中文键", options: hybrid, value: json.RawMessage(`{"title":"ok","count":3,"enabled":false,"choice":"a","locked":2,"中文":1}`), wantErr: "hybrid 动态键"},
		{name: "hybrid 拒绝大写键", options: hybrid, value: json.RawMessage(`{"title":"ok","count":3,"enabled":false,"choice":"a","locked":2,"Extra":1}`), wantErr: "hybrid 动态键"},
		{name: "hybrid 拒绝连字符键", options: hybrid, value: json.RawMessage(`{"title":"ok","count":3,"enabled":false,"choice":"a","locked":2,"extra-key":1}`), wantErr: "hybrid 动态键"},
		{name: "hybrid 仍要固定字段", options: hybrid, value: json.RawMessage(`{"title":"ok","count":3,"enabled":false,"choice":"a","extra":1}`), wantErr: "缺少固定字段"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := NormalizeInput("j1", "json", tc.options, tc.value)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("normalize: %v", err)
			}
		})
	}
}

func TestNormalizeInputRadioNumeric(t *testing.T) {
	// radio 的 options 里 value 是字符串 "0"/"1"/"2"，用户可能传数字 2；两种都要认（对齐首个应用参考实现）。
	opts := json.RawMessage(`{"options":[{"label":"0","value":"0"},{"label":"2","value":"2"}]}`)
	value := json.RawMessage(`"2"`) // radio 强制字符串；数字会被拒
	if _, _, err := NormalizeInput("r", "radio", opts, value); err != nil {
		t.Fatalf("合法 radio 被拒: %v", err)
	}
	// 用 json 内嵌 radio 验证数字与字符串等价（这才是 首个应用 businessConfigRadioValue 的用武之地）。
	inner := json.RawMessage(`{"mode":"fixed","fields":[{"key":"k","label":"K","type":"radio","options":[{"label":"2","value":"2"}],"default":"2"}]}`)
	if _, _, err := NormalizeInput("j", "json", inner, json.RawMessage(`{"k":2}`)); err != nil {
		t.Fatalf("json 内嵌 radio 数字值被拒: %v", err)
	}
	if _, _, err := NormalizeInput("j", "json", inner, json.RawMessage(`{"k":9}`)); err == nil || !strings.Contains(err.Error(), "不在 options") {
		t.Fatalf("json 内嵌 radio 越界值应被拒, got %v", err)
	}
}

func TestParseStoredValue(t *testing.T) {
	// 与首个应用参考实现 parseStoredBusinessConfigValue 一致。
	v, err := ParseStoredValue("switch", "true")
	if err != nil || v != true {
		t.Fatalf("switch true -> %v %v", v, err)
	}
	if _, err := ParseStoredValue("switch", "yes"); err == nil {
		t.Fatal("switch 值非法应报错")
	}
	if _, err := ParseStoredValue("multiselect", `"a"`); err == nil || !strings.Contains(err.Error(), "数组") {
		t.Fatalf("multiselect 非数组应报错, got %v", err)
	}
	if _, err := ParseStoredValue("json", `[]`); err == nil || !strings.Contains(err.Error(), "对象") {
		t.Fatalf("json 非对象应报错, got %v", err)
	}
	v, err = ParseStoredValue("number", "3.14")
	if err != nil || v.(float64) != 3.14 {
		t.Fatalf("number 3.14 -> %v %v", v, err)
	}
	if _, err := ParseStoredValue("date", "x"); err == nil {
		t.Fatal("未知类型应报错")
	}
	if v, err := ParseStoredValue("text", "hello"); err != nil || v != "hello" {
		t.Fatalf("text 值解析: %v %v", v, err)
	}
}
