package sysconfig

import (
	"fmt"
	"sort"
	"strconv"

	"github.com/TechFunWay/fungo/core/version"
)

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
	TypeString ValueType = "string"
	TypeBool   ValueType = "bool"
	TypeInt    ValueType = "int"
	TypeSelect ValueType = "select"
)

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
	Options     []string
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

// RegisterConfig adds a config definition. It panics on duplicate keys —
// registration happens in init() so a duplicate is a programming error that
// must surface immediately.
func RegisterConfig(def ConfigDef) {
	if _, exists := configRegistry[def.Key]; exists {
		panic(fmt.Sprintf("sysconfig: duplicate config key %q", def.Key))
	}
	if def.Group == "" {
		def.Group = DefaultGroup
	}
	configRegistry[def.Key] = def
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

// Validate checks a raw value against the definition's type. Booleans accept
// only "true"/"false" (consumers compare against those exact strings);
// selects accept only one of the declared options.
func Validate(def ConfigDef, value string) error {
	switch def.Type {
	case TypeBool:
		if value != "true" && value != "false" {
			return fmt.Errorf("config %q must be \"true\" or \"false\"", def.Key)
		}
	case TypeInt:
		parsed, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("config %q must be an integer", def.Key)
		}
		switch def.Key {
		case "log_retention_days":
			if parsed < 0 {
				return fmt.Errorf("config %q must be greater than or equal to 0", def.Key)
			}
		case "login_expiry_days":
			if parsed < 1 || parsed > 365 {
				return fmt.Errorf("config %q must be between 1 and 365", def.Key)
			}
		}
	case TypeSelect:
		for _, opt := range def.Options {
			if value == opt {
				return nil
			}
		}
		return fmt.Errorf("config %q must be one of %v", def.Key, def.Options)
	}
	return nil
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
		Group:   "系统", Sort: 70, Label: "日志保留天数",
		Description: "运行日志自动清理的保留天数，0 表示永久保留",
	})
	RegisterConfig(ConfigDef{
		Key: "login_expiry_days", Scope: ScopeSystem, Type: TypeInt,
		Default: "7", Public: true,
		Group: "访问", Sort: 50, Label: "登录有效期（天）",
		Description: "登录令牌的有效天数，1-365，修改后需重新登录生效",
	})
}
