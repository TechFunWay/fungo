// normalize.go：值与 options 的合法性校验 + 规范化，与首个应用参考实现语义一致。
//
// 两个入口：
//   - NormalizeInput   —— 处理 HTTP PUT 提交的 JSON 值（数字 / 布尔 / 字符串 / 数组 / 对象）；
//   - NormalizeDefault —— 处理 Go 侧注册时写的字符串默认值（"true"、"5"、"a"、`["a"]`、`{"x":1}`）。
//
// 两个入口写进库的形态一致：都是「存进 Entity.Value 的规范字符串」，读取端只有一套解析。
package businessconfig

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"reflect"
	"strconv"
	"strings"
)

// NormalizeInput 把「HTTP 提交的 (key, type, options, value-json)」校验并规范化，
// 返回 (规范后的 value 字符串, 规范后的 options 字符串, 错误)。
//
// 错误消息一律中文并带字段/类型名，管理页拿 message 直接展示即可。
// value 必须是合法 JSON 字面量（数字 / 布尔 / 字符串 / 数组 / 对象），空 body 拒绝。
func NormalizeInput(key string, typ string, optionsRaw json.RawMessage, valueRaw json.RawMessage) (string, string, error) {
	k := strings.TrimSpace(key)
	if err := ValidateKey(k); err != nil {
		return "", "", err
	}
	typeVal := Type(strings.TrimSpace(typ))
	if !isValidType(typeVal) {
		return "", "", fmt.Errorf("不支持的业务配置类型 %q", typ)
	}
	optsInput := optionsInputBytes(optionsRaw)
	if len(optsInput) > MaxJSONBytes {
		return "", "", fmt.Errorf("options 大小不能超过 %d 字节", MaxJSONBytes)
	}
	if len(valueRaw) == 0 {
		return "", "", fmt.Errorf("value 不能为空")
	}
	options := ""
	if len(optsInput) > 0 {
		canonical, err := compactJSON(optsInput)
		if err != nil {
			return "", "", fmt.Errorf("options 不是有效 JSON: %w", err)
		}
		options = canonical
	}
	switch typeVal {
	case TypeText:
		var value string
		if err := json.Unmarshal(valueRaw, &value); err != nil {
			return "", "", fmt.Errorf("text 值必须是字符串")
		}
		if len(value) > MaxTextBytes {
			return "", "", fmt.Errorf("文本值大小不能超过 %d 字节", MaxTextBytes)
		}
		return value, options, nil
	case TypeSwitch:
		var value bool
		if err := json.Unmarshal(valueRaw, &value); err != nil {
			return "", "", fmt.Errorf("switch 值必须是布尔值")
		}
		return strconv.FormatBool(value), options, nil
	case TypeNumber:
		numOpts, err := parseNumberOptions(optsInput)
		if err != nil {
			return "", "", err
		}
		numStr, err := decodeJSONNumber(valueRaw)
		if err != nil {
			return "", "", err
		}
		if err := validateNumberLiteral(numStr, numOpts); err != nil {
			return "", "", err
		}
		return numStr, options, nil
	case TypeRadio:
		choices, err := parseChoices(optsInput)
		if err != nil {
			return "", "", err
		}
		var value string
		if err := json.Unmarshal(valueRaw, &value); err != nil {
			return "", "", fmt.Errorf("radio 值必须是字符串")
		}
		if !containsValue(choices, value) {
			return "", "", fmt.Errorf("radio 值不在 options 中")
		}
		return value, options, nil
	case TypeMultiselect:
		choices, err := parseChoices(optsInput)
		if err != nil {
			return "", "", err
		}
		msOpts, err := parseMultiselectOptions(optsInput)
		if err != nil {
			return "", "", err
		}
		var value []interface{}
		if err := decodeJSON(valueRaw, &value); err != nil || value == nil {
			return "", "", fmt.Errorf("multiselect 值必须是数组")
		}
		for _, item := range value {
			text, ok := item.(string)
			if !ok || !containsValue(choices, text) {
				return "", "", fmt.Errorf("multiselect 包含不在 options 中的值")
			}
		}
		if msOpts.Min != nil && float64(len(value)) < *msOpts.Min {
			return "", "", fmt.Errorf("multiselect 至少选择 %d 项", int(*msOpts.Min))
		}
		if msOpts.Max != nil && float64(len(value)) > *msOpts.Max {
			return "", "", fmt.Errorf("multiselect 最多选择 %d 项", int(*msOpts.Max))
		}
		canonical, err := marshalJSON(value)
		if err != nil {
			return "", "", err
		}
		if len(canonical) > MaxJSONBytes {
			return "", "", fmt.Errorf("JSON 值大小不能超过 %d 字节", MaxJSONBytes)
		}
		return canonical, options, nil
	case TypeJSON:
		if len(valueRaw) > MaxJSONBytes {
			return "", "", fmt.Errorf("JSON 值大小不能超过 %d 字节", MaxJSONBytes)
		}
		jsOpts, err := parseJSONOptions(optsInput)
		if err != nil {
			return "", "", err
		}
		var value interface{}
		if err := decodeJSON(valueRaw, &value); err != nil {
			return "", "", fmt.Errorf("json 值必须是有效 JSON 对象: %w", err)
		}
		object, ok := value.(map[string]interface{})
		if !ok {
			return "", "", fmt.Errorf("json 值必须是对象")
		}
		if err := validateJSONValue(object, jsOpts); err != nil {
			return "", "", err
		}
		canonical, err := marshalJSON(object)
		if err != nil {
			return "", "", err
		}
		if len(canonical) > MaxJSONBytes {
			return "", "", fmt.Errorf("JSON 值大小不能超过 %d 字节", MaxJSONBytes)
		}
		return canonical, options, nil
	}
	return "", "", fmt.Errorf("不支持的业务配置类型 %q", typ)
}

// NormalizeDefault 把「Go 侧注册的字符串默认值」转成落库规范形态。
// 与 NormalizeInput 的区别：Default 值天然是「存储字符串形态」而非 JSON 字面量：
//   - text:      "hello"        → "hello"
//   - switch:    "true"/"false" → 原样
//   - number:    "5"/"3.14"    → 原样（会走一遍 number 范围校验）
//   - radio:     "a"            → "a"（会走一遍候选项校验）
//   - multiselect: `["a","b"]`   → JSON 紧凑（会走候选项与数量校验）
//   - json:        `{"k":v}`     → JSON 紧凑（会走 mode/fields 校验）
//
// Migrate 补种与 HTTP 更新都通过本件规范到同一个存储形态，读取端只有一套解析。
func NormalizeDefault(key, typ string, optionsRaw json.RawMessage, defaultStr string) (string, error) {
	var wrapped json.RawMessage
	switch Type(typ) {
	case TypeText, TypeRadio:
		b, err := json.Marshal(defaultStr)
		if err != nil {
			return "", err
		}
		wrapped = b
	case TypeSwitch:
		switch strings.TrimSpace(defaultStr) {
		case "true":
			wrapped = json.RawMessage("true")
		case "false":
			wrapped = json.RawMessage("false")
		default:
			return "", fmt.Errorf("switch 默认值必须是 \"true\" 或 \"false\", got %q", defaultStr)
		}
	case TypeNumber:
		trimmed := strings.TrimSpace(defaultStr)
		if !isJSONNumberLiteral(trimmed) {
			return "", fmt.Errorf("number 默认值必须是合法数字, got %q", defaultStr)
		}
		wrapped = json.RawMessage(trimmed)
	case TypeMultiselect, TypeJSON:
		trimmed := strings.TrimSpace(defaultStr)
		if !json.Valid([]byte(trimmed)) {
			return "", fmt.Errorf("%s 默认值必须是合法 JSON, got %q", typ, defaultStr)
		}
		wrapped = json.RawMessage(trimmed)
	default:
		return "", fmt.Errorf("不支持的业务配置类型 %q", typ)
	}
	canonical, _, err := NormalizeInput(key, typ, optionsRaw, wrapped)
	return canonical, err
}

// isValidType 判断业务配置类型字符串是否在本件支持范围内。
func isValidType(t Type) bool {
	switch t {
	case TypeText, TypeSwitch, TypeNumber, TypeRadio, TypeMultiselect, TypeJSON:
		return true
	}
	return false
}

// optionsInputBytes 处理调用方把 options 传成 JSON 字符串（如 "\"{...}\""）的历史写法：
// 若最外层是带引号字符串，先剥一层引号再返回。首个应用里就是这么容错的，保留。
func optionsInputBytes(raw json.RawMessage) []byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err == nil {
			return []byte(text)
		}
	}
	return trimmed
}

// parseChoices 从 options 里抽出候选项（radio / multiselect 用）。
func parseChoices(raw []byte) ([]Option, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, fmt.Errorf("options 至少需要一个选项")
	}
	var payload Options
	if err := decodeJSON(raw, &payload); err != nil {
		return nil, fmt.Errorf("options 必须是有效 JSON 对象: %w", err)
	}
	return validateChoices(payload.Options)
}

// parseNumberOptions / parseMultiselectOptions：允许 raw 为空，返回零值 Options。
func parseNumberOptions(raw []byte) (Options, error) {
	var o Options
	if len(bytes.TrimSpace(raw)) == 0 {
		return o, nil
	}
	if err := decodeJSON(raw, &o); err != nil {
		return o, fmt.Errorf("number options 不是有效 JSON 对象: %w", err)
	}
	if o.Min != nil && o.Max != nil && *o.Min > *o.Max {
		return o, fmt.Errorf("number options.min 不能大于 options.max")
	}
	return o, nil
}

func parseMultiselectOptions(raw []byte) (Options, error) {
	var o Options
	if len(bytes.TrimSpace(raw)) == 0 {
		return o, nil
	}
	if err := decodeJSON(raw, &o); err != nil {
		return o, fmt.Errorf("multiselect options 不是有效 JSON 对象: %w", err)
	}
	return o, nil
}

// decodeJSONNumber 从 raw 提取一个 JSON 数字的字面量字符串（不解析成 float64，避免精度丢失）。
// 使用 Token() 而非 Decode(&json.Number)——后者会把 JSON 字符串也吃进去（json.Number 底层是 string）。
func decodeJSONNumber(raw []byte) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return "", fmt.Errorf("number 值必须是数字")
	}
	n, ok := tok.(json.Number)
	if !ok {
		return "", fmt.Errorf("number 值必须是数字")
	}
	var extra interface{}
	if err := dec.Decode(&extra); err != io.EOF {
		return "", fmt.Errorf("number 值只能包含一个 JSON 数字")
	}
	return n.String(), nil
}

// validateNumberLiteral 校验一个数字字面量字符串是否符合 Options 的 min/max/precision 约束。
func validateNumberLiteral(lit string, opts Options) error {
	f, err := strconv.ParseFloat(lit, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return fmt.Errorf("number 值必须是有限数字")
	}
	if opts.Min != nil && f < *opts.Min {
		return fmt.Errorf("number 值不能小于 %s", strconv.FormatFloat(*opts.Min, 'f', -1, 64))
	}
	if opts.Max != nil && f > *opts.Max {
		return fmt.Errorf("number 值不能大于 %s", strconv.FormatFloat(*opts.Max, 'f', -1, 64))
	}
	if opts.Precision != nil {
		if *opts.Precision < 0 || *opts.Precision > 12 {
			return fmt.Errorf("number 精度只支持 0–12 位小数")
		}
		if decimalPlacesExceed(lit, *opts.Precision) {
			if *opts.Precision == 0 {
				return fmt.Errorf("number 值必须是整数")
			}
			return fmt.Errorf("number 值小数位不能超过 %d 位", *opts.Precision)
		}
	}
	return nil
}

// decimalPlacesExceed 按十进制字面量判断小数位数是否超过 precision。
// 不用浮点乘 10^precision 取整：0.29*100、1.15*100 等在 float64 下会略小于整数，
// 把合法小数误判为超精度。这里解析数字字面量的整数/小数/指数部分，并去掉
// 末尾无意义的 0（例如 1.50 在 precision=1 下合法），全程只用字符串与整数运算。
func decimalPlacesExceed(lit string, precision int) bool {
	s := strings.TrimSpace(lit)
	if s == "" {
		return false
	}
	if s[0] == '+' || s[0] == '-' {
		s = s[1:]
	}
	exp := 0
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		if v, err := strconv.Atoi(s[i+1:]); err == nil {
			exp = v
		}
		s = s[:i]
	}
	intPart, fracPart := s, ""
	if i := strings.IndexByte(s, '.'); i >= 0 {
		intPart, fracPart = s[:i], s[i+1:]
	}
	digits := strings.TrimLeft(intPart+fracPart, "0")
	if digits == "" {
		return false
	}
	scale := len(fracPart) - exp
	for len(digits) > 0 && digits[len(digits)-1] == '0' {
		digits = digits[:len(digits)-1]
		scale--
	}
	if scale <= 0 {
		return false
	}
	return scale > precision
}

// isJSONNumberLiteral 用 json.Number 走一遍 ParseFloat 判是否合法数字字面量。
func isJSONNumberLiteral(s string) bool {
	if s == "" {
		return false
	}
	f, err := strconv.ParseFloat(s, 64)
	return err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
}

// validateChoices 候选项非空、label/value 非空、value 不重复。
func validateChoices(choices []Option) ([]Option, error) {
	if len(choices) == 0 {
		return nil, fmt.Errorf("options 至少需要一个选项")
	}
	seen := make(map[string]bool, len(choices))
	for _, c := range choices {
		if strings.TrimSpace(c.Label) == "" || c.Value == "" {
			return nil, fmt.Errorf("options 选项的 label/value 不能为空")
		}
		if seen[c.Value] {
			return nil, fmt.Errorf("options 选项 value 不能重复")
		}
		seen[c.Value] = true
	}
	return choices, nil
}

// containsValue 判断候选项里是否含给定 value。
func containsValue(choices []Option, value string) bool {
	for _, c := range choices {
		if c.Value == value {
			return true
		}
	}
	return false
}

// parseJSONOptions 校验 json 类型配置的 options（mode 与 fields）；
// 语义与首个应用参考实现 parseBusinessConfigJSONOptions 一致。
func parseJSONOptions(raw []byte) (*Options, error) {
	var opts Options
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, fmt.Errorf("json 配置必须提供 options（mode 与 fields）")
	}
	if err := decodeJSON(raw, &opts); err != nil {
		return nil, fmt.Errorf("json options 必须是有效 JSON 对象: %w", err)
	}
	switch opts.Mode {
	case JSONModeFixed, JSONModeDynamic, JSONModeHybrid:
	default:
		return nil, fmt.Errorf("json options.mode 必须为 fixed/dynamic/hybrid")
	}
	if opts.Mode != JSONModeDynamic && len(opts.Fields) == 0 {
		return nil, fmt.Errorf("json options.fields 至少需要一个字段")
	}
	seen := make(map[string]bool, len(opts.Fields))
	for i := range opts.Fields {
		f := &opts.Fields[i]
		f.Key = strings.TrimSpace(f.Key)
		if err := ValidateKey(f.Key); err != nil {
			return nil, fmt.Errorf("json 字段 key 无效: %w", err)
		}
		if seen[f.Key] {
			return nil, fmt.Errorf("json 字段 key 不能重复: %s", f.Key)
		}
		seen[f.Key] = true
		if strings.TrimSpace(f.Label) == "" {
			return nil, fmt.Errorf("json 字段 %s 缺少 label", f.Key)
		}
		switch f.Type {
		case TypeText, TypeNumber, TypeSwitch, TypeRadio:
		default:
			return nil, fmt.Errorf("json 字段 %s 的 type 无效", f.Key)
		}
		if len(f.Default) == 0 {
			return nil, fmt.Errorf("json 字段 %s 缺少 default", f.Key)
		}
		if f.Type == TypeRadio {
			choices, err := validateChoices(f.Options)
			if err != nil {
				return nil, fmt.Errorf("json 字段 %s 的 options 无效: %w", f.Key, err)
			}
			f.Options = choices
		}
		if f.Min != nil && f.Max != nil && *f.Min > *f.Max {
			return nil, fmt.Errorf("json 字段 %s 的 min 不能大于 max", f.Key)
		}
		var defaultValue interface{}
		if err := decodeJSON(f.Default, &defaultValue); err != nil {
			return nil, fmt.Errorf("json 字段 %s 的 default 无效: %w", f.Key, err)
		}
		if err := validateFieldValue(*f, defaultValue); err != nil {
			return nil, fmt.Errorf("json 字段 %s 的 default 无效: %w", f.Key, err)
		}
	}
	return &opts, nil
}

// validateJSONValue 按 fixed/dynamic/hybrid 三种模式校验 json 类型的实际值。
// 与首个应用参考实现 validateBusinessConfigJSONValue 语义一致。
func validateJSONValue(value map[string]interface{}, opts *Options) error {
	fields := make(map[string]JSONField, len(opts.Fields))
	for _, f := range opts.Fields {
		fields[f.Key] = f
	}
	if opts.Mode == JSONModeFixed || opts.Mode == JSONModeHybrid {
		for _, f := range opts.Fields {
			if _, ok := value[f.Key]; !ok {
				return fmt.Errorf("json 值缺少固定字段 %s", f.Key)
			}
		}
	}
	if opts.Mode == JSONModeFixed {
		for key := range value {
			if _, ok := fields[key]; !ok {
				return fmt.Errorf("fixed 模式包含未声明字段 %s", key)
			}
		}
	}
	if opts.Mode == JSONModeHybrid {
		for key := range value {
			if _, fixed := fields[key]; fixed {
				continue
			}
			if err := ValidateKey(key); err != nil {
				return fmt.Errorf("hybrid 动态键 %q 无效: %w", key, err)
			}
		}
	}
	if opts.Mode == JSONModeFixed && len(value) != len(opts.Fields) {
		return fmt.Errorf("fixed 模式的键必须与 fields 完全一致")
	}
	for _, f := range opts.Fields {
		raw, ok := value[f.Key]
		if !ok {
			continue
		}
		if err := validateFieldValue(f, raw); err != nil {
			return fmt.Errorf("json 字段 %s 无效: %w", f.Key, err)
		}
		if f.Readonly {
			var defaultValue interface{}
			if err := decodeJSON(f.Default, &defaultValue); err != nil {
				return fmt.Errorf("json 字段 %s 的 default 无效", f.Key)
			}
			if !jsonValuesEqual(raw, defaultValue) {
				return fmt.Errorf("只读字段 %s 必须等于 default", f.Key)
			}
		}
	}
	return nil
}

// validateFieldValue 校验 json.fields 里一个字段的实际值是否符合其类型 + 约束。
func validateFieldValue(field JSONField, value interface{}) error {
	switch field.Type {
	case TypeText:
		if _, ok := value.(string); !ok {
			return fmt.Errorf("必须是字符串")
		}
	case TypeNumber:
		var num float64
		switch v := value.(type) {
		case json.Number:
			parsed, err := v.Float64()
			if err != nil {
				return fmt.Errorf("必须是数字")
			}
			num = parsed
		case float64:
			num = v
		case int:
			num = float64(v)
		case int64:
			num = float64(v)
		default:
			return fmt.Errorf("必须是数字")
		}
		if math.IsNaN(num) || math.IsInf(num, 0) {
			return fmt.Errorf("必须是有限数字")
		}
		if field.Min != nil && num < *field.Min {
			return fmt.Errorf("不能小于 %s", strconv.FormatFloat(*field.Min, 'f', -1, 64))
		}
		if field.Max != nil && num > *field.Max {
			return fmt.Errorf("不能大于 %s", strconv.FormatFloat(*field.Max, 'f', -1, 64))
		}
	case TypeSwitch:
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("必须是布尔值")
		}
	case TypeRadio:
		text, ok := radioValue(value)
		if !ok {
			return fmt.Errorf("必须是字符串或数字")
		}
		matched := false
		for _, choice := range field.Options {
			if choice.Value == text || numbersEqual(choice.Value, text) {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("值不在 options 中")
		}
	default:
		return fmt.Errorf("不支持的字段类型 %q", field.Type)
	}
	return nil
}

// radioValue 把 radio 字段的实际值规范成字符串（支持数字与字符串两种写法）。
func radioValue(value interface{}) (string, bool) {
	switch v := value.(type) {
	case string:
		return v, true
	case json.Number:
		return v.String(), true
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64), true
	case float32:
		return strconv.FormatFloat(float64(v), 'f', -1, 32), true
	case int:
		return strconv.Itoa(v), true
	case int64:
		return strconv.FormatInt(v, 10), true
	case uint:
		return strconv.FormatUint(uint64(v), 10), true
	case uint64:
		return strconv.FormatUint(v, 10), true
	default:
		return "", false
	}
}

// numbersEqual 判断两个字符串表示的数字是否相等（前端可能传 "2"，选项里是 2）。
func numbersEqual(a, b string) bool {
	af, aerr := strconv.ParseFloat(a, 64)
	bf, berr := strconv.ParseFloat(b, 64)
	return aerr == nil && berr == nil && af == bf
}

// jsonValuesEqual 深度比较两个 JSON 值（把 json.Number 归一为 float64 后比）。
func jsonValuesEqual(a, b interface{}) bool {
	return reflect.DeepEqual(normalizeJSONValue(a), normalizeJSONValue(b))
}

// normalizeJSONValue 递归把 json.Number 换成 float64，方便比较。
func normalizeJSONValue(value interface{}) interface{} {
	switch v := value.(type) {
	case json.Number:
		if number, err := v.Float64(); err == nil {
			return number
		}
		return v.String()
	case map[string]interface{}:
		out := make(map[string]interface{}, len(v))
		for key, item := range v {
			out[key] = normalizeJSONValue(item)
		}
		return out
	case []interface{}:
		out := make([]interface{}, len(v))
		for i, item := range v {
			out[i] = normalizeJSONValue(item)
		}
		return out
	default:
		return value
	}
}

// ParseStoredValue 把「已落库的 (type, raw)」按类型解析成 JSON 视图层可用的 Go 值。
// 与首个应用参考实现 parseStoredBusinessConfigValue 语义一致。值不合法返回 error。
func ParseStoredValue(typ string, raw string) (interface{}, error) {
	switch Type(typ) {
	case TypeText, TypeRadio:
		return raw, nil
	case TypeSwitch:
		switch raw {
		case "true":
			return true, nil
		case "false":
			return false, nil
		default:
			return nil, fmt.Errorf("switch 值无效")
		}
	case TypeNumber:
		if !isJSONNumberLiteral(strings.TrimSpace(raw)) {
			return nil, fmt.Errorf("number 值不是合法数字")
		}
		f, _ := strconv.ParseFloat(strings.TrimSpace(raw), 64)
		return f, nil
	case TypeMultiselect:
		var value interface{}
		if err := decodeJSON([]byte(raw), &value); err != nil {
			return nil, err
		}
		if _, ok := value.([]interface{}); !ok {
			return nil, fmt.Errorf("multiselect 值必须是数组")
		}
		return value, nil
	case TypeJSON:
		var value interface{}
		if err := decodeJSON([]byte(raw), &value); err != nil {
			return nil, err
		}
		if _, ok := value.(map[string]interface{}); !ok {
			return nil, fmt.Errorf("json 值必须是对象")
		}
		return value, nil
	default:
		return nil, fmt.Errorf("未知业务配置类型 %q", typ)
	}
}

// --- 小工具 ---

// decodeJSON 用 UseNumber 解码，避免默认 float64 精度丢失；并拒绝尾部多余内容。
func decodeJSON(raw []byte, target interface{}) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(target); err != nil {
		return err
	}
	var extra interface{}
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return fmt.Errorf("只能包含一个 JSON 值")
		}
		return err
	}
	return nil
}

// marshalJSON 是稳定 JSON 序列化（json.Marshal 对 map 已按键排序）。
func marshalJSON(value interface{}) (string, error) {
	raw, err := json.Marshal(value)
	return string(raw), err
}

// compactJSON 把原始 JSON 字节重新序列化，去掉多余空白。
func compactJSON(raw []byte) (string, error) {
	var value interface{}
	if err := decodeJSON(raw, &value); err != nil {
		return "", err
	}
	return marshalJSON(value)
}

// marshalOptions 把 Options 结构序列化成 JSON 字符串；空对象返回 ""（与历史实现一致）。
func marshalOptions(opts Options) (string, error) {
	if opts.Options == nil && opts.Fields == nil && opts.Mode == "" && opts.Unit == "" &&
		opts.Min == nil && opts.Max == nil && opts.Precision == nil {
		return "", nil
	}
	raw, err := json.Marshal(opts)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}
