// Package corecheck 用真实 import 图校验底座的分层纪律、纯件洁净度与装配预算。
//
// 为什么需要它：一个 git 仓管几十个包时，「按需使用」完全取决于 import 图会不会烂掉。
// 有人在低层包里 import 高层包，或者往只放常量的包里塞一个框架依赖，聚合入口就会
// 无声变胖，最后退化成「用一个包等于用全部包」（实测：拆之前 core/server 拖 29 件，
// 一个只放业务码常量的包因为挨着 gin 而无法被命令行复用）。靠人工 review 挡不住，
// 所以钉成会红的检查：go test ./... 与 make boundary 都跑。
package corecheck

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// SelfModule 是本仓模块路径。改名时只动这一处 + 目录。
const SelfModule = "github.com/TechFunWay/fungo"

// Pkg 是一个 core 件的治理属性。
type Pkg struct {
	Name string
	// Tier 是层级：0 为纯件（零内部依赖），数字越大越靠上；依赖必须严格向下。
	Tier int
	// Deps 是允许 import 的内部件白名单；nil 表示谁都不许引。
	Deps []string
	// Pure 为真表示纯件：零第三方依赖，命令行与单元测试可以放心引。
	Pure bool
}

// Packages 是全仓件的治理表。Tier 由真实依赖图反推（最长路径），因此每条边严格向下。
var Packages = []Pkg{
	// T0
	{"ai", 0, nil, true},
	{"auth", 0, nil, false},
	{"codes", 0, nil, true},
	{"cryptfield", 0, nil, true},
	{"docx", 0, nil, true},
	{"export", 0, nil, true},
	{"importer", 0, nil, true},
	{"model", 0, nil, true},
	{"money", 0, nil, true},
	{"feature", 0, nil, false},
	{"logger", 0, nil, true},
	{"realtime", 0, nil, false},
	{"recurrence", 0, nil, true},
	{"refuri", 0, nil, true},
	{"version", 0, nil, true},

	// T1
	{"config", 1, []string{"version"}, true},
	{"daemon", 1, []string{"version"}, false},
	{"dbdriver", 1, []string{"logger"}, false},
	{"eventbus", 1, []string{"logger"}, true},
	{"manifest", 1, []string{"version"}, true},
	{"response", 1, []string{"codes"}, false},
	{"scheduler", 1, []string{"logger"}, true},
	{"utils", 1, []string{"export"}, false},
	{"zipx", 1, []string{"export"}, true},

	// T2
	{"dbdriver/drvsqlite", 2, []string{"dbdriver"}, false},
	// 服务型库驱动：按需空白导入，不导入就不进二进制（corecheck 只登记，不代表被链接）。
	{"dbdriver/drvmysql", 2, []string{"dbdriver"}, false},
	{"dbdriver/drvpostgres", 2, []string{"dbdriver"}, false},
	{"upload", 2, []string{"response"}, false},
	{"imagex", 2, nil, false},
	{"xlsx", 2, nil, false},
	{"csvx", 2, nil, false},
	{"lunar", 2, nil, false},

	// T3
	{"database", 3, []string{"model", "dbdriver", "dbdriver/drvsqlite", "logger", "version"}, false},

	// T4
	{"authz", 4, []string{"database", "feature", "model", "logger", "response"}, false},
	{"ical", 4, []string{"database", "model"}, false},
	{"middleware", 4, []string{"auth", "database", "logger", "response"}, false},
	{"security", 4, []string{"auth", "database", "logger", "model", "response"}, false},
	{"sysconfig", 4, []string{"database", "response", "version"}, false},

	// T5
	{"apps", 5, []string{"response", "sysconfig"}, false},
	{"attachment", 5, []string{"database", "export", "model", "response", "upload"}, false},
	{"captcha", 5, []string{"database", "model", "response", "scheduler"}, false},
	{"audit", 5, []string{"database", "logger", "response", "scheduler", "sysconfig", "utils"}, false},
	{"idempotency", 5, []string{"database", "feature", "logger", "model", "response", "scheduler"}, false},
	{"filegc", 5, []string{"database", "logger", "model", "scheduler"}, false},
	{"maintenance", 5, []string{"codes", "feature", "response", "sysconfig"}, false},
	{"notify", 5, []string{"cryptfield", "database", "feature", "logger", "model", "realtime", "response", "scheduler", "sysconfig"}, false},
	{"review", 5, []string{"database", "model"}, false},
	{"share", 5, []string{"database", "feature", "logger", "model", "response", "scheduler"}, false},
	{"space", 5, []string{"authz", "database", "feature", "logger", "model", "response", "sysconfig"}, false},
	{"stats", 5, []string{"feature", "response", "sysconfig", "version"}, false},
	{"tag", 5, []string{"database", "model", "response"}, false},
	{"trash", 5, []string{"feature", "logger", "response", "scheduler", "sysconfig", "utils"}, false},

	// T6
	{"backup", 6, []string{"audit", "config", "database", "dbdriver", "dbdriver/drvsqlite", "feature", "model", "logger", "response", "scheduler", "sysconfig", "version"}, false},
	{"businessconfig", 6, []string{"audit", "database", "feature", "model", "logger", "response", "version"}, false},
	{"iam", 6, []string{"audit", "authz", "database", "feature", "logger", "model", "response", "utils"}, false},
	{"qrcode", 6, []string{"apps", "database", "logger", "model", "response", "scheduler", "sysconfig", "utils"}, false},
	{"search", 6, []string{"apps", "feature", "logger", "refuri", "response", "utils"}, false},
	{"timeline", 6, []string{"database", "eventbus", "feature", "model", "logger", "response", "scheduler", "space", "sysconfig"}, false},
	{"migrate", 6, []string{"database", "dbdriver", "feature", "logger", "model", "response"}, false},
	{"menu", 6, []string{"apps", "authz", "logger", "response", "sysconfig"}, false},
	{"task", 6, []string{"database", "feature", "logger", "model", "response", "scheduler"}, false},
	{"update", 6, []string{"audit", "config", "database", "feature", "logger", "model", "response", "scheduler", "sysconfig", "version"}, false},
	{"user", 6, []string{"audit", "auth", "database", "feature", "logger", "model", "response", "scheduler", "sysconfig", "utils"}, false},

	// T7
	// preset 是「一行开关」聚合包：只允许空白导入，本身不导其他东西。
	// 治理收编它们，preset 想多装件时会强制在这里登记依赖边。
	{"preset/standard", 7, []string{"authz", "backup", "businessconfig", "notify", "search", "space", "stats", "task", "timeline", "update"}, false},
	{"preset/dbswitch", 7, []string{"migrate", "dbdriver/drvmysql", "dbdriver/drvpostgres"}, false},
	{"server", 7, []string{"apps", "audit", "auth", "config", "database", "feature", "logger", "menu", "middleware", "model", "realtime", "response", "scheduler", "security", "sysconfig", "upload", "user", "version"}, false},
}

// OptionalFeatures 是可插拔件名单：core/server 直接 import 其中任何一个都算违规。
var OptionalFeatures = []string{"authz", "backup", "businessconfig", "eventbus", "iam", "idempotency", "maintenance", "migrate", "notify", "search", "share", "space", "stats", "task", "timeline", "trash", "update"}

// Budget 是装配预算。数字来自实测，调上限必须同时写理由。
type budget struct {
	// MaxServerKits：import core/server 会拉进的 core 件上限（实测 27：menu 与 authz
	// 常驻——导航要按当前用户能力过滤，不能再让每个应用各写一套）。
	MaxServerKits int
	// MaxServerThirdParty：同一路径的第三方包上限（实测约 136，大头是 gin 自带的
	// validator/quic/bson，不是我们自己引的）。这条防的是新引一个重依赖。
	MaxServerThirdParty int
	// MaxPresetKits：preset/standard（标准全家桶）的上限（实测 28）。
	// 装配件与全家桶之间的差值，就是「按需」真正省下来的部分。
	MaxPresetKits       int
	MaxPresetThirdParty int
	TierNames           map[int]string
}

var Budget = budget{
	MaxServerKits:       27,
	MaxServerThirdParty: 150,
	MaxPresetKits:       32,
	MaxPresetThirdParty: 150,
	TierNames: map[int]string{
		0: "无内部依赖件",
		1: "驱动能力层",
		2: "驱动实现",
		3: "底座基础件",
		4: "平台服务件",
		5: "领域能力件",
		6: "业务与聚合件",
		7: "装配件"},
}

// Problem 是一条治理违规。
type Problem struct {
	Pkg    string
	Reason string
}

// LoadImports 在给定仓库根目录下用 go list 读每个 core 件的直接内部 import。
//
// 返回 key 是件名（core/ 后那一段），value 是它 import 的内部件；指向 cmd/ 或
// examples/ 的 import 以 "!outside:路径" 形式混在里面，由 Check 报错。
// 失败语义：go list 跑不动就返回错误——拿不到真数据时绝不假装全绿。
func LoadImports(root string) (map[string][]string, error) {
	cmd := exec.Command("go", "list", "-f", "{{.ImportPath}}\t{{join .Imports \" \"}}", "./core/...", "./preset/...")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list 失败：%w（root=%s，确认目录与 GOCACHE 可用）", err, root)
	}
	deps := map[string][]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		parts := strings.SplitN(line, "\t", 2)
		if len(parts) != 2 || !strings.HasPrefix(parts[0], SelfModule+"/") {
			continue
		}
		self := strings.TrimPrefix(parts[0], SelfModule+"/")
		if !strings.HasPrefix(self, "core/") && !strings.HasPrefix(self, "preset/") {
			continue // cmd/ 与仓内其他包不纳入件治理
		}
		self = strings.TrimPrefix(self, "core/")
		if _, ok := deps[self]; !ok {
			deps[self] = nil
		}
		for _, imp := range strings.Fields(parts[1]) {
			switch {
			case strings.HasPrefix(imp, SelfModule+"/core/") || strings.HasPrefix(imp, SelfModule+"/preset/"):
				to := strings.TrimPrefix(strings.TrimPrefix(imp, SelfModule+"/"), "core/")
				if to != self {
					deps[self] = append(deps[self], to)
				}
			case strings.HasPrefix(imp, SelfModule+"/"):
				deps[self] = append(deps[self], "!outside:"+imp)
			}
		}
	}
	return deps, nil
}

// KitsCount 数某入口传递依赖里的 core 件个数。
func KitsCount(root, target string) (int, error) {
	return countLines(root, target, SelfModule+"/core/", true)
}

// ThirdPartyCount 数某入口传递依赖里的第三方包个数（路径含点即视为第三方）。
func ThirdPartyCount(root, target string) (int, error) {
	return countLines(root, target, "", false)
}

func countLines(root, target, prefix string, exactPrefix bool) (int, error) {
	cmd := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}", target)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return 0, fmt.Errorf("go list -deps %s 失败：%w", target, err)
	}
	seen := map[string]bool{}
	for _, line := range strings.Fields(string(out)) {
		if exactPrefix {
			if strings.HasPrefix(line, prefix) {
				seen[line] = true
			}
			continue
		}
		if !strings.Contains(line, ".") || strings.HasPrefix(line, SelfModule) || strings.HasPrefix(line, "vendor/") {
			continue
		}
		seen[line] = true
	}
	return len(seen), nil
}

// ReadCoreSources 读 core/ 下的 .go 源码，key 是相对 core/ 的路径（如 "space/routes.go"）。
// 失败语义：单个文件读不到就跳过（坏文件不该让整个门禁崩），但一个都没读到就报错——
// 「扫了个空目录」被当成全绿是最危险的假安全。
func ReadCoreSources(root string) (map[string]string, error) {
	out := map[string]string{}
	base := filepath.Join(root, "core")
	err := filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil
		}
		rel, relErr := filepath.Rel(base, path)
		if relErr == nil {
			out[filepath.ToSlash(rel)] = string(data)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("core/ 下没读到任何 go 文件：%s", base)
	}
	return out, nil
}

// Check 跑依赖方向、白名单与「装配件不认识可插拔件」三条规则，一次返回全部违规。
func Check(deps map[string][]string) []Problem {
	spec := map[string]Pkg{}
	for _, item := range Packages {
		spec[item.Name] = item
	}
	var problems []Problem
	add := func(pkg, reason string) {
		problems = append(problems, Problem{Pkg: pkg, Reason: reason})
	}

	names := make([]string, 0, len(deps))
	for name := range deps {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		self, known := spec[name]
		if !known {
			add(name, "core 下出现了未登记的件（先在治理表里定层级与依赖白名单）")
			continue
		}
		for _, to := range deps[name] {
			if strings.HasPrefix(to, "!outside:") {
				add(name, fmt.Sprintf("import 了仓内非 core 代码 %s：core 件一律不许 import 示例或应用", strings.TrimPrefix(to, "!outside:")))
				continue
			}
			dep, ok := spec[to]
			if !ok {
				add(name, fmt.Sprintf("import 了未登记的内部件 core/%s", to))
				continue
			}
			if dep.Tier >= self.Tier {
				add(name, fmt.Sprintf("core/%s 是 T%d，不比本件(T%d)更底层：依赖必须严格向下", to, dep.Tier, self.Tier))
			}
			if !contains(self.Deps, to) {
				add(name, fmt.Sprintf("core/%s 不在本件依赖白名单里（新增内部依赖要显式登记，默认拒绝）", to))
			}
			if self.Pure && !dep.Pure {
				add(name, fmt.Sprintf("纯件不得依赖非纯件 core/%s", to))
			}
		}
		if name == "server" {
			for _, optional := range OptionalFeatures {
				if contains(deps["server"], optional) {
					add(name, fmt.Sprintf("直接 import 了可插拔件 core/%s：应用只要起服务就被拖着链接它，按需失效", optional))
				}
			}
		}
	}

	for _, item := range Packages {
		if _, ok := deps[item.Name]; !ok {
			add(item.Name, "治理表登记了这个件，但 go list 没找到（被删或改名，治理表要同步）")
		}
	}
	return problems
}

// PureThirdPartyHits 检查纯件是否引入了第三方依赖。
//
// 纯件的定义是「零第三方依赖」，判定口径是 import 路径含点（域名）——标准库路径
// 永远不含点，第三方一定含点，本仓路径单独排除。不用白名单是因为白名单会漏。
//
// 这条为什么值得单独钉：单仓按需的地板价由第三方决定，不是由件数决定。一个只放
// 常量的包一旦 import gin，所有需要这份常量的地方（命令行、单元测试、别的库）
// 都要背上整套 HTTP 框架——本轮就是因此把业务码从 core/response 拆到 core/codes、
// 把 CSV 纯逻辑从 core/utils 拆到 core/export。
func PureThirdPartyHits(files map[string]string) []Problem {
	pure := map[string]bool{}
	for _, item := range Packages {
		if item.Pure {
			pure[item.Name] = true
		}
	}
	var out []Problem
	for _, path := range sortedKeys(files) {
		pkg := path
		if i := strings.Index(path, "/"); i >= 0 {
			pkg = path[:i]
		}
		if !pure[pkg] || strings.HasSuffix(path, "_test.go") {
			continue
		}
		inBlock := false
		lines := strings.Split(files[path], "\n")
		for i, raw := range lines {
			trimmed := strings.TrimSpace(raw)
			switch {
			case trimmed == "import (":
				inBlock = true
				continue
			case inBlock && trimmed == ")":
				inBlock = false
				continue
			case inBlock:
				if p := importPathOf(trimmed); p != "" && isThirdParty(p) {
					out = append(out, Problem{Pkg: fmt.Sprintf("%s:%d", path, i+1), Reason: "纯件不得引入第三方依赖 " + p})
				}
			case !inBlock && strings.HasPrefix(trimmed, "import "):
				if p := importPathOf(trimmed); p != "" && isThirdParty(p) {
					out = append(out, Problem{Pkg: fmt.Sprintf("%s:%d", path, i+1), Reason: "纯件不得引入第三方依赖 " + p})
				}
			}
		}
	}
	return out
}

// importPathOf 从 `alias "path"` 或 `"path"` 里取出 import 路径。
func importPathOf(line string) string {
	quote := string([]byte{34}) // 双引号：避免在这行再套一层转义
	first := strings.Index(line, quote)
	last := strings.LastIndex(line, quote)
	if first < 0 || last <= first {
		return ""
	}
	return line[first+1 : last]
}

// isThirdParty 判定 import 路径是否第三方：含点、且不属于本仓。
func isThirdParty(importPath string) bool {
	if !strings.Contains(importPath, ".") {
		return false
	}
	return importPath != SelfModule && !strings.HasPrefix(importPath, SelfModule+"/")
}

// rawCodePattern 匹配裸写的底座业务码 1001–1008。前后排除数字/字母/点，
// 这样 response.CodeNotFound 这类常量引用不会误报。
var rawCodePattern = regexp.MustCompile("(?:^|[^0-9A-Za-z_.])(100[1-8])(?:$|[^0-9A-Za-z])")

// RawBusinessCodeHits 扫 core 源码里裸写的业务码。唯一真源是 core/codes，
// 别处再写裸数字就会与「1001–1099 归底座、应用从 2001 起」的分段口径漂移。
func RawBusinessCodeHits(files map[string]string) []Problem {
	var out []Problem
	for _, path := range sortedKeys(files) {
		if strings.HasSuffix(path, "_test.go") || strings.HasPrefix(path, "codes/") || strings.HasPrefix(path, "response/") {
			continue
		}
		for i, raw := range strings.Split(files[path], "\n") {
			trimmed := strings.TrimSpace(raw)
			if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "*") {
				continue
			}
			if m := rawCodePattern.FindStringSubmatch(trimmed); m != nil {
				out = append(out, Problem{Pkg: fmt.Sprintf("%s:%d", path, i+1),
					Reason: "裸写底座业务码 " + m[1] + "，请引用 core/codes 的常量"})
			}
		}
	}
	return out
}

// DialectLiterals 是"只对某一个数据库成立"的字面量。
//
// 它们只许出现在 core/dbdriver/ 下面（驱动实现），或者出现在同时**声明了例外理由**的文件里
// （见 dialectExceptions）。理由：本轮改名与驱动拆分过程中，光是 backup 一个包就有
// VACUUM INTO、wal_checkpoint、sqlite_master、PRAGMA table_info 四类方言语句散在外层，
// 换库时必须逐个找——找漏一个就是运行时 SQL 报错。散在业务件里的写法一律拦掉。
var DialectLiterals = []string{"VACUUM INTO", "PRAGMA ", "sqlite_master", "journal_mode(", "busy_timeout(", "AUTOINCREMENT", "wal_checkpoint"}

// dialectExceptions 是允许带方言字面量的文件与理由。加一条要写清把关机制在哪，
// 没有理由的例外等于没有门禁。
var dialectExceptions = map[string]string{
	"search/fts5.go":         "可选后端：默认不注册、只在显式构造 FTS5Backend 且驱动带 fts5 时生效；方言 SQL 是为将来上线预留的骨架（见文件头上线步骤）",
	"search/fts5_test.go":    "同上（测试文件）",
	"backup/dbfile_guard.go": "只查能力位，不写方言语句",
	// 这三处是"检查一个刚从磁盘打开的库文件"，而只有文件型库才有库文件这个对象；
	// 入口已被 requireDatabaseFile 的 DatabaseFile 能力闸挡住，非文件库根本走不进来。
	// 新驱动要支持整目录数据包，得先在 cmd/dbmigrate 落逻辑导出，再回来消掉这两条例外。
	"backup/bundle.go":           "文件库专属的主库自检与表计数；入口有 DatabaseFile 能力闸",
	"backup/bundle_reference.go": "文件库专属的引用核对；入口有 DatabaseFile 能力闸",
	"backup/upload.go":           "上传文件的 SQLite 头/完整性校验（家族规范只接受 .db）",
}

// stripComments 去掉行注释与块注释：文档注释里提"PRAGMA"、"sqlite_master"是解释口径，
// 不是散落的方言代码。不分注释就扫会有一堆假阳性，假阳性一多，真违规就被淹掉了。
func stripComments(src string) string {
	lines := strings.Split(src, "\n")
	inBlock := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		switch {
		case inBlock:
			if strings.Contains(trimmed, "*/") {
				inBlock = false
			}
			lines[i] = ""
		case strings.HasPrefix(trimmed, "/*"):
			inBlock = !strings.Contains(trimmed, "*/")
			lines[i] = ""
		case strings.HasPrefix(trimmed, "//"), strings.HasPrefix(trimmed, "*"):
			lines[i] = ""
		default:
			if idx := strings.Index(line, "//"); idx >= 0 {
				lines[i] = line[:idx]
			}
		}
	}
	return strings.Join(lines, "\n")
}

// DialectLiteralHits 扫出散落在驱动层之外的方言字面量。
func DialectLiteralHits(files map[string]string) []Problem {
	var out []Problem
	for _, path := range sortedKeys(files) {
		if strings.HasSuffix(path, "_test.go") || strings.HasPrefix(path, "dbdriver/") {
			continue
		}
		if _, ok := dialectExceptions[path]; ok {
			continue
		}
		lower := strings.ToLower(stripComments(files[path]))
		for _, literal := range DialectLiterals {
			if strings.Contains(lower, strings.ToLower(literal)) {
				out = append(out, Problem{Pkg: path, Reason: "出现方言字面量 " + literal + "，只能写在 core/dbdriver/ 下或登记例外理由"})
			}
		}
	}
	return out
}

// sqlCallPattern 匹配 Where/Raw/Exec/Order/Pluck/Delete/Update/Select 的字符串实参开头。
var sqlCallPattern = regexp.MustCompile(`(Where|Raw|Exec|Order|Pluck|Delete|Update|Select)\(` + string([]byte{34}) + `([^` + string([]byte{34}) + `]*)`)

// reservedColumnPattern 匹配 SQL 片段里把 key/value 当裸列名用的写法（后跟 = 或 IN）。
var reservedColumnPattern = regexp.MustCompile(`(?i)(^|[^_a-z])(key|value)\s*(=|\bIN\b)`)

// ReservedColumnHits 扫「字符串 SQL 里裸写 MySQL 保留字列名 / 用反引号包列名」的代码。
//
// 为什么要钉：这两类写法都是本轮 MySQL/PG 真机实测炸出来的——
// ① db.Where("user_id = ? AND key = ?", ...) 在 MySQL 直接 Error 1064（key 是保留字）；
// ② db.Where("`key` = ?", ...) 反引号只有 MySQL/SQLite 认，PostgreSQL 必炸。
// 跨方言的正确写法是 map/struct 条件，GORM 会按方言自动加引号。
// 例外只有 core/dbdriver/ 下面（方言本来就该写在那一层）。
func ReservedColumnHits(files map[string]string) []Problem {
	var out []Problem
	for _, path := range sortedKeys(files) {
		if strings.HasSuffix(path, "_test.go") || strings.HasPrefix(path, "dbdriver/") {
			continue
		}
		code := stripComments(files[path])
		for i, line := range strings.Split(code, "\n") {
			for _, m := range sqlCallPattern.FindAllStringSubmatch(line, -1) {
				sqlText := m[2]
				if !strings.Contains(strings.ToLower(sqlText), "key") && !strings.Contains(strings.ToLower(sqlText), "value") && !strings.Contains(sqlText, string([]byte{96})) {
					continue
				}
				if reservedColumnPattern.MatchString(sqlText) {
					out = append(out, Problem{Pkg: fmt.Sprintf("%s:%d", path, i+1),
						Reason: "SQL 字符串里裸写保留字列名 key/value（MySQL 1064）；改用 map 条件让 GORM 按方言转义"})
				}
				if strings.Contains(sqlText, string([]byte{96})) {
					out = append(out, Problem{Pkg: fmt.Sprintf("%s:%d", path, i+1),
						Reason: "SQL 字符串里用反引号包列名（PostgreSQL 不认）；改用 map 条件让 GORM 按方言转义"})
				}
			}
		}
	}
	return out
}

// Report 输出人类可读的分层与预算表（make boundary）。
func Report(serverKits, serverThird, presetKits, presetThird int) string {
	byTier := map[int][]string{}
	for _, item := range Packages {
		byTier[item.Tier] = append(byTier[item.Tier], item.Name)
	}
	var b strings.Builder
	for tier := 0; tier <= MaxTier(); tier++ {
		list := byTier[tier]
		sort.Strings(list)
		fmt.Fprintf(&b, "T%d %-12s %2d 件  %s\n", tier, Budget.TierNames[tier], len(list), strings.Join(list, " · "))
	}
	fmt.Fprintf(&b, "\n装配预算\n  core/server     %2d 件 / 第三方 %3d 个（上限 %d / %d）\n", serverKits, serverThird, Budget.MaxServerKits, Budget.MaxServerThirdParty)
	fmt.Fprintf(&b, "  preset/standard %2d 件 / 第三方 %3d 个（上限 %d / %d）\n", presetKits, presetThird, Budget.MaxPresetKits, Budget.MaxPresetThirdParty)
	return b.String()
}

// BudgetProblems 把装配预算超限转成治理问题。Report 只打印数字，
// 真正让 make boundary 失败要靠这里；测试与命令共用同一口径，避免两套阈值。
func BudgetProblems(serverKits, serverThird, presetKits, presetThird int) []Problem {
	var out []Problem
	check := func(pkg, what string, got, max int) {
		if got > max {
			out = append(out, Problem{
				Pkg:    pkg,
				Reason: fmt.Sprintf("%s %d，超过装配预算上限 %d", what, got, max),
			})
		}
	}
	check("server", "core 件", serverKits, Budget.MaxServerKits)
	check("server", "第三方包", serverThird, Budget.MaxServerThirdParty)
	check("preset/standard", "core 件", presetKits, Budget.MaxPresetKits)
	check("preset/standard", "第三方包", presetThird, Budget.MaxPresetThirdParty)
	return out
}

// MaxTier 返回治理表里最深的一层（报告与测试按它循环，加层不用改代码）。
func MaxTier() int {
	max := 0
	for _, item := range Packages {
		if item.Tier > max {
			max = item.Tier
		}
	}
	return max
}

// TierOf 查件层级；未登记返回 -1。
func TierOf(name string) int {
	for _, item := range Packages {
		if item.Name == name {
			return item.Tier
		}
	}
	return -1
}

// PurePackages 返回纯件名单。
func PurePackages() []string {
	var out []string
	for _, item := range Packages {
		if item.Pure {
			out = append(out, item.Name)
		}
	}
	sort.Strings(out)
	return out
}

func contains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
