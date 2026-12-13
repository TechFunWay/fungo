// model.go：类型系统 + Def 定义 + Entity 表结构 + RegisterDefaults 注册中心。
// 应用在自己的 init() 里 RegisterDefaults(...) 声明配置项；本包不在 init 读 version.Ident，
// 表名在 TableName() 运行时派生（对齐底座 core/sysconfig 的 DefaultFunc 规矩）。
package businessconfig

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Type 是配置项的数据类型。渲染控件、值校验、helper 分派都以它为准。
// 与 core/sysconfig.ValueType 有意区分：业务配置多了 number / json（对象）能力，
// 少了 select 的「每用户覆盖」语义（业务配置全应用共用一份）。
type Type string

const (
	TypeText        Type = "text"        // 单行文本，最大 64KB
	TypeSwitch      Type = "switch"      // 布尔开关，值 "true"/"false"
	TypeNumber      Type = "number"      // 整数或浮点，受 Min/Max/Precision 约束
	TypeRadio       Type = "radio"       // 单选，Options.Options 是候选项，值必须是候选项 value
	TypeMultiselect Type = "multiselect" // 多选，值是字符串数组，元素必须都在候选项 value 中
	TypeJSON        Type = "json"        // 对象，按 Mode（fixed/dynamic/hybrid）与 Fields 校验
)

// 值与 options 大小上限（沿用首个应用参考实现已验证的阈值，不做破坏性调整）。
const (
	MaxTextBytes = 64 << 10  // 单条 text 值上限 64KB
	MaxJSONBytes = 256 << 10 // 单条 json / multiselect / options 上限 256KB
	MaxKeyLen    = 64
	MaxNameLen   = 100
	MaxGroupLen  = 64
	MaxDescBytes = 8 << 10
)

// JSON 模式：一条 TypeJSON 配置内部的多字段结构怎么组织。
const (
	JSONModeFixed   = "fixed"   // 严格：值必须包含所有 fields 且不含未声明键
	JSONModeDynamic = "dynamic" // 宽松：仅要求是合法 JSON 对象，不约束键
	JSONModeHybrid  = "hybrid"  // 混合：声明字段必须齐；额外动态键要满足 key 语法
)

var keyPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// Option 是 radio / multiselect 的候选项，或 JSONField.Options 内联候选项。
// Value 必须是字符串（前端提交的 raw value 也是字符串），Label 只做展示。
type Option struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// JSONField 是 TypeJSON 配置里一个内嵌字段的定义。
// 字段自身的类型只允许 text/number/switch/radio，不再嵌套 json，避免递归失控。
type JSONField struct {
	Key      string          `json:"key"`
	Label    string          `json:"label"`
	Type     Type            `json:"type"`
	Options  []Option        `json:"options,omitempty"` // 仅 TypeRadio 使用
	Default  json.RawMessage `json:"default"`           // 字段默认值（合法 JSON 字面量）
	Readonly bool            `json:"readonly,omitempty"`
	Unit     string          `json:"unit,omitempty"`
	Min      *float64        `json:"min,omitempty"` // 仅 TypeNumber 使用
	Max      *float64        `json:"max,omitempty"` // 仅 TypeNumber 使用
}

// Options 是 Def.Options 的运行时视图：一条配置的渲染与校验元数据。
//
// 各 Type 用到哪些字段：
//   - TypeText：Unit（可选）
//   - TypeSwitch：无额外字段
//   - TypeNumber：Min / Max / Precision / Unit
//   - TypeRadio：Options（候选项）
//   - TypeMultiselect：Options（候选项）、Min/Max（选中数量约束，可选）
//   - TypeJSON：Mode（fixed/dynamic/hybrid）、Fields（fixed/hybrid 必填）
type Options struct {
	Options   []Option    `json:"options,omitempty"`
	Mode      string      `json:"mode,omitempty"`
	Fields    []JSONField `json:"fields,omitempty"`
	Unit      string      `json:"unit,omitempty"`
	Min       *float64    `json:"min,omitempty"`
	Max       *float64    `json:"max,omitempty"`
	Precision *int        `json:"precision,omitempty"`
}

// Def 是一条配置项在代码里的定义。应用 init() 通过 RegisterDefaults 登记。
//
// 关键约定：
//   - 键 / 类型 / 标签 / 说明 / 分组 / 排序 / 是否系统预设 / 是否启用 都由代码决定，
//     管理员在页面上只能改「值」，改不了其他任何字段（对齐首个应用参考实现已验证的口径）；
//   - Group 是分组的中文显示名（如「场景」「身份」），前端按它分区渲染；空串登记时归一成
//     DefaultGroup。分组顺序取组内最小 Sort，所以同一分组的项要连号（10、20、30）；
//   - Default 与 DefaultFunc 二选一：默认值不依赖运行时身份写 Default（字符串字面量），
//     依赖 version.Ident 等运行时信息就写 DefaultFunc，Migrate 才求值——这是底座规矩，
//     包 init() 早于应用 main() 里的 version.Configure，绝不能在 init 里直接读身份。
//     （参见 core/sysconfig/registry.go 的 DefaultFunc 注释与 site_title 的实现）；
//   - Options 与 OptionsFunc 同理；候选项需要按身份变化时也走 OptionsFunc；
//   - System=true 表示「系统预设项」，前端可显式提示「系统项，仅改值」；
//   - Enabled=false 的项不进业务侧 GET（管理员侧 GET 仍返回，方便审计），
//     零值即 false，所以想让配置可见必须显式 Enabled=true。
type Def struct {
	Key         string
	Name        string
	Type        Type
	Group       string
	Description string
	Sort        int
	System      bool
	Enabled     bool
	Default     string
	DefaultFunc func() string
	Options     Options
	OptionsFunc func() Options
}

// DefaultValue 返回该配置项的默认值字符串：优先 DefaultFunc，回落到 Default 字面量。
func (d Def) DefaultValue() string {
	if d.DefaultFunc != nil {
		return d.DefaultFunc()
	}
	return d.Default
}

// ResolvedOptions 返回该配置项的渲染元数据：优先 OptionsFunc，回落到 Options。
func (d Def) ResolvedOptions() Options {
	if d.OptionsFunc != nil {
		return d.OptionsFunc()
	}
	return d.Options
}

// validateDef 在 RegisterDefaults 阶段做静态校验，问题越早暴露越好。
// 注意：这里不校验「默认值字符串是否符合本类型」——DefaultFunc 可能读运行时身份，
// 且 options 里候选项要按类型解析，都留到 Migrate/NormalizeInput 才做。
func validateDef(d Def) error {
	if err := ValidateKey(d.Key); err != nil {
		return err
	}
	if strings.TrimSpace(d.Name) == "" {
		return fmt.Errorf("配置 %q 缺 name", d.Key)
	}
	if len(d.Name) > MaxNameLen {
		return fmt.Errorf("配置 %q 的 name 超过 %d 字符", d.Key, MaxNameLen)
	}
	if len(d.Group) > MaxGroupLen {
		return fmt.Errorf("配置 %q 的 group 超过 %d 字符", d.Key, MaxGroupLen)
	}
	if len(d.Description) > MaxDescBytes {
		return fmt.Errorf("配置 %q 的 description 超过 %d 字节", d.Key, MaxDescBytes)
	}
	switch d.Type {
	case TypeText, TypeSwitch, TypeNumber, TypeRadio, TypeMultiselect, TypeJSON:
	default:
		return fmt.Errorf("配置 %q 类型无效 %q", d.Key, d.Type)
	}
	if d.Default == "" && d.DefaultFunc == nil {
		return fmt.Errorf("配置 %q 缺 default 或 defaultFunc", d.Key)
	}
	return nil
}

// ValidateKey 校验 key 是否满足 ^[a-z][a-z0-9_]*$ 且不超过 MaxKeyLen。
// 导出原因：应用可能在 helper 里再拼一层 key，或在自己的测试里想复用同一份规则。
func ValidateKey(key string) error {
	if key == "" {
		return fmt.Errorf("key 不能为空")
	}
	if len(key) > MaxKeyLen || !keyPattern.MatchString(key) {
		return fmt.Errorf("key 必须匹配 ^[a-z][a-z0-9_]*$ 且不超过 %d 个字符", MaxKeyLen)
	}
	return nil
}

// Entity 是业务配置表的一行。Value / Options 存原始文本；HTTP/JSON 视图层按 Type 解析。
// 表名由 TableName() 运行时派生；Key 索引名不带应用前缀——索引只在单表内唯一，跨表不会撞。
type Entity struct {
	ID          uint      `gorm:"primarykey" json:"id"`
	Name        string    `gorm:"not null;size:100" json:"name"`
	Key         string    `gorm:"not null;size:64;uniqueIndex:idx_business_configs_key" json:"key"`
	Type        string    `gorm:"not null;size:16" json:"type"`
	Value       string    `gorm:"type:text;not null" json:"value_raw"`
	Options     string    `gorm:"type:text;not null" json:"options_raw"`
	Description string    `gorm:"type:text" json:"description"`
	Group       string    `gorm:"size:64;index" json:"group"`
	System      bool      `gorm:"not null;default:false" json:"system"`
	Enabled     bool      `gorm:"not null;index" json:"enabled"`
	Sort        int       `gorm:"not null;index" json:"sort"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// DefaultGroup 是未显式指定分组时的兜底名称。
const DefaultGroup = "未分组"

// registryMu 保护 defs 映射：RegisterDefaults 约定在 init() 单线程调用，
// 但第三方库或测试可能在 Migrate 之后再注册，因此加锁并暴露快照接口。
var (
	registryMu sync.RWMutex
	defs       = map[string]Def{}
)

// RegisterDefaults 由应用在 init() 里调用，登记一批配置项定义。
// 重复 key 直接 panic（同 sysconfig 风格：编程错误立即暴露，别拖到运行时）。
func RegisterDefaults(items ...Def) {
	registryMu.Lock()
	defer registryMu.Unlock()
	for _, d := range items {
		if d.Group == "" {
			d.Group = DefaultGroup
		}
		if err := validateDef(d); err != nil {
			panic("businessconfig: " + err.Error())
		}
		if _, exists := defs[d.Key]; exists {
			panic(fmt.Sprintf("businessconfig: duplicate key %q", d.Key))
		}
		defs[d.Key] = d
	}
}

// DefSnapshot 返回全部已注册定义，按 Sort 升序、同 Sort 按 Key 字典序的稳定顺序。
// 供 Migrate、handlers、测试和「集成点检查」使用。
func DefSnapshot() []Def {
	registryMu.RLock()
	defer registryMu.RUnlock()
	out := make([]Def, 0, len(defs))
	for _, d := range defs {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Sort != out[j].Sort {
			return out[i].Sort < out[j].Sort
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// GetDef 返回给定 key 的定义。找不到时 (零值, false)。
func GetDef(key string) (Def, bool) {
	registryMu.RLock()
	defer registryMu.RUnlock()
	d, ok := defs[key]
	return d, ok
}
