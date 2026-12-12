// template.go：「权限模板」——把一组常用的「模块:动作」能力键起个名字，
// 逐格勾选界面一键套用、跨空间克隆成员显式勾选。
//
// 与 authz.go 的分工：authz.go 保持纯内存判定与序列化约定的原语
// （Normalize/Encode/ParseOverride），本文件只做「命名集合 + 展开」这一层薄壳，
// 展开结果完全走同一套原语，绝不造第二套 resolver。
// 自定义模板可选落库见 templates_db.go（表 authz_templates）。
package authz

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
)

// 模板注册表的规模上限（模板是给人命名的小对象，不是数据仓库）。
const (
	MaxTemplateKeyLen      = 64
	MaxTemplateDisplayName = 100
	MaxTemplateCaps        = 256
	MaxTemplateCapKeyLen   = 128
)

// 模板错误哨兵（errors.Is 可判）。HTTP 层按哨兵映射状态码：
// 参数问题 400、不存在 404、其他 500；库故障不在这些哨兵里、原样透出。
var (
	// ErrTemplateBuiltin 试图覆盖/删除内置模板（follow_role / none / all）。
	ErrTemplateBuiltin = errors.New("authz: 内置权限模板不可覆盖或删除")
	// ErrTemplateExists RegisterTemplate 撞已登记的自定义模板键（覆盖请走 ReplaceTemplate / SaveTemplate）。
	ErrTemplateExists = errors.New("authz: 同键权限模板已存在")
	// ErrTemplateNotFound 按键查不到模板。
	ErrTemplateNotFound = errors.New("authz: 权限模板不存在")
	// ErrTemplateInvalid 键/显示名/能力键形状不合法，或模板展开失败（含矩阵不认识的能力键）。
	ErrTemplateInvalid = errors.New("authz: 权限模板参数不合法")
)

// templateKeyPattern 是模板键的合法形状，与 businessconfig.ValidateKey 同式：
// 小写字母开头、小写字母/数字/下划线、总长 2~64。
// 内置模板键（follow_role / none / all）全部满足此式，界面与日志可用同一规则自检。
var templateKeyPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{1,63}$`)

// Template 是一份命名好的权限模板：一组「模块:动作」能力键 + 中文名。
// Builtin 为 true 的三件套由包内置，不来自任何能力清单，Caps 恒为空，
// 实际展开语义由 Matrix.TemplatePermissions 按 key 现算；
// 注册表（Templates/GetTemplate）永远把它们排在最前。
type Template struct {
	Key         string   `json:"key"`
	DisplayName string   `json:"display_name"`
	Caps        []string `json:"caps"`
	Builtin     bool     `json:"builtin"`
}

// 内置模板键：三档兜底，语义对应 permissions 列的三种基本形态。
const (
	TemplateFollowRole = "follow_role" // 跟随角色默认：permissions 列写空串
	TemplateNone       = "none"        // 显式零权限：permissions 列写 "[]"
	TemplateAll        = "all"         // 全部能力：按矩阵权威顺序展开全量键
)

var builtinTemplates = []Template{
	{Key: TemplateFollowRole, DisplayName: "跟随角色默认", Caps: []string{}, Builtin: true},
	{Key: TemplateNone, DisplayName: "零权限（什么都不可见）", Caps: []string{}, Builtin: true},
	{Key: TemplateAll, DisplayName: "全部权限", Caps: []string{}, Builtin: true},
}

// IsBuiltinTemplate 判断键是否内置模板（内置模板不可覆盖、不可删除、不落库）。
func IsBuiltinTemplate(key string) bool {
	return key == TemplateFollowRole || key == TemplateNone || key == TemplateAll
}

var (
	tplMu    sync.RWMutex
	tplUser  = map[string]Template{}
	tplOrder []string // 自定义模板的登记顺序，GET 列表按它渲染
)

// RegisterTemplate 登记一份命名模板到进程级注册表（线程安全，纯新增能力）。
//
// 调用时机：应用启动装配阶段用代码声明业务内置模板（如「老人只读」「采购专用」）；
// 管理员在界面保存 / 跨空间克隆出来的模板请走 SaveTemplate（带库、重启不丢）。
//
// 失败语义（返回 error 不 panic——模板键可能间接来自管理员输入）：
//   - key 撞内置模板：ErrTemplateBuiltin（内置模板永远不可覆盖）；
//   - key 与已登记的自定义模板重复：ErrTemplateExists，保留先登记的；
//   - key / DisplayName / caps 形状不合法：ErrTemplateInvalid 并点名哪一项。
//
// caps 允许为空（空能力键的命名模板展开为 "[]"，即「显式零权限」的具名形态）。
// 能力键此刻不校验是否属于某张矩阵——校验发生在展开时（TemplatePermissions），
// 这让同一份登记可以服务多张矩阵（如家庭与个人两套模块清单）。
func RegisterTemplate(key, displayName string, caps []string) error {
	t, err := compileTemplate(key, displayName, caps)
	if err != nil {
		return err
	}
	tplMu.Lock()
	defer tplMu.Unlock()
	if _, exists := tplUser[t.Key]; exists {
		return fmt.Errorf("%w：%s", ErrTemplateExists, t.Key)
	}
	tplUser[t.Key] = t
	tplOrder = append(tplOrder, t.Key)
	return nil
}

// ReplaceTemplate 覆盖式登记：已存在则整体替换，不存在则追加。
// 供 SaveTemplate 落库成功后同步内存、LoadTemplates 启动回灌、
// 以及应用导入配置文件时使用。同样拒绝内置键。失败语义同 RegisterTemplate。
func ReplaceTemplate(key, displayName string, caps []string) error {
	t, err := compileTemplate(key, displayName, caps)
	if err != nil {
		return err
	}
	tplMu.Lock()
	defer tplMu.Unlock()
	if _, exists := tplUser[t.Key]; !exists {
		tplOrder = append(tplOrder, t.Key)
	}
	tplUser[t.Key] = t
	return nil
}

// UnregisterTemplate 从内存注册表移除自定义模板（内置键报 ErrTemplateBuiltin；
// 键不存在报 ErrTemplateNotFound，让「以为删掉了其实没有」无法静默通过）。
// 落库的模板请走 DeleteTemplate，它会连着数据库一起删。
func UnregisterTemplate(key string) error {
	if IsBuiltinTemplate(key) {
		return fmt.Errorf("%w：%s", ErrTemplateBuiltin, key)
	}
	tplMu.Lock()
	defer tplMu.Unlock()
	if _, exists := tplUser[key]; !exists {
		return fmt.Errorf("%w：%s", ErrTemplateNotFound, key)
	}
	delete(tplUser, key)
	for i, k := range tplOrder {
		if k == key {
			tplOrder = append(tplOrder[:i], tplOrder[i+1:]...)
			break
		}
	}
	return nil
}

// GetTemplate 按 key 查模板（内置优先；返回深副本，调用方改 Caps 不会污染注册表）。
func GetTemplate(key string) (Template, bool) {
	tplMu.RLock()
	defer tplMu.RUnlock()
	if IsBuiltinTemplate(key) {
		for _, t := range builtinTemplates {
			if t.Key == key {
				return cloneTemplate(t), true
			}
		}
	}
	t, ok := tplUser[key]
	if !ok {
		return Template{}, false
	}
	return cloneTemplate(t), true
}

// Templates 返回全部模板：三个内置固定开头（顺序见 builtinTemplates），
// 其后是自定义模板按登记先后。GET /authz/templates 直接渲染这份顺序，
// 返回的是深副本，调用方随便改。
func Templates() []Template {
	tplMu.RLock()
	defer tplMu.RUnlock()
	out := make([]Template, 0, len(builtinTemplates)+len(tplOrder))
	for _, t := range builtinTemplates {
		out = append(out, cloneTemplate(t))
	}
	for _, k := range tplOrder {
		if t, ok := tplUser[k]; ok {
			out = append(out, cloneTemplate(t))
		}
	}
	return out
}

func cloneTemplate(t Template) Template {
	caps := make([]string, len(t.Caps))
	copy(caps, t.Caps)
	t.Caps = caps
	return t
}

// compileTemplate 校验并整理模板登记输入：键格式、显示名去空、
// 能力键去空去重、规模上限。空 caps 合法（具名零权限模板）。
func compileTemplate(key, displayName string, caps []string) (Template, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return Template{}, fmt.Errorf("%w：模板键不能为空", ErrTemplateInvalid)
	}
	if IsBuiltinTemplate(key) {
		return Template{}, fmt.Errorf("%w：%s", ErrTemplateBuiltin, key)
	}
	if !templateKeyPattern.MatchString(key) {
		return Template{}, fmt.Errorf("%w：模板键 %q 需匹配 ^[a-z][a-z0-9_]{1,63}$，长度 2~64", ErrTemplateInvalid, key)
	}
	name := strings.TrimSpace(displayName)
	if name == "" {
		return Template{}, fmt.Errorf("%w：模板 %q 缺少显示名", ErrTemplateInvalid, key)
	}
	if len(name) > MaxTemplateDisplayName {
		return Template{}, fmt.Errorf("%w：模板 %q 的显示名超过 %d 字节", ErrTemplateInvalid, key, MaxTemplateDisplayName)
	}
	out := make([]string, 0, len(caps))
	seen := map[string]bool{}
	for _, raw := range caps {
		k := strings.TrimSpace(raw)
		if k == "" {
			continue
		}
		if strings.ContainsAny(k, " \t\n\r\v\f") {
			return Template{}, fmt.Errorf("%w：模板 %q 的能力键 %q 含空白字符", ErrTemplateInvalid, key, k)
		}
		if len(k) > MaxTemplateCapKeyLen {
			return Template{}, fmt.Errorf("%w：模板 %q 的能力键 %q 超过 %d 字节", ErrTemplateInvalid, key, k, MaxTemplateCapKeyLen)
		}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	if len(out) > MaxTemplateCaps {
		return Template{}, fmt.Errorf("%w：模板 %q 的能力键超过 %d 项上限", ErrTemplateInvalid, key, MaxTemplateCaps)
	}
	return Template{Key: key, DisplayName: name, Caps: out}, nil
}

// TemplatePermissions 是「模板 → 成员 permissions 列文本」的纯函数：
// 展开结果可直接 PATCH 给 core/space 的成员更新端点（只写 permissions，不动 role）。
//
// 展开语义与手工勾选完全同源（内部只走 Matrix.Encode/Keys，即 Normalize 的
// 权威顺序、去重与旧键展开），保证「模板展开结果」与「同一批能力手工勾选」
// 落库文本逐字节一致（测试钉死这一点）。
//
//   - follow_role → ""（空串=跟随角色默认）
//   - none        → "[]"（显式零权限）
//   - all         → 当前矩阵全部能力键（权威顺序）
//   - 自定义模板  → 模板能力键经矩阵 Normalize 的序列化结果
//
// 失败语义：模板键不存在报 ErrTemplateNotFound；模板含当前矩阵不认识的
// 能力键报 ErrTemplateInvalid（模块下架后的残留模板）——调用方应原样
// 退回让用户重选，宁可多一次交互，不写半套权限。
func (m *Matrix) TemplatePermissions(key string) (string, error) {
	switch key {
	case TemplateFollowRole:
		return "", nil
	case TemplateNone:
		return "[]", nil
	case TemplateAll:
		return m.Encode(m.Keys())
	}
	t, ok := GetTemplate(key)
	if !ok {
		return "", fmt.Errorf("%w：%s", ErrTemplateNotFound, key)
	}
	encoded, err := m.Encode(t.Caps)
	if err != nil {
		return "", fmt.Errorf("%w：模板 %q %v", ErrTemplateInvalid, key, err)
	}
	return encoded, nil
}

// TemplateFromPermissions 是跨空间克隆的第一步：把成员在源空间的 permissions
// 列原文整理成可登记的能力键集（走 ParseOverride——权威顺序、去重、旧键展开、
// 坏键丢弃，与守卫判定看到的完全一致）。
//
// 失败语义：空串（跟随角色默认，没有「显式勾选」可克隆）或整列不可解析
// （脏数据）报 ErrTemplateInvalid——这两种情况克隆出来的「模板」都不是
// 成员当下的真实勾选，必须让用户先明确勾选再克隆。注意 "[]"（显式零权限）
// 是合法输入，会得到一份空能力键集（登记成模板后应用=显式零权限）。
func (m *Matrix) TemplateFromPermissions(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, fmt.Errorf("%w：该成员跟随角色默认，没有可克隆的显式勾选", ErrTemplateInvalid)
	}
	keys, explicit := m.ParseOverride(raw)
	if !explicit {
		return nil, fmt.Errorf("%w：该成员的权限数据无法解析，请先修正勾选再克隆", ErrTemplateInvalid)
	}
	return keys, nil
}

// RegisterTemplateFromPermissions 一步把源空间成员的显式勾选登记成新模板：
// TemplateFromPermissions + RegisterTemplate 的组合，失败语义为两者的并集。
// 要落库（重启不丢）请改用 TemplateFromPermissions + SaveTemplate。
func (m *Matrix) RegisterTemplateFromPermissions(key, displayName, raw string) error {
	caps, err := m.TemplateFromPermissions(raw)
	if err != nil {
		return err
	}
	return RegisterTemplate(key, displayName, caps)
}
