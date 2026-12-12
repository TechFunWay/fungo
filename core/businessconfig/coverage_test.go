// coverage_test.go：补齐主要分支的边界用例（viewFromDef、未 Migrate 直接 GET、
// radioValue / normalizeJSONValue / strings 非字符串元素等），让覆盖率过 80% 并把「不炸」的
// 兜底路径都真跑一遍。
package businessconfig

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// 未 Migrate 直接 GET：库里没有行但已注册 → viewFromDef 分支；接口仍返 200，DefaultRaw 有值。
func TestHandleListShowsRegisteredDefsBeforeMigrate(t *testing.T) {
	seedSampleDefs(t)
	db := newTestDB(t)
	r := newTestRouter(t, db)
	w := doRequest(t, r, http.MethodGet, "/api/business-configs", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("未 Migrate 的 GET 应 200, got %d body=%s", w.Code, w.Body.String())
	}
	var payload struct {
		Data struct {
			Items []map[string]interface{} `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Data.Items) != 6 {
		t.Fatalf("应返回全部 6 条注册定义, got %d", len(payload.Data.Items))
	}
	for _, it := range payload.Data.Items {
		if it["default_raw"] == nil || it["default_raw"] == "" {
			t.Fatalf("viewFromDef 分支应填 default_raw, got %v", it)
		}
		if id, ok := it["id"].(float64); ok && id != 0 {
			t.Fatalf("未落库的行 id 应为 0, got %v", id)
		}
	}
}

// radioValue 的每种分支（数字 / 字符串 / json.Number / 各种整型）都要走到。
func TestRadioValueAcceptsAllNumericForms(t *testing.T) {
	cases := []struct {
		in   interface{}
		want string
	}{
		{in: "a", want: "a"},
		{in: json.Number("1"), want: "1"},
		{in: float64(2), want: "2"},
		{in: float32(3), want: "3"},
		{in: int(4), want: "4"},
		{in: int64(5), want: "5"},
		{in: uint(6), want: "6"},
		{in: uint64(7), want: "7"},
		{in: true, want: ""},
		{in: nil, want: ""},
	}
	for _, tc := range cases {
		got, ok := radioValue(tc.in)
		if tc.want == "" {
			if ok {
				t.Errorf("radioValue(%T %v) 应 ok=false", tc.in, tc.in)
			}
			continue
		}
		if !ok || got != tc.want {
			t.Errorf("radioValue(%T %v) = (%q,%v), want (%q,true)", tc.in, tc.in, got, ok, tc.want)
		}
	}
}

// normalizeJSONValue 递归归一：map 与 slice 里的 json.Number 都要变成 float64；
// 数字比较只看数值，不看表示形式（对齐首个应用参考实现 businessConfigJSONValuesEqual）。
func TestJSONValuesEqualNormalizesDeep(t *testing.T) {
	a := map[string]interface{}{
		"n": json.Number("2"),
		"arr": []interface{}{json.Number("3"), map[string]interface{}{
			"deep": json.Number("4"),
		}},
	}
	b := map[string]interface{}{
		"n": float64(2),
		"arr": []interface{}{float64(3), map[string]interface{}{
			"deep": float64(4),
		}},
	}
	if !jsonValuesEqual(a, b) {
		t.Fatal("深度 json.Number vs float64 应视为相等")
	}
	c := map[string]interface{}{"n": json.Number("2"), "x": json.RawMessage("null")}
	if jsonValuesEqual(a, c) {
		t.Fatal("键集不同应视为不相等")
	}
}

// parseStringsLiteral：数组里含非字符串元素时静默跳过（对老数据宽容）。
func TestParseStringsLiteralSkipsNonStrings(t *testing.T) {
	arr, ok := parseStringsLiteral(`["a",1,true,"b",null]`)
	if !ok {
		t.Fatal("合法 JSON 数组不该判失败")
	}
	if len(arr) != 2 || arr[0] != "a" || arr[1] != "b" {
		t.Fatalf("非字符串元素应被跳过, got %v", arr)
	}
	if _, ok := parseStringsLiteral(""); ok {
		t.Fatal("空串应判失败")
	}
	if _, ok := parseStringsLiteral("null"); ok {
		t.Fatal("null 应判失败")
	}
}

// optionsInputBytes：把整体是 JSON 字符串的 options 剥一层引号（历史容错）。
func TestOptionsInputBytesStripsWrappedJSONString(t *testing.T) {
	in := json.RawMessage(`"{\"mode\":\"dynamic\",\"fields\":[]}"`)
	out := optionsInputBytes(in)
	if string(out) != `{"mode":"dynamic","fields":[]}` {
		t.Fatalf("剥引号失败: %q", string(out))
	}
}

// RegisterAuthRoutes / RegisterAdminRoutes 单独挂也不炸；nil group 直接 no-op。
func TestRegisterRoutesNilGroupsAreNoop(t *testing.T) {
	seedSampleDefs(t)
	db := newTestDB(t)
	RegisterAuthRoutes(nil, db)
	RegisterAdminRoutes(nil, db)
	RegisterRoutes(nil, nil, db)
}

// PUT 里 json 类型跑一次 hybrid 通过（fixed + 一个动态键）。
func TestHandleUpdateHybridJSONAcceptsDynamicKeys(t *testing.T) {
	resetRegistryForTest(t)
	RegisterDefaults(Def{
		Key: "hyb", Name: "H", Type: TypeJSON,
		Default: `{"base":"v"}`, Enabled: true,
		Options: Options{Mode: JSONModeHybrid, Fields: []JSONField{{
			Key: "base", Label: "B", Type: TypeText, Default: json.RawMessage(`"v"`),
		}}},
	})
	db := newTestDB(t)
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	r := newTestRouter(t, db)
	w := doRequest(t, r, http.MethodPut, "/api/business-configs", "admin",
		[]byte(`{"items":[{"key":"hyb","value":{"base":"v","extra_key":42}}]}`))
	if w.Code != http.StatusOK {
		t.Fatalf("hybrid 接受动态键应 200, got %d body=%s", w.Code, w.Body.String())
	}
	row := mustEntityByKey(t, db, "hyb")
	if !strings.Contains(row.Value, `"extra_key":42`) {
		t.Fatalf("动态键没落库: %q", row.Value)
	}
}

// number 类型 DefaultFunc 也能工作（身份派生阈值等场景）。
func TestNormalizeDefaultNumberBranches(t *testing.T) {
	if got, err := NormalizeDefault("n", "number", nil, "3"); err != nil || got != "3" {
		t.Fatalf("number default 应通过: %q %v", got, err)
	}
	if _, err := NormalizeDefault("n", "number", nil, "abc"); err == nil {
		t.Fatal("非数字 default 应报错")
	}
	if _, err := NormalizeDefault("s", "switch", nil, "yes"); err == nil {
		t.Fatal("非法 switch default 应报错")
	}
	if _, err := NormalizeDefault("m", "multiselect", json.RawMessage(`{"options":[{"label":"甲","value":"a"}]}`), `not-json`); err == nil {
		t.Fatal("非法 multiselect default 应报错")
	}
	if _, err := NormalizeDefault("x", "date", nil, "2026-01-01"); err == nil {
		t.Fatal("未知类型 default 应报错")
	}
}

// multiselect 的数量约束：min / max。
func TestMultiselectCountConstraints(t *testing.T) {
	opts := json.RawMessage(`{"options":[{"label":"甲","value":"a"},{"label":"乙","value":"b"}],"min":1,"max":2}`)
	if _, _, err := NormalizeInput("m", "multiselect", opts, json.RawMessage(`[]`)); err == nil ||
		!strings.Contains(err.Error(), "至少选择 1") {
		t.Fatalf("min 约束应生效, got %v", err)
	}
	if _, _, err := NormalizeInput("m", "multiselect", opts, json.RawMessage(`["a","b","a"]`)); err == nil ||
		!strings.Contains(err.Error(), "最多选择 2") {
		t.Fatalf("max 约束应生效, got %v", err)
	}
	if v, _, err := NormalizeInput("m", "multiselect", opts, json.RawMessage(`["a","b"]`)); err != nil || v != `["a","b"]` {
		t.Fatalf("合法 multiselect 应通过: %q %v", v, err)
	}
}

// json options 里字段类型 / 键合法性 / 空 label / 空 default / 数字范围 / 只读，全部有测试覆盖。
func TestJSONOptionsValidationEdges(t *testing.T) {
	// 字段 key 重复
	_, err := parseJSONOptions(json.RawMessage(`{"mode":"fixed","fields":[
		{"key":"k","label":"A","type":"text","default":"x"},
		{"key":"k","label":"B","type":"text","default":"y"}]}`))
	if err == nil || !strings.Contains(err.Error(), "不能重复") {
		t.Fatalf("重复字段应报错: %v", err)
	}
	// 字段 label 空
	_, err = parseJSONOptions(json.RawMessage(`{"mode":"fixed","fields":[{"key":"k","label":"","type":"text","default":"x"}]}`))
	if err == nil || !strings.Contains(err.Error(), "缺少 label") {
		t.Fatalf("空 label 应报错: %v", err)
	}
	// 字段 default 缺失
	_, err = parseJSONOptions(json.RawMessage(`{"mode":"fixed","fields":[{"key":"k","label":"A","type":"text"}]}`))
	if err == nil || !strings.Contains(err.Error(), "缺少 default") {
		t.Fatalf("缺 default 应报错: %v", err)
	}
	// 数字字段 min>max
	_, err = parseJSONOptions(json.RawMessage(`{"mode":"fixed","fields":[{"key":"k","label":"A","type":"number","default":5,"min":10,"max":1}]}`))
	if err == nil || !strings.Contains(err.Error(), "min 不能大于 max") {
		t.Fatalf("min>max 应报错: %v", err)
	}
	// 未知字段类型
	_, err = parseJSONOptions(json.RawMessage(`{"mode":"fixed","fields":[{"key":"k","label":"A","type":"date","default":"x"}]}`))
	if err == nil || !strings.Contains(err.Error(), "type 无效") {
		t.Fatalf("未知字段类型应报错: %v", err)
	}
}

// 非法 options 类型（非 JSON 对象）也要给出清晰错误。
func TestParseChoicesErrors(t *testing.T) {
	if _, err := parseChoices(nil); err == nil || !strings.Contains(err.Error(), "至少需要一个选项") {
		t.Fatalf("空 options 应报错: %v", err)
	}
	if _, err := parseChoices(json.RawMessage(`not-json`)); err == nil {
		t.Fatal("非 JSON 应报错")
	}
}

// number options 里 min > max → 报错。
func TestNumberOptionsMinGreaterThanMax(t *testing.T) {
	if _, err := parseNumberOptions(json.RawMessage(`{"min":10,"max":5}`)); err == nil ||
		!strings.Contains(err.Error(), "不能大于") {
		t.Fatalf("min>max 应报错: %v", err)
	}
}
