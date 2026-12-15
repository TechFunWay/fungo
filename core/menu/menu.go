// menu.go：菜单树的注册与投影。
//
// 设计口径（2026-12-13 与用户确认）：
//   - 不建菜单表。菜单是「authz 能力矩阵 + apps 模块开关」的展示投影：
//     菜单的可见性 = 未被隐藏 ∧ 所属模块可用 ∧ 当前用户命中菜单的能力键（Cap）；
//   - 键与菜单元数据都写在代码里，管理员只能通过授权页勾能力、通过系统配置隐藏整块菜单，
//     不能新增/改名/改路由；
//   - Register 只在 init() 调用，注册期只查 ID 冲突；父子关系与能力键由 Validate 在启动
//     阶段统一校验（各包的 init 顺序不确定，不能要求父节点先注册）。
package menu

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/TechFunWay/fungo/core/authz"
)

// Node 是一个菜单节点（应用在 init() 里 Register）。
//
// ID 用点号表达层级可选：Parent 才是层级权威。Route 只对叶子节点有意义；
// 有子节点的菜单通常只做分组，不配路由。
type Node struct {
	ID     string
	Parent string
	Label  string
	Route  string
	Icon   string
	Sort   int
	// Cap 是显示该菜单需要的能力键（如 order:view）。空串表示登录即可见。
	Cap string
	// Module 是 core/apps 的模块 ID；模块被停用或依赖缺失时整棵子树隐藏。
	Module string
	// Hidden 是代码级隐藏：不显示但保留节点，方便灰度与后续放开。
	Hidden bool
}

// View 是返回给前端的菜单节点。
type View struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Route    string `json:"route,omitempty"`
	Icon     string `json:"icon,omitempty"`
	Sort     int    `json:"sort"`
	Cap      string `json:"cap,omitempty"`
	Module   string `json:"module,omitempty"`
	Children []View `json:"children,omitempty"`
}

var (
	registryMu sync.RWMutex
	registry   = map[string]Node{}
)

// Register 登记一批菜单节点。重复 ID、空 ID 直接 panic（同 sysconfig/apps 的风格）。
func Register(nodes ...Node) {
	registryMu.Lock()
	defer registryMu.Unlock()
	for _, node := range nodes {
		node.ID = strings.TrimSpace(node.ID)
		node.Parent = strings.TrimSpace(node.Parent)
		node.Label = strings.TrimSpace(node.Label)
		node.Route = strings.TrimSpace(node.Route)
		node.Cap = strings.TrimSpace(node.Cap)
		node.Module = strings.TrimSpace(node.Module)
		if node.ID == "" {
			panic("menu: 菜单节点缺少 id")
		}
		if node.Label == "" {
			panic("menu: 菜单 " + node.ID + " 缺少 label")
		}
		if node.Parent == node.ID {
			panic("menu: 菜单 " + node.ID + " 的父级不能是自己")
		}
		if _, exists := registry[node.ID]; exists {
			panic("menu: 重复的菜单 id " + node.ID)
		}
		registry[node.ID] = node
	}
}

// Snapshot 返回全部节点，按 Sort、ID 排序。
func Snapshot() []Node {
	registryMu.RLock()
	defer registryMu.RUnlock()
	out := make([]Node, 0, len(registry))
	for _, node := range registry {
		out = append(out, node)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Sort != out[j].Sort {
			return out[i].Sort < out[j].Sort
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Reset 清空注册表，只给测试用（生产代码不调用）。
func Reset() {
	registryMu.Lock()
	registry = map[string]Node{}
	registryMu.Unlock()
}

// Validate 在启动阶段检查整棵树：父级存在、没有环、Cap 已在 authz 矩阵登记。
// 矩阵未配置时跳过能力校验（老应用没有 authz，菜单仍然可用）。
// 所有问题一次性返回，避免改一个跑一次。
func Validate(matrix *authz.Matrix) error {
	nodes := Snapshot()
	known := make(map[string]Node, len(nodes))
	for _, node := range nodes {
		known[node.ID] = node
	}
	caps := map[string]bool{}
	if matrix != nil {
		for _, key := range matrix.Keys() {
			caps[key] = true
		}
	}
	var problems []error
	for _, node := range nodes {
		if node.Parent != "" {
			if _, ok := known[node.Parent]; !ok {
				problems = append(problems, fmt.Errorf("菜单 %q 的父级 %q 不存在", node.ID, node.Parent))
			} else if hasCycle(known, node.ID) {
				problems = append(problems, fmt.Errorf("菜单 %q 的父级链成环", node.ID))
			}
		}
		if node.Cap != "" && matrix != nil && !caps[node.Cap] {
			problems = append(problems, fmt.Errorf("菜单 %q 的能力键 %q 未在 authz 矩阵登记", node.ID, node.Cap))
		}
	}
	return errors.Join(problems...)
}

// hasCycle 沿 Parent 上溯，走回自己即成环；深度上限防止脏数据死循环。
func hasCycle(known map[string]Node, id string) bool {
	seen := map[string]bool{}
	current := id
	for depth := 0; depth <= len(known); depth++ {
		if seen[current] {
			return true
		}
		seen[current] = true
		parent := known[current].Parent
		if parent == "" {
			return false
		}
		if parent == id {
			return true
		}
		next, ok := known[parent]
		if !ok {
			return false
		}
		current = next.ID
	}
	return true
}

// BuildOptions 是投影的输入。Caps + FilterByCaps 来自当前用户，Hidden 来自系统配置，
// ModuleAvailable 来自 core/apps（nil 表示不按模块过滤）。
type BuildOptions struct {
	Caps            []string
	FilterByCaps    bool
	Hidden          map[string]bool
	ModuleAvailable func(module string) bool
}

// Build 返回当前用户可见的菜单树：
//  1. 节点自身不可见（代码隐藏 / 配置隐藏 / 模块不可用 / 能力未命中）→ 连同子树一起去掉；
//  2. 父级不可见时子节点也不出现，避免导航里冒出没有归属的孤儿；
//  3. 同级按 Sort、ID 排序，前端拿到即可渲染。
func Build(opts BuildOptions) []View {
	nodes := Snapshot()
	known := make(map[string]Node, len(nodes))
	for _, node := range nodes {
		known[node.ID] = node
	}
	caps := make(map[string]bool, len(opts.Caps))
	for _, key := range opts.Caps {
		caps[key] = true
	}
	shown := make(map[string]bool, len(nodes))
	visiting := make(map[string]bool)
	var visible func(id string) bool
	visible = func(id string) bool {
		if value, ok := shown[id]; ok {
			return value
		}
		node, ok := known[id]
		if !ok {
			return false
		}
		// 注册表里若出现父子成环（Register 只能拦住自父节点），沿 Parent
		// 上溯会无限递归。这里用 visiting 标记当前链，成环节点按不可见处理。
		if visiting[id] {
			return false
		}
		visiting[id] = true
		result := true
		if node.Hidden || opts.Hidden[node.ID] {
			result = false
		} else if node.Module != "" && opts.ModuleAvailable != nil && !opts.ModuleAvailable(node.Module) {
			result = false
		} else if opts.FilterByCaps && node.Cap != "" && !caps[node.Cap] {
			result = false
		}
		if result && node.Parent != "" {
			result = visible(node.Parent)
		}
		delete(visiting, id)
		shown[id] = result
		return result
	}

	children := make(map[string][]Node, len(nodes))
	for _, node := range nodes {
		if !visible(node.ID) {
			continue
		}
		children[node.Parent] = append(children[node.Parent], node)
	}
	var build func(parent string) []View
	build = func(parent string) []View {
		rows := children[parent]
		out := make([]View, 0, len(rows))
		for _, node := range rows {
			out = append(out, View{
				ID:       node.ID,
				Label:    node.Label,
				Route:    node.Route,
				Icon:     node.Icon,
				Sort:     node.Sort,
				Cap:      node.Cap,
				Module:   node.Module,
				Children: build(node.ID),
			})
		}
		return out
	}
	return build("")
}
