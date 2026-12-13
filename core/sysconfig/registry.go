package sysconfig

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/TechFunWay/fungo/core/version"
)

// keyPattern 是 JSON 字段名 / hybrid 动态键的语法：小写字母开头，只含小写字母、数字、下划线。
var keyPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// Scope identifies who a config belongs to: the whole installation (system,
// admin-managed) or an individual user.
type Scope string

const (
	ScopeSystem Scope = "system"
	ScopeUser   Scope = "user"
)

// ValueType describes the syntax of a config value for validation and UI
// rendering.
type ValueType string

const (
	TypeString      ValueType = "string"      // 单行文本
	TypeBool        ValueType = "bool"        // 开关，值只能是 "true"/"false"
	TypeInt         ValueType = "int"         // 整数，受 Min/Max 约束
	TypeSelect      ValueType = "select"      // 单选，Options 是候选项
	TypeMultiselect ValueType = "multiselect" // 多选，Options 是候选项，值存 JSON 数组
	TypeJSON        ValueType = "json"        // 对象，值存紧凑 JSON 文本，结构由 JSONMode/JSONFields 决定
)

// JSON 配置的三种结构：
//   - fixed：键必须与 JSONFields 完全一致，只能改值；
//   - dynamic：任意 JSON 对象，键值都可增删；
//   - hybrid：固定字段必须有，另外可以按 key 语法新增动态键。
const (
	JSONModeFixed   = "fixed"
	JSONModeDynamic = "dynamic"
	JSONModeHybrid  = "hybrid"
)

// JSONField 是 TypeJSON 配置里的一个固定字段。
// 类型只允许 string / bool / int / select（不再嵌套 json）；
// Default 是 JSON 字面量（如 `"x"`、`5`、`false`），不是存储字符串原文。
type JSONField struct {
	Key      string    `json:"key"`
	Label    string    `json:"label"`
	Type     ValueType `json:"type"`
	Options  []string  `json:"options,omitempty"`
	Default  string    `json:"default"`
	Readonly bool      `json:"readonly,omitempty"`
	Unit     string    `json:"unit,omitempty"`
	Min      *int      `json:"min,omitempty"`
	Max      *int      `json:"max,omitempty"`
}

// ConfigDef is the static definition of a registered config key.
type ConfigDef struct {
	Key      string
	Scope    Scope
	Type     ValueType
	Default  string
	Public   bool
	Internal bool
	// Group 是配置分组的中文显示名（如「基础」「访问」），前端按它分区渲染。
	// 空串在注册时归一成 DefaultGroup，保证分组清单不会出现空标题。
	Group string
	// Sort 是组内排序：同组按 Sort 升序、同值按 Key 字典序。
	// 分组顺序取组内最小 Sort，所以同一分组的项要连号（如 10、20、30），
	// 常见区间：基础/访问/外观 0–99，认证 100–199，备份 200–299，更新 300–399，
	// 统计 400–499，二维码 500–599，时间线 600–699，回收站 700–799。
	Sort        int
	Label       string
	Description string
	// Options 是 TypeSelect / TypeMultiselect 的候选项（值即显示文本）。
	Options []string
	// Min / Max 只对 TypeInt 生效，nil 表示该侧不限制。
	Min *int
	Max *int
	// JSONMode / JSONFields 只对 TypeJSON 生效：
	// 空 JSONMode 按 dynamic 处理；fixed / hybrid 必须给出 JSONFields。
	JSONMode   string
	JSONFields []JSONField
	// DefaultFunc 用于注册期还无法确定的默认值（例如应用通过 version.Configure
	// 注入的 AppName）。包 init() 早于应用 main() 运行，这类值必须留到读取时
	// 才解析，否则会把库的占位身份写进数据库。
	DefaultFunc func() string
}

// DefaultGroup 是未显式指定分组时的兜底名称。
const DefaultGroup = "未分组"

// DefaultValue 返回该配置项的默认值：优先走 DefaultFunc（读取时解析），
// 否则用注册时给定的字面量 Default。
func (d ConfigDef) DefaultValue() string {
	if d.DefaultFunc != nil {
		return d.DefaultFunc()
	}
	return d.Default
}

var configRegistry = map[string]ConfigDef{}

// RegisterConfig adds a config definition. It panics on duplicate keys or an
// invalid definition — registration happens in init() so both are programming
// errors that must surface immediately.
func RegisterConfig(def ConfigDef) {
	if _, exists := configRegistry[def.Key]; exists {
		panic(fmt.Sprintf("sysconfig: duplicate config key %q", def.Key))
	}
	if def.Group == "" {
		def.Group = DefaultGroup
	}
	if err := validateDef(def); err != nil {
		panic("sysconfig: " + err.Error())
	}
	configRegistry[def.Key] = def
}

// validateDef 在注册阶段做静态校验：类型、候选项、数字区间、JSON 结构。
// 默认值不在这里校验——DefaultFunc 可能依赖运行时身份，交给 InitDefaultConfigs。
func validateDef(def ConfigDef) error {
	switch def.Type {
	case TypeString, TypeBool, TypeInt, TypeSelect, TypeMultiselect, TypeJSON:
	default:
		return fmt.Errorf("配置 %q 的类型 %q 无效", def.Key, def.Type)
	}
	if def.Min != nil && def.Max != nil && *def.Min > *def.Max {
		return fmt.Errorf("配置 %q 的 min 不能大于 max", def.Key)
	}
	if def.Type == TypeSelect || def.Type == TypeMultiselect {
		if len(def.Options) == 0 {
			return fmt.Errorf("配置 %q 是 %s 类型，必须给出 options 候选项", def.Key, def.Type)
		}
	}
	if def.Type == TypeJSON {
		return validateJSONDef(def)
	}
	return nil
}

func validateJSONDef(def ConfigDef) error {
	mode := def.JSONMode
	if mode == "" {
		mode = JSONModeDynamic
	}
	switch mode {
	case JSONModeFixed, JSONModeDynamic, JSONModeHybrid:
	default:
		return fmt.Errorf("配置 %q 的 jsonMode 必须是 fixed/dynamic/hybrid", def.Key)
	}
	if mode != JSONModeDynamic && len(def.JSONFields) == 0 {
		return fmt.Errorf("配置 %q 是 %s 模式，至少需要一个 jsonField", def.Key, mode)
	}
	seen := make(map[string]bool, len(def.JSONFields))
	for _, field := range def.JSONFields {
		if err := validateJSONField(def.Key, field); err != nil {
			return err
		}
		if seen[field.Key] {
			return fmt.Errorf("配置 %q 的 json 字段 key %q 重复", def.Key, field.Key)
		}
		seen[field.Key] = true
	}
	return nil
}

func validateJSONField(configKey string, field JSONField) error {
	if !keyPattern.MatchString(field.Key) || len(field.Key) > 64 {
		return fmt.Errorf("配置 %q 的 json 字段 key %q 无效（小写字母开头，只含小写字母/数字/下划线）", configKey, field.Key)
	}
	if strings.TrimSpace(field.Label) == "" {
		return fmt.Errorf("配置 %q 的 json 字段 %q 缺少 label", configKey, field.Key)
	}
	switch field.Type {
	case TypeString, TypeBool, TypeInt, TypeSelect:
	default:
		return fmt.Errorf("配置 %q 的 json 字段 %q 类型无效（只允许 string/bool/int/select）", configKey, field.Key)
	}
	if field.Type == TypeSelect && len(field.Options) == 0 {
		return fmt.Errorf("配置 %q 的 json 字段 %q 是 select，必须给出候选项", configKey, field.Key)
	}
	if field.Min != nil && field.Max != nil && *field.Min > *field.Max {
		return fmt.Errorf("配置 %q 的 json 字段 %q 的 min 不能大于 max", configKey, field.Key)
	}
	// 字段默认值必须是与其类型相符的 JSON 字面量：fixed 模式缺字段时前端要用它兜底。
	var parsed interface{}
	decoder := json.NewDecoder(strings.NewReader(field.Default))
	decoder.UseNumber()
	if err := decoder.Decode(&parsed); err != nil {
		return fmt.Errorf("配置 %q 的 json 字段 %q 的 default 不是合法 JSON: %v", configKey, field.Key, err)
	}
	if err := validateJSONFieldValue(field, parsed); err != nil {
		return fmt.Errorf("配置 %q 的 json 字段 %q 的 default %w", configKey, field.Key, err)
	}
	return nil
}

// validateJSONFieldValue 校验一个字段值是否符合类型、候选项与区间。
func validateJSONFieldValue(field JSONField, value interface{}) error {
	switch field.Type {
	case TypeString:
		if _, ok := value.(string); !ok {
			return fmt.Errorf("必须是字符串")
		}
	case TypeBool:
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("必须是布尔值")
		}
	case TypeInt:
		number, ok := value.(json.Number)
		if !ok {
			return fmt.Errorf("必须是整数")
		}
		parsed, err := strconv.Atoi(number.String())
		if err != nil {
			return fmt.Errorf("必须是整数")
		}
		if field.Min != nil && parsed < *field.Min {
			return fmt.Errorf("不能小于 %d", *field.Min)
		}
		if field.Max != nil && parsed > *field.Max {
			return fmt.Errorf("不能大于 %d", *field.Max)
		}
	case TypeSelect:
		text, ok := value.(string)
		if !ok {
			return fmt.Errorf("必须是字符串")
		}
		for _, option := range field.Options {
			if text == option {
				return nil
			}
		}
		return fmt.Errorf("必须是 %v 之一", field.Options)
	}
	return nil
}

// ListConfigs returns all registered definitions for a scope, sorted by Sort
// then key. The order is also the render order: groups keep the position of
// their smallest Sort, so a group's items should use consecutive values.
func ListConfigs(scope Scope) []ConfigDef {
	defs := make([]ConfigDef, 0)
	for _, def := range configRegistry {
		if def.Scope == scope {
			defs = append(defs, def)
		}
	}
	sort.Slice(defs, func(i, j int) bool {
		if defs[i].Sort != defs[j].Sort {
			return defs[i].Sort < defs[j].Sort
		}
		return defs[i].Key < defs[j].Key
	})
	return defs
}

// GetConfigDef returns the registered definition for a key.
func GetConfigDef(key string) (ConfigDef, bool) {
	def, ok := configRegistry[key]
	return def, ok
}

// isInternalKey reports whether a key is registered as internal-only (never
// exposed through any API listing, never writable via the config API).
func isInternalKey(key string) bool {
	def, ok := configRegistry[key]
	return ok && def.Internal
}

// Normalize 校验并规范化一个配置值，返回落库用的规范字符串。
//
// 各类型的落库形态（读取方按同一份规则解析）：
//   - string：原样保存，不去空格（用户可能就要首尾空格）；
//   - bool：只接受 "true"/"false"；
//   - int：整数，受 Min/Max 约束，落库为 strconv 标准形式（"007" → "7"）；
//   - select：必须是 Options 里的一项；
//   - multiselect：JSON 字符串数组，元素必须是 Options 里的一项，去重后按 Options 顺序落库；
//   - json：必须是 JSON 对象，落库为紧凑文本（去掉多余空白）。
func Normalize(def ConfigDef, value string) (string, error) {
	switch def.Type {
	case TypeString:
		return value, nil
	case TypeBool:
		trimmed := strings.TrimSpace(value)
		if trimmed != "true" && trimmed != "false" {
			return "", fmt.Errorf("「%s」只能是 true 或 false", def.Label)
		}
		return trimmed, nil
	case TypeInt:
		trimmed := strings.TrimSpace(value)
		parsed, err := strconv.Atoi(trimmed)
		if err != nil {
			return "", fmt.Errorf("「%s」必须是整数", def.Label)
		}
		if def.Min != nil && parsed < *def.Min {
			return "", fmt.Errorf("「%s」不能小于 %d", def.Label, *def.Min)
		}
		if def.Max != nil && parsed > *def.Max {
			return "", fmt.Errorf("「%s」不能大于 %d", def.Label, *def.Max)
		}
		return strconv.Itoa(parsed), nil
	case TypeSelect:
		trimmed := strings.TrimSpace(value)
		for _, option := range def.Options {
			if trimmed == option {
				return option, nil
			}
		}
		return "", fmt.Errorf("「%s」必须是 %v 之一", def.Label, def.Options)
	case TypeMultiselect:
		return normalizeMultiselect(def, value)
	case TypeJSON:
		return normalizeJSON(def, value)
	default:
		return "", fmt.Errorf("「%s」的配置类型 %q 无效", def.Label, def.Type)
	}
}

// Validate 只判合法性，不关心规范形态；写库前请用 Normalize 拿规范值。
func Validate(def ConfigDef, value string) error {
	_, err := Normalize(def, value)
	return err
}

func normalizeMultiselect(def ConfigDef, value string) (string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", fmt.Errorf("「%s」至少选择一个候选项", def.Label)
	}
	var picked []string
	if err := json.Unmarshal([]byte(trimmed), &picked); err != nil {
		return "", fmt.Errorf("「%s」必须是字符串数组", def.Label)
	}
	chosen := make(map[string]bool, len(picked))
	for _, item := range picked {
		known := false
		for _, option := range def.Options {
			if item == option {
				known = true
				break
			}
		}
		if !known {
			return "", fmt.Errorf("「%s」包含不认识的候选项 %q", def.Label, item)
		}
		chosen[item] = true
	}
	// 按候选项声明顺序落库：同样的勾选不会因为点击先后产生两种库值。
	ordered := make([]string, 0, len(chosen))
	for _, option := range def.Options {
		if chosen[option] {
			ordered = append(ordered, option)
		}
	}
	encoded, err := json.Marshal(ordered)
	if err != nil {
		return "", fmt.Errorf("「%s」序列化失败", def.Label)
	}
	return string(encoded), nil
}

// normalizeJSON 按 JSONMode / JSONFields 校验一个 JSON 对象：
//   - fixed：键必须与 fields 完全一致，只读字段必须等于默认值；
//   - dynamic：任意对象，键值都可增删；
//   - hybrid：固定字段必须有，另外允许符合 key 语法的动态键。
//
// 落库为紧凑 JSON；数字用 json.Number 保留原精度，不经过 float64。
func normalizeJSON(def ConfigDef, value string) (string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", fmt.Errorf("「%s」不能为空", def.Label)
	}
	object, err := decodeJSONObject(trimmed)
	if err != nil {
		return "", fmt.Errorf("「%s」必须是 JSON 对象", def.Label)
	}
	mode := def.JSONMode
	if mode == "" {
		mode = JSONModeDynamic
	}
	fields := make(map[string]JSONField, len(def.JSONFields))
	for _, field := range def.JSONFields {
		fields[field.Key] = field
	}
	if mode == JSONModeFixed || mode == JSONModeHybrid {
		for _, field := range def.JSONFields {
			if _, ok := object[field.Key]; !ok {
				return "", fmt.Errorf("「%s」缺少固定字段 %s", def.Label, field.Key)
			}
		}
	}
	if mode == JSONModeFixed {
		for key := range object {
			if _, ok := fields[key]; !ok {
				return "", fmt.Errorf("「%s」不允许未声明的字段 %s", def.Label, key)
			}
		}
	}
	if mode == JSONModeHybrid {
		for key := range object {
			if _, ok := fields[key]; ok {
				continue
			}
			if !keyPattern.MatchString(key) || len(key) > 64 {
				return "", fmt.Errorf("「%s」的动态键 %q 无效：小写字母开头，只含小写字母、数字与下划线", def.Label, key)
			}
		}
	}
	for _, field := range def.JSONFields {
		raw, ok := object[field.Key]
		if !ok {
			continue
		}
		if err := validateJSONFieldValue(field, raw); err != nil {
			return "", fmt.Errorf("「%s」的字段 %s %v", def.Label, field.Key, err)
		}
		if field.Readonly {
			var fallback interface{}
			decoder := json.NewDecoder(strings.NewReader(field.Default))
			decoder.UseNumber()
			if err := decoder.Decode(&fallback); err != nil {
				return "", fmt.Errorf("「%s」的字段 %s 默认值无效", def.Label, field.Key)
			}
			if !reflect.DeepEqual(raw, fallback) {
				return "", fmt.Errorf("「%s」的字段 %s 是只读的，只能等于默认值", def.Label, field.Key)
			}
		}
	}
	encoded, err := json.Marshal(object)
	if err != nil {
		return "", fmt.Errorf("「%s」序列化失败", def.Label)
	}
	return string(encoded), nil
}

// decodeJSONObject 解析一个 JSON 对象并保留数字精度（json.Number）；
// 数组、标量、null 与「对象后面还跟内容」都拒绝。
func decodeJSONObject(raw string) (map[string]interface{}, error) {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var object map[string]interface{}
	if err := decoder.Decode(&object); err != nil {
		return nil, err
	}
	if object == nil {
		return nil, fmt.Errorf("不是对象")
	}
	var extra interface{}
	if err := decoder.Decode(&extra); err == nil {
		return nil, fmt.Errorf("对象后面还有多余内容")
	}
	return object, nil
}

func init() {
	RegisterConfig(ConfigDef{
		Key: "site_title", Scope: ScopeSystem, Type: TypeString,
		// 站点标题默认就是应用名，而应用名要等应用调用 version.Configure 才确定，
		// 所以这里走 DefaultFunc 延迟到读取时解析。
		DefaultFunc: func() string { return version.AppName }, Public: true,
		Group: "基础", Sort: 10, Label: "站点标题",
		Description: "显示在浏览器标题和页面头部的站点名称",
	})
	RegisterConfig(ConfigDef{
		Key: "site_description", Scope: ScopeSystem, Type: TypeString,
		Default: "现代化的全栈应用框架", Public: true,
		Group: "基础", Sort: 20, Label: "站点描述",
		Description: "站点的简短介绍",
	})
	RegisterConfig(ConfigDef{
		Key: "allow_register", Scope: ScopeSystem, Type: TypeBool,
		Default: "true", Public: true,
		Group: "访问", Sort: 30, Label: "允许注册",
		Description: "允许新用户创建账号",
	})
	RegisterConfig(ConfigDef{
		Key: "require_login", Scope: ScopeSystem, Type: TypeBool,
		Default: "true", Public: true,
		Group: "访问", Sort: 40, Label: "需要登录",
		Description: "要求访客登录后才能使用应用",
	})
	RegisterConfig(ConfigDef{
		Key: "jwt_secret", Scope: ScopeSystem, Type: TypeString,
		Internal: true,
		Group:    "内部", Sort: 80, Label: "JWT Secret",
		Description: "Secret used to sign session tokens (auto-generated)",
	})
	RegisterConfig(ConfigDef{
		Key: "theme_mode", Scope: ScopeUser, Type: TypeSelect,
		Default: "system", Options: []string{"system", "light", "dark"},
		Group: "外观", Sort: 60, Label: "主题模式",
		Description: "界面配色方案",
	})
	RegisterConfig(ConfigDef{
		Key: "log_retention_days", Scope: ScopeSystem, Type: TypeInt,
		Default: "30",
		Min:     ptrInt(0),
		Group:   "系统", Sort: 70, Label: "日志保留天数",
		Description: "运行日志自动清理的保留天数，0 表示永久保留",
	})
	RegisterConfig(ConfigDef{
		Key: "login_expiry_days", Scope: ScopeSystem, Type: TypeInt,
		Default: "7", Public: true,
		Min: ptrInt(1), Max: ptrInt(365),
		Group: "访问", Sort: 50, Label: "登录有效期（天）",
		Description: "登录令牌的有效天数，1-365，修改后需重新登录生效",
	})
}

// ptrInt 给 ConfigDef 的 Min/Max 取地址用（nil 表示不限制）。
func ptrInt(value int) *int { return &value }
