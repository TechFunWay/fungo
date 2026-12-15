package importer

import (
	"errors"
	"strconv"
	"strings"
	"testing"
)

func TestParseMapsAliasesAndNormalizes(t *testing.T) {
	rows := [][]string{
		{"姓名", "年龄", "生日", "已婚"},
		{"张三", " 30 ", "2026/12/13", "是"},
		{"李四", "1,200", "2023-03-15", "否"},
	}
	schema := Schema{Fields: []Field{
		{Key: "name", Label: "姓名", Required: true},
		{Key: "age", Label: "年龄", Aliases: []string{"年纪"}, Type: TypeInt},
		{Key: "birthday", Label: "生日", Type: TypeDate},
		{Key: "married", Label: "已婚", Type: TypeBool},
	}}
	res, err := Parse(rows, schema, Options{})
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(res.Rows) != 2 || len(res.Errors) != 0 {
		t.Fatalf("rows=%d errors=%v", len(res.Rows), res.Errors)
	}
	if res.Rows[0].Values["age"] != "30" || res.Rows[1].Values["age"] != "1200" {
		t.Fatalf("int normalization broken: %#v", res.Rows)
	}
	if res.Rows[0].Values["birthday"] != "2026-12-13" {
		t.Fatalf("date normalization broken: %q", res.Rows[0].Values["birthday"])
	}
	if res.Rows[0].Values["married"] != "true" || res.Rows[1].Values["married"] != "false" {
		t.Fatalf("bool normalization broken: %#v", res.Rows)
	}
	if res.Rows[0].Number != 2 || res.Rows[1].Number != 3 {
		t.Fatalf("row numbers should be sheet rows: %#v", res.Rows)
	}
}

func TestParseMissingRequiredHeader(t *testing.T) {
	rows := [][]string{{"姓名"}, {"张三"}}
	schema := Schema{Fields: []Field{
		{Key: "name", Label: "姓名", Required: true},
		{Key: "phone", Label: "手机号", Required: true},
	}}
	res, err := Parse(rows, schema, Options{})
	if err == nil || !strings.Contains(err.Error(), "手机号") {
		t.Fatalf("missing header error = %v", err)
	}
	if len(res.Missing) != 1 || res.Missing[0] != "手机号" {
		t.Fatalf("missing = %v", res.Missing)
	}
}

func TestParseCollectsRowErrors(t *testing.T) {
	rows := [][]string{
		{"姓名", "年龄", "生日"},
		{"", "abc", "13/40/2026"},
		{"李四", "18", "2026-12-13"},
	}
	schema := Schema{Fields: []Field{
		{Key: "name", Label: "姓名", Required: true},
		{Key: "age", Label: "年龄", Type: TypeInt},
		{Key: "birthday", Label: "生日", Type: TypeDate},
	}}
	res, err := Parse(rows, schema, Options{})
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(res.Rows) != 2 {
		t.Fatalf("rows = %d", len(res.Rows))
	}
	if len(res.Errors) != 3 {
		t.Fatalf("errors = %#v", res.Errors)
	}
	if res.Errors[0].Row != 2 || res.Errors[0].Column != "姓名" || !strings.Contains(res.Errors[0].Message, "必填") {
		t.Fatalf("first error = %#v", res.Errors[0])
	}
	if res.Errors[1].Column != "年龄" || !strings.Contains(res.Errors[1].Message, "整数") {
		t.Fatalf("age error = %#v", res.Errors[1])
	}
	if res.Errors[2].Column != "生日" || !strings.Contains(res.Errors[2].Message, "日期") {
		t.Fatalf("date error = %#v", res.Errors[2])
	}
}

func TestParseSkipsEmptyRowsAndCapsErrors(t *testing.T) {
	rows := [][]string{
		{"姓名"},
		{"张三"},
		{"", ""},
		{"李四"},
	}
	schema := Schema{Fields: []Field{
		{Key: "name", Label: "姓名", Required: true},
		{Key: "note", Label: "备注"},
	}}
	res, err := Parse(rows, schema, Options{})
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(res.Rows) != 2 {
		t.Fatalf("empty rows should be skipped: %#v", res.Rows)
	}

	bad := [][]string{
		{"姓名", "备注"},
		{"", "x"},
		{"", "x"},
		{"", "x"},
		{"", "x"},
	}
	res, err = Parse(bad, schema, Options{MaxErrors: 2})
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(res.Errors) != 3 {
		t.Fatalf("errors = %#v", res.Errors)
	}
	if !strings.Contains(res.Errors[2].Message, "已停止解析") {
		t.Fatalf("last error should be the truncation marker: %#v", res.Errors[2])
	}
}

func TestParseDateSerialAndCustomValidate(t *testing.T) {
	rows := [][]string{
		{"生日", "手机号"},
		{"45000", "13800000000"},
		{"2026年1月2日", "123"},
	}
	schema := Schema{Fields: []Field{
		{Key: "birthday", Label: "生日", Type: TypeDate},
		{Key: "phone", Label: "手机号", Required: true, Validate: func(s string) error {
			if len(s) != 11 {
				return errors.New("手机号应为 11 位")
			}
			return nil
		}},
	}}
	res, err := Parse(rows, schema, Options{})
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if res.Rows[0].Values["birthday"] != "2023-03-15" {
		t.Fatalf("serial date = %q", res.Rows[0].Values["birthday"])
	}
	if res.Rows[1].Values["birthday"] != "2026-01-02" {
		t.Fatalf("chinese date = %q", res.Rows[1].Values["birthday"])
	}
	if len(res.Errors) != 1 || res.Errors[0].Column != "手机号" {
		t.Fatalf("custom validate errors = %#v", res.Errors)
	}
}

// Field.Validate 的语义是「类型校验之后执行」：int/float/bool/date 也必须调用，
// 且拿到的是类型规范化后的值。
func TestParseCustomValidateRunsForAllTypes(t *testing.T) {
	rows := [][]string{
		{"年龄", "已婚", "生日", "金额"},
		{"1,200", "是", "2026年1月2日", "12.5"},
		{"50", "否", "2026-01-03", "3"},
	}
	schema := Schema{Fields: []Field{
		{Key: "age", Label: "年龄", Type: TypeInt, Validate: func(s string) error {
			if s != "50" {
				return errors.New("年龄只能是 50")
			}
			return nil
		}},
		{Key: "married", Label: "已婚", Type: TypeBool, Validate: func(s string) error {
			if s != "true" {
				return errors.New("必须是 true")
			}
			return nil
		}},
		{Key: "birthday", Label: "生日", Type: TypeDate, Validate: func(s string) error {
			if s != "2026-01-02" {
				return errors.New("生日只能是 2026-01-02")
			}
			return nil
		}},
		{Key: "amount", Label: "金额", Type: TypeFloat, Validate: func(s string) error {
			if s != "12.5" {
				return errors.New("金额只能是 12.5")
			}
			return nil
		}},
	}}
	res, err := Parse(rows, schema, Options{})
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(res.Errors) != 4 {
		t.Fatalf("errors = %#v", res.Errors)
	}
	want := map[string]bool{"2:年龄": true, "3:已婚": true, "3:生日": true, "3:金额": true}
	for _, e := range res.Errors {
		key := strconv.Itoa(e.Row) + ":" + e.Column
		if !want[key] {
			t.Fatalf("意外错误: %#v", e)
		}
		delete(want, key)
	}
	if len(want) != 0 {
		t.Fatalf("缺少这些字段的错误: %v", want)
	}
}
