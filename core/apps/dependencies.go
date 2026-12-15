package apps

// 模块装配协议扩展（M2+）：在「init() 自注册」之上补三件规划里要求的能力——
//
//   1. 依赖声明：App.Requires 说清本模块需要哪些模块先装配；
//   2. 事件与定时任务声明：App.Events / App.Jobs 让「这个模块对外发了什么主题、
//      跑了什么任务」在装配期可见（GET /api/modules 一并输出），排查跨模块联动
//      问题时不用再翻代码；
//   3. 装配期校验：模块 ID 重复、依赖缺失、依赖成环、路由前缀冲突，
//      一律在启动阶段报错退出，不留到运行期随机 404。
//
// 顺序约定（重要）：core/server 会在 apps.SetupAll / SetupProtectedAll / MigrateAll
// 之前先调用 Check()，因此 Setup 回调看到的依赖模块一定已经注册过路由。
// 反向的 Shutdown 按依赖倒序执行（后装配的先拆），避免依赖方还在跑就被抽走。

import (
	"fmt"
	"sort"
	"strings"
)

// EventSpec 声明模块发布或订阅的一种事件主题。
//
// 主题命名沿用底座口径 module.entity.action（三段），例如 chores.task.created。
type EventSpec struct {
	Topic       string // 主题，如 "chores.task.created"
	Publish     bool   // true=本模块发布；false=本模块订阅
	Description string // 这个事件代表什么，供文档与排查用
}

// JobSpec 声明模块注册的一种定时任务。
type JobSpec struct {
	Name        string // 与 scheduler.Job.Name 一致
	Schedule    string // 人类可读的调度描述，如 "每天 03:35"、"每 5 分钟"
	Description string // 这个任务做什么
}

// dependencyIndex 建立模块 ID 到注册顺序的映射。同名多条时保留最后一条
// （Register 不去重，重复由 Check 报错，这里只求不 panic）。
func dependencyIndex() map[string]int {
	idx := make(map[string]int, len(registered))
	for i, a := range registered {
		idx[a.Name] = i
	}
	return idx
}

// Ordered 返回按依赖拓扑排序后的模块快照：依赖方一定排在被依赖方之后。
//
// 同层之间保持注册顺序，结果稳定可预期（不随 map 遍历顺序变化）。
// 存在环或依赖缺失时按注册顺序返回，避免影响既有调用方；这两种问题由 Check 负责报错。
func Ordered() []App {
	out := append([]App(nil), registered...)
	if err := topoSort(out); err != nil {
		return append([]App(nil), registered...)
	}
	return out
}

// topoSort 用 Kahn 算法按注册顺序做稳定拓扑排序，并检查依赖是否存在。
func topoSort(items []App) error {
	index := make(map[string]int, len(items))
	for i, a := range items {
		index[a.Name] = i
	}
	indegree := make([]int, len(items))
	dependents := make([][]int, len(items))
	for i, a := range items {
		for _, dep := range normalizeDeps(a.Name, a.Requires) {
			j, ok := index[dep]
			if !ok {
				return fmt.Errorf("模块 %q 依赖了不存在的模块 %q", a.Name, dep)
			}
			if j == i {
				return fmt.Errorf("模块 %q 依赖了自己", a.Name)
			}
			dependents[j] = append(dependents[j], i)
			indegree[i]++
		}
	}
	// 按注册顺序取入度为 0 的节点，保证结果稳定。
	queue := make([]int, 0, len(items))
	for i := range items {
		if indegree[i] == 0 {
			queue = append(queue, i)
		}
	}
	placed := make([]App, 0, len(items))
	for len(queue) > 0 {
		i := queue[0]
		queue = queue[1:]
		placed = append(placed, items[i])
		for _, next := range dependents[i] {
			indegree[next]--
			if indegree[next] == 0 {
				queue = append(queue, next)
			}
		}
	}
	if len(placed) != len(items) {
		stuck := make([]string, 0, len(items)-len(placed))
		seen := make(map[string]bool, len(placed))
		for _, a := range placed {
			seen[a.Name] = true
		}
		for _, a := range items {
			if !seen[a.Name] {
				stuck = append(stuck, a.Name)
			}
		}
		sort.Strings(stuck)
		return fmt.Errorf("模块依赖成环，无法确定装配顺序：%s", strings.Join(stuck, " → "))
	}
	copy(items, placed)
	return nil
}

// normalizeDeps 去掉空串、重复项与自我依赖（自我依赖在 topoSort 里单独报错，
// 这里只负责把列表洗干净，让报错信息不重复啰嗦）。
func normalizeDeps(self string, raw []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(raw))
	for _, dep := range raw {
		dep = strings.TrimSpace(dep)
		if dep == "" || dep == self || seen[dep] {
			continue
		}
		seen[dep] = true
		out = append(out, dep)
	}
	return out
}

// Check 校验注册表，返回装配期就能确定的错误集合（一次性报全，方便修完再启动）。
//
// 调用时机：core/server 在 SetupAll / MigrateAll 之前调用；返回非 nil 时应立即终止启动，
// 不要降级继续跑——依赖没装配好的模块跑起来只会把数据写坏。
func Check() error {
	seenName := map[string]int{}
	seenPrefix := map[string]string{}
	var problems []string

	for i, a := range registered {
		name := strings.TrimSpace(a.Name)
		if name == "" {
			problems = append(problems, fmt.Sprintf("第 %d 个注册的模块缺少 Name", i+1))
			continue
		}
		if prev, ok := seenName[name]; ok {
			problems = append(problems, fmt.Sprintf("模块 ID %q 重复注册（第 %d 与第 %d 个）", name, prev+1, i+1))
		}
		seenName[name] = i

		if prefix := modulePrefix(a); prefix != "" {
			if other, ok := seenPrefix[prefix]; ok && other != name {
				problems = append(problems, fmt.Sprintf("模块 %q 与 %q 的路由前缀冲突：%s", other, name, prefix))
			}
			seenPrefix[prefix] = name
		}

		// 自我依赖要在归一化之前查：normalizeDeps 会把自依赖抹掉（它只服务于排序），
		// 但装配意图写错本身就该报出来，不能静默忽略。
		for _, dep := range a.Requires {
			if strings.TrimSpace(dep) == name {
				problems = append(problems, fmt.Sprintf("模块 %q 依赖了自己", name))
			}
		}
	}

	// 依赖存在性与成环交给 topoSort 一次性判定（它持有全集，注册中途查会误报前向引用）。
	items := append([]App(nil), registered...)
	if err := topoSort(items); err != nil {
		problems = append(problems, err.Error())
	}

	// 事件主题归属：订阅/发布别人的主题不报错（那是跨模块协作的正常形态），
	// 但主题必须是 module.entity.action 三段且每段非空，和 eventbus 的校验口径一致。
	for _, a := range registered {
		for _, e := range a.Events {
			if !validEventTopic(e.Topic) {
				problems = append(problems, fmt.Sprintf("模块 %q 声明的事件主题 %q 不符合 模块.实体.动作 命名", a.Name, e.Topic))
			}
		}
	}

	if len(problems) > 0 {
		return fmt.Errorf("模块装配校验失败：\n  - %s", strings.Join(problems, "\n  - "))
	}
	return nil
}

// validEventTopic 与 core/eventbus.validateTopic 保持同一口径：
// 恰好三段、每段非空，且只含小写字母/数字/下划线。
func validEventTopic(topic string) bool {
	parts := strings.Split(topic, ".")
	if len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if part == "" {
			return false
		}
		for _, r := range part {
			if !(r >= 'a' && r <= 'z') && !(r >= '0' && r <= '9') && r != '_' {
				return false
			}
		}
	}
	return true
}

// MissingDependencies 返回某模块当前「未装配或已停用」的依赖清单，供 /api/modules
// 与前端提示用；模块本身不存在时返回 nil（调用方自己判存在性）。
func MissingDependencies(moduleID string) []string {
	a, ok := lookupApp(moduleID)
	if !ok {
		return nil
	}
	var missing []string
	for _, dep := range normalizeDeps(a.Name, a.Requires) {
		if _, ok := lookupApp(dep); !ok || IsDisabled(dep) || Unavailable(dep) {
			missing = append(missing, dep)
		}
	}
	sort.Strings(missing)
	return missing
}

// Unavailable 报告模块是否**事实上不可用**：自己被停用，或任一依赖不可用
// （停用会沿依赖链传递下去）。定时任务与事件 handler 在首行调用它。
func Unavailable(moduleID string) bool {
	return unavailable(moduleID, make(map[string]bool))
}

// unavailable 沿依赖链上溯。visited 防环（Check 之前也可能被调用，此时表里可能成环）。
func unavailable(moduleID string, visited map[string]bool) bool {
	if moduleID == "" || visited[moduleID] {
		return false
	}
	visited[moduleID] = true
	if IsDisabled(moduleID) {
		return true
	}
	a, ok := lookupApp(moduleID)
	if !ok {
		return false
	}
	for _, dep := range normalizeDeps(a.Name, a.Requires) {
		if !hasApp(dep) || unavailable(dep, visited) {
			return true
		}
	}
	return false
}

// hasApp 判断模块是否注册（不看启用状态）。
func hasApp(moduleID string) bool {
	for _, a := range registered {
		if a.Name == moduleID {
			return true
		}
	}
	return false
}

// lookupApp 按 ID 取模块定义。
func lookupApp(moduleID string) (App, bool) {
	for _, a := range registered {
		if a.Name == moduleID {
			return a, true
		}
	}
	return App{}, false
}

// DependencyGraph 返回「模块 → 它依赖的模块」快照，供排查与可视化。
func DependencyGraph() map[string][]string {
	out := make(map[string][]string, len(registered))
	for _, a := range registered {
		out[a.Name] = normalizeDeps(a.Name, a.Requires)
	}
	return out
}
