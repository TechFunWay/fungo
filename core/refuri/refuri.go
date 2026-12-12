package refuri

// Package refuri 是「实体引用 URI」内核件：用一种统一写法指向任意模块里的任意实体，
// 例如积分账本引用某条家务任务写 "chores:task:42"、通知引用某位成员写 "space:member:7"。
//
// 为什么要它：多模块系统里，跨模块引用以前是一列自由文本（notify 的 ref_uri 就是这么
// 存下来的），各模块各写各的格式，前端要跳转就得自己猜前缀、后端要校验只能判空。
// 本件把「格式 + 合法性 + 类型描述 + 解析器」收在一处：
//
//   - 格式固定三段：`模块:实体:ID`，全小写、ID 段不再含冒号；
//   - 每个模块在自己的 init() 里 RegisterEntityType 声明有哪些实体、叫什么中文名、
//     路由长什么样（Route 用 `{id}` 占位）；
//   - 需要「引用指向的对象还在不在、标题是什么」的地方 RegisterResolver 注册解析器，
//     本件只负责查表与调用，绝不自己碰业务表。
//
// 依赖边界：只 import 标准库。不依赖 database/gorm（解析器由调用方自己带 *gorm.DB 进来），
// 因此它在底座分层里属于 L0，谁都可以 import。
//
// 典型用法：
//
//	// 业务模块 init() 里声明类型
//	refuri.RegisterEntityType(refuri.Type{
//	    Module: "chores", Entity: "task", DisplayName: "家务任务",
//	    Route: "/chores/tasks/{id}",
//	})
//
//	// 写入前校验引用
//	ref, err := refuri.Parse(payload.SubjectRef)
//
//	// 读取时把引用翻成可点击的标题
//	view, err := refuri.Resolve(ctx, db, ref)

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
)

// 分隔符与长度上限。ID 段上限取 64：库里主键一般是自增整数或 32 位令牌，
// 再长基本可以判定是把整段 URL 或用户输入误塞进了引用字段。
const (
	Separator  = ":"
	MaxRefLen  = 160
	MaxIDLen   = 64
	maxNameLen = 40
)

var (
	// ErrEmptyRef 是引用为空串。与「格式非法」分开，方便调用方把「没填」当可选字段处理。
	ErrEmptyRef = errors.New("引用不能为空")
	// ErrInvalidRef 是引用不符合 `模块:实体:ID` 格式。
	ErrInvalidRef = errors.New("引用格式不合法，应形如 模块:实体:ID")
	// ErrUnknownType 是引用的类型没有任何模块声明过。
	ErrUnknownType = errors.New("未知的引用类型")
	// ErrNoResolver 是类型已声明，但没人注册解析器（此时只能给标题留空，不能判定存在性）。
	ErrNoResolver = errors.New("该引用类型未注册解析器")
)

// Ref 是一条已解析的实体引用。零值不可用，必须来自 Parse 或手工填全三个字段。
type Ref struct {
	Module string // 模块 ID，如 "chores"；与 core/apps 的模块 ID、表前缀同源
	Entity string // 实体类型，如 "task"
	ID     string // 实体标识，如主键字符串或令牌
}

// Parse 校验并拆解引用字符串。规则：三段非空、去首尾空白、段内不含冒号与空白、
// 模块与实体只允许小写字母开头的 [a-z0-9_]、ID 允许字母数字与 - _ . @。
//
// 大小写一律按小写处理输入（用户手写 "Chores:Task:7" 也认），但比较与存储都用小写，
// 避免同一个引用两种写法。
func Parse(raw string) (Ref, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return Ref{}, ErrEmptyRef
	}
	if len(text) > MaxRefLen {
		return Ref{}, fmt.Errorf("%w：超过 %d 字节", ErrInvalidRef, MaxRefLen)
	}
	parts := strings.Split(text, Separator)
	if len(parts) != 3 {
		return Ref{}, ErrInvalidRef
	}
	ref := Ref{
		Module: strings.ToLower(strings.TrimSpace(parts[0])),
		Entity: strings.ToLower(strings.TrimSpace(parts[1])),
		ID:     strings.TrimSpace(parts[2]),
	}
	if !validName(ref.Module) || !validName(ref.Entity) {
		return Ref{}, ErrInvalidRef
	}
	if !validID(ref.ID) {
		return Ref{}, ErrInvalidRef
	}
	return ref, nil
}

// MustParse 给包级常量用（写错就该在启动时炸掉，而不是运行到一半静默失效）。
// 用户输入一律走 Parse，不要用这个。
func MustParse(raw string) Ref {
	ref, err := Parse(raw)
	if err != nil {
		panic(fmt.Sprintf("refuri.MustParse(%q): %v", raw, err))
	}
	return ref
}

// String 返回规范形态。ID 原样保留（大小写敏感，可能是令牌）。
func (r Ref) String() string {
	return strings.Join([]string{r.Module, r.Entity, r.ID}, Separator)
}

// IsZero 判断是不是未填。
func (r Ref) IsZero() bool { return r.Module == "" && r.Entity == "" && r.ID == "" }

// SameType 判断两条引用是否指向同一类实体（跨模块关联过滤时用）。
func (r Ref) SameType(other Ref) bool { return r.Module == other.Module && r.Entity == other.Entity }

// Type 返回去掉 ID 的类型键，用于查注册表。
func (r Ref) Type() string { return typeKey(r.Module, r.Entity) }

// Valid 是 Parse 的布尔版，适合在保存前做断言而不关心具体原因。
func (r Ref) Valid() bool {
	if r.Module == "" || r.Entity == "" || r.ID == "" {
		return false
	}
	return validName(r.Module) && validName(r.Entity) && validID(r.ID) && len(r.String()) <= MaxRefLen
}

func typeKey(module, entity string) string { return module + Separator + entity }

func validName(s string) bool {
	if s == "" || len(s) > maxNameLen {
		return false
	}
	for i, r := range s {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
		case r == '_':
		default:
			return false
		}
		if i == 0 && !(r >= 'a' && r <= 'z') {
			return false
		}
	}
	return true
}

func validID(s string) bool {
	if s == "" || len(s) > MaxIDLen {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '-', r == '_', r == '.', r == '@':
		default:
			return false
		}
	}
	return true
}

// Type 描述一类可被引用的实体。DisplayName 与 Route 是给前端用的展示信息。
type Type struct {
	Module      string // 模块 ID，如 "chores"
	Entity      string // 实体类型，如 "task"
	DisplayName string // 中文名，如 "家务任务"
	Route       string // 详情页路由模板，含 {id} 占位，如 "/chores/tasks/{id}"
	Description string // 可选说明
}

// Validate 检查描述本身是否可用（注册时调用，配置错误要在启动期暴露）。
func (t Type) Validate() error {
	if !validName(strings.ToLower(strings.TrimSpace(t.Module))) || !validName(strings.ToLower(strings.TrimSpace(t.Entity))) {
		return fmt.Errorf("%w：模块与实体必须是 小写字母开头的 [a-z0-9_]（当前 %q:%q）", ErrInvalidRef, t.Module, t.Entity)
	}
	if strings.TrimSpace(t.DisplayName) == "" {
		return fmt.Errorf("%w：%s:%s 缺少显示名", ErrInvalidRef, t.Module, t.Entity)
	}
	if strings.Contains(t.Route, "{id}") {
		return nil
	}
	if strings.TrimSpace(t.Route) != "" {
		return fmt.Errorf("%w：%s:%s 的路由模板必须包含 {id} 占位（当前 %q）", ErrInvalidRef, t.Module, t.Entity, t.Route)
	}
	return nil
}

var (
	typesMu sync.RWMutex
	types   = map[string]Type{}
)

// RegisterEntityType 登记一类可引用实体。重复登记同一键时：
// 内容完全相同 → 静默忽略（让多个 init() 可以安全重复声明）；
// 内容不同 → panic（两个模块抢同一个类型键是装配错误，必须当场炸）。
//
// 调用时机：业务模块自己的 init()。
func RegisterEntityType(t Type) {
	t.Module = strings.ToLower(strings.TrimSpace(t.Module))
	t.Entity = strings.ToLower(strings.TrimSpace(t.Entity))
	if err := t.Validate(); err != nil {
		panic("refuri.RegisterEntityType: " + err.Error())
	}
	key := typeKey(t.Module, t.Entity)
	typesMu.Lock()
	defer typesMu.Unlock()
	if old, exists := types[key]; exists {
		if old == t {
			return
		}
		panic(fmt.Sprintf("refuri: 引用类型 %s 被重复登记为不同定义（旧 %+v，新 %+v）", key, old, t))
	}
	types[key] = t
}

// LookupType 查引用类型的描述。
func LookupType(module, entity string) (Type, bool) {
	typesMu.RLock()
	defer typesMu.RUnlock()
	t, ok := types[typeKey(strings.ToLower(module), strings.ToLower(entity))]
	return t, ok
}

// Types 返回全部已登记类型（按 模块:实体 升序），供前端做「可引用类型」下拉。
func Types() []Type {
	typesMu.RLock()
	defer typesMu.RUnlock()
	out := make([]Type, 0, len(types))
	for _, t := range types {
		out = append(out, t)
	}
	sortTypes(out)
	return out
}

// Route 返回引用指向的前端路由；未登记类型返回空串（调用方自己决定是降级成纯文本还是报错）。
func (r Ref) Route() string {
	t, ok := LookupType(r.Module, r.Entity)
	if !ok || t.Route == "" {
		return ""
	}
	return strings.ReplaceAll(t.Route, "{id}", r.ID)
}

// DisplayName 返回类型的中文名单数形式，如 "家务任务"；未登记返回空串。
func (r Ref) DisplayName() string {
	t, ok := LookupType(r.Module, r.Entity)
	if !ok {
		return ""
	}
	return t.DisplayName
}

// Resolver 把一条引用解析成可展示的落点。db 由调用方传入（本包不 import gorm），
// 所以签名用 any；实现里自己断言成 *gorm.DB。
type Resolver interface {
	// Resolve 返回引用的标题与存在性。找不到对象时返回 Exists=false、err=nil，
	// 让调用方能区分「对象已删」（要显示已失效）与「查库失败」（要降级）。
	Resolve(ctx context.Context, handle any, ref Ref) (Resolution, error)
}

// ResolverFunc 是 Resolver 的函数形态，方便注册小解析器。
type ResolverFunc func(ctx context.Context, handle any, ref Ref) (Resolution, error)

// Resolve 实现 Resolver。
func (f ResolverFunc) Resolve(ctx context.Context, handle any, ref Ref) (Resolution, error) {
	return f(ctx, handle, ref)
}

// Resolution 是一次解析的结果。
type Resolution struct {
	Title   string // 实体标题，如「每周倒垃圾」
	Exists  bool   // 对象当前是否还存在（已删/已归档时给 false）
	Summary string // 可选副标题（日期、状态等）
	Route   string // 可选覆盖：对象已删时类型路由可能失效，这里给最终跳转地址
}

var (
	resolversMu sync.RWMutex
	resolvers   = map[string]Resolver{}
)

// RegisterResolver 为某类引用注册解析器。同键重复注册直接 panic——两个解析器抢同一
// 类型会让 Resolve 结果取决于 init 顺序，属于装配错误。
//
// 调用时机：业务模块自己的 init()。
func RegisterResolver(module, entity string, r Resolver) {
	key := typeKey(strings.ToLower(strings.TrimSpace(module)), strings.ToLower(strings.TrimSpace(entity)))
	if !validName(strings.SplitN(key, Separator, 2)[0]) {
		panic("refuri.RegisterResolver: 模块名非法 " + key)
	}
	if r == nil {
		panic("refuri.RegisterResolver: 解析器为空 " + key)
	}
	resolversMu.Lock()
	defer resolversMu.Unlock()
	if _, exists := resolvers[key]; exists {
		panic("refuri: 引用类型 " + key + " 重复注册解析器")
	}
	resolvers[key] = r
}

// Resolve 按引用类型找到解析器并执行。
//
// 失败语义分三档，调用方都要能处理：
//   - ErrUnknownType：类型没登记（多为前端传了不存在的模块名）；
//   - ErrNoResolver：类型登记了但没人实现解析（可显示类型名 + 原始 ID，不能判定存在性）；
//   - 解析器自己的错误：查库失败等，调用方应降级而不是把整页打挂。
//
// handle 传 *gorm.DB（或应用自己的查询上下文）；本包不依赖 gorm，所以类型是 any。
func Resolve(ctx context.Context, handle any, ref Ref) (Resolution, error) {
	if _, ok := LookupType(ref.Module, ref.Entity); !ok {
		return Resolution{}, fmt.Errorf("%w：%s", ErrUnknownType, ref.Type())
	}
	resolversMu.RLock()
	resolver := resolvers[ref.Type()]
	resolversMu.RUnlock()
	if resolver == nil {
		return Resolution{}, fmt.Errorf("%w：%s", ErrNoResolver, ref.Type())
	}
	got, err := resolver.Resolve(ctx, handle, ref)
	if err != nil {
		return got, err
	}
	if got.Route == "" {
		got.Route = ref.Route()
	}
	return got, nil
}

// ResolveString 是 Resolve 的字符串入参版：先 Parse 再解析，把格式错误与解析错误
// 一起返回，适合直接用在 handler 里。
func ResolveString(ctx context.Context, handle any, raw string) (Ref, Resolution, error) {
	ref, err := Parse(raw)
	if err != nil {
		return Ref{}, Resolution{}, err
	}
	got, err := Resolve(ctx, handle, ref)
	return ref, got, err
}

// sortTypes 按「模块:实体」升序稳定排序，保证接口返回顺序可预期（前端列表不跳）。
func sortTypes(items []Type) {
	sort.Slice(items, func(i, j int) bool {
		if items[i].Module != items[j].Module {
			return items[i].Module < items[j].Module
		}
		return items[i].Entity < items[j].Entity
	})
}
