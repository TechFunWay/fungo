// Package importer 是表格导入的纯逻辑层：把「表头行 + 数据行」按 Schema
// 映射成业务字段，做必填/类型/自定义校验，逐行返回可直接展示的错误。
//
// 它不依赖任何第三方库，也不碰数据库：XLSX/CSV 由调用方读成 [][]string
// （XLSX 见 core/xlsx），业务落库由应用自己完成。这样同一套表头映射与校验
// 可以同时服务 Excel、CSV 与手工录入。
package importer

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// FieldType 是字段的校验类型。
type FieldType string

const (
	TypeString FieldType = "string"
	TypeInt    FieldType = "int"
	TypeFloat  FieldType = "float"
	TypeBool   FieldType = "bool"
	TypeDate   FieldType = "date"
)

// Field 是一列的业务定义。
type Field struct {
	// Key 是业务字段名（应用内使用）。
	Key string
	// Label 是表头显示名，也是默认匹配名。
	Label string
	// Aliases 是额外可接受的表头名（旧模板、简称）。
	Aliases []string
	// Required 表示该列必须有值。
	Required bool
	// Type 决定内置校验；留空按 string。
	Type FieldType
	// Validate 是额外校验（在类型校验之后执行），返回的中文文案直接给用户。
	Validate func(string) error
}

// Schema 是一张表的列定义。
type Schema struct {
	Fields []Field
	// AllowExtra 为真时忽略表头里的未知列；为假也不报错，未知列一律忽略。
	// 保留字段是为了后续「严格模式」扩展，当前行为与 true 一致。
	AllowExtra bool
}

// Options 控制解析行为。
type Options struct {
	// HeaderRow 是表头所在行号（1 起，默认 1）。
	HeaderRow int
	// MaxErrors 是收集多少条错误后停止（默认 50）。
	MaxErrors int
	// KeepEmptyRows 为真时保留全空行（默认跳过）。
	KeepEmptyRows bool
}

// Row 是一行解析结果。Number 是表格里的真实行号（1 起，含表头）。
type Row struct {
	Number int
	Values map[string]string
}

// RowError 是一条可定位到行列的错误。
type RowError struct {
	Row     int
	Column  string
	Value   string
	Message string
}

func (e RowError) Error() string {
	if e.Column == "" {
		return fmt.Sprintf("第 %d 行：%s", e.Row, e.Message)
	}
	return fmt.Sprintf("第 %d 行「%s」：%s", e.Row, e.Column, e.Message)
}

// Result 是一次解析的完整结果。
type Result struct {
	// Fields 是按表头顺序命中的字段（未命中的可选字段不出现）。
	Fields []Field
	Rows   []Row
	Errors []RowError
	// Missing 是缺失的必填表头。
	Missing []string
}

// Parse 解析 rows（第一行是表头）。缺必填列时返回 Result 与一个汇总错误；
// 数据行错误收集在 Result.Errors 里，不中断解析（除非超过 MaxErrors）。
func Parse(rows [][]string, schema Schema, opts Options) (*Result, error) {
	if opts.HeaderRow <= 0 {
		opts.HeaderRow = 1
	}
	if opts.MaxErrors <= 0 {
		opts.MaxErrors = 50
	}
	result := &Result{}
	if len(schema.Fields) == 0 {
		return result, fmt.Errorf("导入模板未定义任何字段")
	}
	headerIndex := opts.HeaderRow - 1
	if headerIndex >= len(rows) {
		return result, fmt.Errorf("第 %d 行没有表头", opts.HeaderRow)
	}
	header := normalizeHeader(rows[headerIndex])
	if len(header) == 0 {
		return result, fmt.Errorf("第 %d 行表头为空", opts.HeaderRow)
	}

	columnOf, matched := mapHeader(header, schema)
	result.Fields = matched
	for _, f := range schema.Fields {
		if f.Required && columnOf[f.Key] < 0 {
			result.Missing = append(result.Missing, labelOf(f))
		}
	}
	if len(result.Missing) > 0 {
		return result, fmt.Errorf("缺少必填列：%s", strings.Join(result.Missing, "、"))
	}

	// 表头名 → 列号的反查，用于错误定位。
	labelByKey := make(map[string]string, len(matched))
	for _, f := range matched {
		labelByKey[f.Key] = labelOf(f)
	}

	for idx := headerIndex + 1; idx < len(rows); idx++ {
		raw := rows[idx]
		values := make(map[string]string, len(matched))
		empty := true
		for _, f := range matched {
			col := columnOf[f.Key]
			cell := ""
			if col >= 0 && col < len(raw) {
				cell = strings.TrimSpace(raw[col])
			}
			if cell != "" {
				empty = false
			}
			values[f.Key] = cell
		}
		if empty && !opts.KeepEmptyRows {
			continue
		}
		rowNumber := idx + 1
		row := Row{Number: rowNumber, Values: values}
		for _, f := range matched {
			value := values[f.Key]
			if value == "" {
				if f.Required {
					result.Errors = append(result.Errors, RowError{
						Row: rowNumber, Column: labelByKey[f.Key], Message: "必填项不能为空",
					})
				}
				continue
			}
			normalized, err := normalizeValue(f, value)
			if err != nil {
				result.Errors = append(result.Errors, RowError{
					Row: rowNumber, Column: labelByKey[f.Key], Value: value, Message: err.Error(),
				})
				continue
			}
			values[f.Key] = normalized
		}
		result.Rows = append(result.Rows, row)
		if len(result.Errors) >= opts.MaxErrors {
			result.Errors = append(result.Errors, RowError{
				Row: rowNumber, Message: fmt.Sprintf("错误超过 %d 条，已停止解析", opts.MaxErrors),
			})
			break
		}
	}
	return result, nil
}

// normalizeHeader 去掉 BOM、全角空格与首尾空白。
func normalizeHeader(row []string) []string {
	out := make([]string, 0, len(row))
	for _, cell := range row {
		out = append(out, normalizeLabel(cell))
	}
	return out
}

func normalizeLabel(s string) string {
	s = strings.TrimPrefix(s, "\ufeff")
	s = strings.ReplaceAll(s, "\u3000", " ")
	return strings.TrimSpace(s)
}

// mapHeader 返回 key→列号（未命中为 -1）与按表头顺序命中的字段。
func mapHeader(header []string, schema Schema) (map[string]int, []Field) {
	columnOf := make(map[string]int, len(schema.Fields))
	for _, f := range schema.Fields {
		columnOf[f.Key] = -1
	}
	fieldByLabel := make(map[string]Field, len(schema.Fields)*2)
	for _, f := range schema.Fields {
		for _, name := range append([]string{f.Label}, f.Aliases...) {
			name = normalizeLabel(name)
			if name == "" {
				continue
			}
			if _, exists := fieldByLabel[name]; !exists {
				fieldByLabel[name] = f
			}
		}
	}
	matched := make([]Field, 0, len(schema.Fields))
	seen := make(map[string]bool, len(schema.Fields))
	for idx, cell := range header {
		f, ok := fieldByLabel[cell]
		if !ok {
			continue
		}
		if seen[f.Key] {
			continue // 同名列只认第一次出现
		}
		seen[f.Key] = true
		columnOf[f.Key] = idx
		matched = append(matched, f)
	}
	return columnOf, matched
}

func labelOf(f Field) string {
	if strings.TrimSpace(f.Label) != "" {
		return f.Label
	}
	return f.Key
}

// normalizeValue 执行内置类型校验并返回规范化后的值。
func normalizeValue(f Field, value string) (string, error) {
	var normalized string
	switch f.Type {
	case "", TypeString:
		normalized = value

	case TypeInt:
		normalized = strings.ReplaceAll(value, ",", "")
		if _, err := strconv.ParseInt(normalized, 10, 64); err != nil {
			return value, fmt.Errorf("应为整数")
		}

	case TypeFloat:
		normalized = strings.ReplaceAll(value, ",", "")
		if _, err := strconv.ParseFloat(normalized, 64); err != nil {
			return value, fmt.Errorf("应为数字")
		}

	case TypeBool:
		switch strings.ToLower(value) {
		case "true", "1", "是", "yes", "y":
			normalized = "true"
		case "false", "0", "否", "no", "n":
			normalized = "false"
		default:
			return value, fmt.Errorf("应为是/否（true/false、1/0）")
		}

	case TypeDate:
		date, err := normalizeDate(value)
		if err != nil {
			return value, err
		}
		normalized = date

	default:
		return value, fmt.Errorf("未知字段类型：%s", f.Type)
	}
	if f.Validate != nil {
		if err := f.Validate(normalized); err != nil {
			return value, err
		}
	}
	return normalized, nil
}

// normalizeDate 接受常见日期写法与 Excel 序列号（1899-12-30 起）。
func normalizeDate(value string) (string, error) {
	layouts := []string{"2006-01-02", "2006/1/2", "2006/01/02", "2006-1-2", "2006.1.2", "2006年1月2日"}
	for _, layout := range layouts {
		if t, err := time.ParseInLocation(layout, value, time.Local); err == nil {
			return t.Format("2006-01-02"), nil
		}
	}
	if serial, err := strconv.Atoi(strings.TrimSpace(value)); err == nil && serial > 0 && serial < 2958466 {
		// Excel 序列号：1899-12-30 为第 0 天（兼容 1900 闰年 bug 的通行算法）。
		base := time.Date(1899, 12, 30, 0, 0, 0, 0, time.Local)
		return base.AddDate(0, 0, serial).Format("2006-01-02"), nil
	}
	return value, fmt.Errorf("日期应为 YYYY-MM-DD")
}
