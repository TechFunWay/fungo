// Package model 是表元数据注册表：库里的每张底座/业务表在这里声明一次，
// 数据包档位、诊断接口、跨库迁移工具都从这一张表取数。
//
// 为什么要有它（纯件，T0）：
// 之前「这张表属于谁、恢复缺了要不要拦」散落三处——backup 包的两个切片、各可插拔件
// feature.go 的 BundleTables 回调、各模型自己的 TableName()。手抄就有漂移：本轮
// qrcode 删索引把表名抄错，静默漏删被 -race 才抓到；数据包 manifest 的必备表清单
// 同样是拼出来的。集中成注册表后：
//
//	① 表名一处声明（重复登记同表名直接 panic，冲突当场暴露）；
//	② 备份档位（required/advisory）跟着表走，件被导入即登记、不导入不出现；
//	③ cmd/dbmigrate 与 /api/admin/tables 这类工具拿到的是同一份事实，不再各拼各的。
//
// 用法（可插拔件或业务模块的 init 里）：
//
//	model.Register(model.Spec{
//		Table: "timeline_events", Owner: "timeline",
//		Bundle: model.BundleAdvisory, Comment: "家庭时间线事件镜像",
//	})
package model

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// BundleTier 是整目录数据包对这张表的期望档位。
type BundleTier int

const (
	// BundleNone 不进数据包校验清单（缓存表、可再生表用这一档）。
	BundleNone BundleTier = iota
	// BundleAdvisory 提示档：包里缺这张表只在恢复前记 WARN，不拦恢复。
	// 底座每轮新增的表一律用它——否则老版本打的数据包永远恢复不了。
	BundleAdvisory
	// BundleRequired 必备档：缺了直接拒绝恢复。只留给「本应用第一天就该有」的表
	// （如 users、system_configs），新增表误用这档会把老备份变成死档。
	BundleRequired
)

// String 给日志与诊断接口一个稳定的人话档位名。
func (t BundleTier) String() string {
	switch t {
	case BundleRequired:
		return "必需"
	case BundleAdvisory:
		return "提示"
	default:
		return "不校验"
	}
}

// Spec 是一张表的元数据声明。
type Spec struct {
	// Table 表名（单一真源）。只许小写字母数字下划线——它会被当标识符拼进
	// 元数据查询与恢复校验，非法名在登记时就拒绝。
	Table string
	// Owner 归属件（authz/timeline/framework…）或业务模块（app:notes）。
	Owner string
	// Bundle 数据包档位，零值 BundleNone 是安全默认。
	Bundle BundleTier
	// Comment 一句人话：这表是干什么的，出现在诊断输出里。
	Comment string
}

// identPattern 与备份目录树沿用同一口径的标识符约束。
var identPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

var (
	mu    sync.RWMutex
	specs = map[string]Spec{}
)

// Register 登记一张表。同表名重复登记会 panic：两个件声明同一张表，
// 档位以谁为准说不清，恢复校验的行为就取决于 init 顺序——必须当场暴露。
// 合法重入（同表同件同档，比如测试重复装配）放行，保持幂等。
//
// 表名非法（空、大写、含路径字符）同样 panic：这类错误只可能来自代码笔误，
// 静默跳过的旧行为会让坏表名一路混进 manifest 才在恢复时炸。
func Register(s Spec) {
	s.Table = strings.TrimSpace(s.Table)
	if !identPattern.MatchString(s.Table) {
		panic(fmt.Sprintf("model.Register: 非法表名 %q（只许小写字母开头、字母数字下划线、至多 64 字符）", s.Table))
	}
	s.Owner = strings.TrimSpace(s.Owner)
	if s.Owner == "" {
		panic(fmt.Sprintf("model.Register: 表 %s 缺少归属（Owner）", s.Table))
	}
	if s.Bundle < BundleNone || s.Bundle > BundleRequired {
		panic(fmt.Sprintf("model.Register: 表 %s 的数据包档位取值非法: %d", s.Table, int(s.Bundle)))
	}
	mu.Lock()
	defer mu.Unlock()
	if old, exists := specs[s.Table]; exists {
		if old.Bundle == s.Bundle && old.Owner == s.Owner {
			return // 同档同主重入：幂等放行
		}
		panic(fmt.Sprintf("model: 表 %s 被重复且冲突地登记（先 %s/%s，后 %s/%s）",
			s.Table, old.Owner, old.Bundle, s.Owner, s.Bundle))
	}
	specs[s.Table] = s
}

// All 返回全部登记（按表名升序，输出稳定）。
func All() []Spec {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]Spec, 0, len(specs))
	for _, s := range specs {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Table < out[j].Table })
	return out
}

// ByTable 查单表声明。
func ByTable(table string) (Spec, bool) {
	mu.RLock()
	defer mu.RUnlock()
	s, ok := specs[strings.TrimSpace(table)]
	return s, ok
}

// Tables 返回指定档位的表名清单（升序）。传 BundleAdvisory/BundleRequired 给
// 数据包校验与 dbmigrate 用；BundleNone 查的是「明确不参与校验」那部分。
func Tables(bundle BundleTier) []string {
	mu.RLock()
	defer mu.RUnlock()
	var out []string
	for _, s := range specs {
		if s.Bundle == bundle {
			out = append(out, s.Table)
		}
	}
	sort.Strings(out)
	return out
}

// OwnerTables 返回某个件登记的全部表（诊断与迁移分件核对用）。
func OwnerTables(owner string) []Spec {
	owner = strings.TrimSpace(owner)
	mu.RLock()
	defer mu.RUnlock()
	var out []Spec
	for _, s := range specs {
		if s.Owner == owner {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Table < out[j].Table })
	return out
}

// Snapshot 返回当前注册表副本；Restore 把注册表整体换回某份快照。
//
// 这对方法只为**回归测试隔离**而存在：注册表是包级全局状态，用例要登记
// 「必备表缺失」这类会污染其他用例的配置，必须先存后还。业务代码不许调用
// Restore——它会把别的件登记的表一并抹掉，等同于把恢复校验清单清空。
func Snapshot() []Spec {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]Spec, 0, len(specs))
	for _, s := range specs {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Table < out[j].Table })
	return out
}

// Restore 见 Snapshot 的用途说明。传 nil 等于清空注册表（仅测试）。
func Restore(snap []Spec) {
	next := make(map[string]Spec, len(snap))
	for _, s := range snap {
		next[s.Table] = s
	}
	mu.Lock()
	specs = next
	mu.Unlock()
}
