// layering_test.go：守住底座的依赖分层与两条硬规矩——
//  1. 本包只许 import 更下层的 kit 包（L0/L1）与 apps（L2，读停用快照），
//     绝不 import kit/server，也不 import 任何应用代码；
//  2. 包级变量与 init() 不许读 version.Ident（应用身份必须调用时解析）。
//
// 这两条靠人肉 review 一定会退化，所以钉成测试。
package search

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// importQuote 是源码里的双引号字符（用变量而不是字面量，省得满屏转义看花眼）。
const importQuote = `"`

// allowedKits 是允许出现在生产文件里的 kit 包（向下依赖 + apps 的停用快照）。
var allowedKits = map[string]bool{
	"apps":     true, // 读停用快照（设计 1.5 硬要求）
	"database": true, // L1
	"logger":   true, // L0
	"refuri":   true, // L0，补搜索结果跳转地址
	"response": true, // L0，统一响应与业务码
	"utils":    true, // L0，参数解析
}

// forbiddenKits 是明确不许出现的依赖（向上、同层业务件、认证件）。
var forbiddenKits = map[string]string{
	"server":     "L3 装配层，只能被它 import",
	"space":      "同层件不得互 import；可见性判定留在各模块的 Visible 里",
	"authz":      "底座不猜权限",
	"auth":       "底座不猜权限",
	"middleware": "本件只从上下文取值，不需要认证件",
	"notify":     "同层件不得互 import",
	"eventbus":   "同层件不得互 import",
	"config":     "本件不读启动配置",
	"manifest":   "本件不读应用清单",
	"sysconfig":  "本件不读系统配置（阈值走调用参数）",
}

// productionFiles 返回生产代码文件（排除 _test.go）。
func productionFiles(t testing.TB) []string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("扫文件: %v", err)
	}
	out := make([]string, 0, len(files))
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue // 测试允许借 database.InitDB 等，不算生产依赖
		}
		out = append(out, f)
	}
	sort.Strings(out)
	return out
}

// TestImportsRespectLayering 逐文件扫 import 行，检查依赖方向。
func TestImportsRespectLayering(t *testing.T) {
	seen := map[string]bool{}
	for _, name := range productionFiles(t) {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("读 %s: %v", name, err)
		}
		for _, line := range strings.Split(string(raw), "\n") {
			trimmed := strings.TrimSpace(line)
			if !strings.HasPrefix(trimmed, importQuote+"github.com/TechFunWay/appforge/") {
				continue
			}
			path := strings.Trim(trimmed, importQuote)
			const head = "github.com/TechFunWay/appforge/"
			if !strings.HasPrefix(path, head) {
				continue
			}
			rest := strings.TrimPrefix(path, head)
			if !strings.HasPrefix(rest, "kit/") {
				t.Errorf("%s import 了应用/示例代码 %s（kit 不许 import 应用）", name, rest)
				continue
			}
			pkg := strings.TrimPrefix(rest, "kit/")
			seen[pkg] = true
			if why, bad := forbiddenKits[pkg]; bad {
				t.Errorf("%s import kit/%s 违反分层：%s", name, pkg, why)
			}
			if !allowedKits[pkg] {
				t.Errorf("%s import kit/%s 不在允许清单里（新增依赖要先按 AGENTS.md 对号入座）", name, pkg)
			}
		}
	}
	if !seen["apps"] {
		t.Error("本件必须依赖 kit/apps，否则挡不住被停用模块的结果")
	}
	if !seen["response"] {
		t.Error("HTTP 面必须走 kit/response，业务码不许写裸数字")
	}
}

// TestNoIdentityReadAtPackageLevel 验第 2 条硬规矩：不许有 init()，
// 也不许读 version.Ident。
//
// 底座踩过这个坑（kit/sysconfig 的 DefaultFunc 就是为此而生）：包 init() 早于
// 应用 main() 里的 version.Configure，那时读到的身份是占位值，会把错表名写进库。
// 本件的表名一律由调用方用 Table/TableFunc 传进来，自己不碰身份。
func TestNoIdentityReadAtPackageLevel(t *testing.T) {
	for _, name := range productionFiles(t) {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("读 %s: %v", name, err)
		}
		text := string(raw)
		if strings.Contains(text, "func init()") {
			t.Errorf("%s 有 init()：本件不要注册型副作用，源一律由模块显式 Register", name)
		}
		// 注释里提 version.Ident 是允许的（doc.go 要解释底座规矩），只看真实代码行。
		for _, line := range strings.Split(text, "\n") {
			c := strings.TrimSpace(line)
			if c == "" || strings.HasPrefix(c, "//") || strings.HasPrefix(c, "*") {
				continue
			}
			if strings.Contains(c, "version.Ident") || strings.Contains(c, "kit/version") {
				t.Errorf("%s 碰了应用身份：%s（表名一律由调用方用 Table/TableFunc 传进来）", name, c)
			}
		}
	}
}

// TestNoHardcodedBusinessCode 验业务码都来自 kit/response，不许写裸数字。
func TestNoHardcodedBusinessCode(t *testing.T) {
	for _, name := range productionFiles(t) {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("读 %s: %v", name, err)
		}
		for i, line := range strings.Split(string(raw), "\n") {
			c := strings.TrimSpace(line)
			if strings.HasPrefix(c, "//") {
				continue
			}
			// 1001..1099 是底座保留段，出现数字字面量就是裸码（应引 kit/response 常量）。
			for _, seg := range []string{"1004", "1005", "1006", "1007"} {
				if strings.Contains(c, seg) && !strings.Contains(c, "response.Code") {
					t.Errorf("%s:%d 出现裸业务码 %s：%s", name, i+1, seg, c)
				}
			}
		}
	}
}
