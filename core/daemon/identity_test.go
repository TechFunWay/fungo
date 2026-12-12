package daemon

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/TechFunWay/appforge/core/version"
)

// 测试身份：本包所有派生名都由它来，既验证「应用注入什么就得到什么」，
// 也顺带证明包里没有写死任何应用名与端口。
const (
	testAppName     = "daemon-test-app"
	testDisplayName = "守护测试应用"
	testDefaultPort = 18210
)

// TestMain 在跑用例之前注入一次身份，模拟应用 main() 里的 manifest.Inject。
// 这也是底座要求的顺序：包 init() 先跑、应用后注入，所以包里的身份默认值
// 必须等到调用时才解析（见 identity.go 与 TestIdentityDefaultsResolveAtCallTime）。
func TestMain(m *testing.M) {
	version.Configure(version.Identity{
		Name:        testAppName,
		DisplayName: testDisplayName,
		DefaultPort: testDefaultPort,
	})
	os.Exit(m.Run())
}

// withIdentity 临时换一份身份，用例结束自动复原，免得污染其他用例。
func withIdentity(t *testing.T, i version.Identity) {
	t.Helper()
	savedIdent := version.Ident
	savedAppName := version.AppName
	t.Cleanup(func() {
		version.Ident = savedIdent
		version.AppName = savedAppName
	})
	version.Configure(i)
}

// TestIdentityDerivedNames 确认派生名与配置文件、PID、日志路径的规格：
// <数据目录>/<应用名>.pid、<应用名>.config.json、<数据目录>/logs/service.log。
func TestIdentityDerivedNames(t *testing.T) {
	if got := AppName(); got != testAppName {
		t.Fatalf("AppName()=%q want %q", got, testAppName)
	}
	if got := DisplayName(); got != testDisplayName {
		t.Fatalf("DisplayName()=%q want %q", got, testDisplayName)
	}
	if got := DefaultPort(); got != testDefaultPort {
		t.Fatalf("DefaultPort()=%d want %d", got, testDefaultPort)
	}
	if got := ConfigFileName(); got != testAppName+".config.json" {
		t.Fatalf("ConfigFileName()=%q", got)
	}
	if got := PIDFileName(); got != testAppName+".pid" {
		t.Fatalf("PIDFileName()=%q", got)
	}
	cfg := Config{DataDir: filepath.Join(string(filepath.Separator), "tmp", "kit-daemon")}
	if got, want := PIDPath(cfg), filepath.Join(cfg.DataDir, testAppName+".pid"); got != want {
		t.Fatalf("PIDPath()=%q want %q", got, want)
	}
	if got, want := LogPath(cfg), filepath.Join(cfg.DataDir, "logs", "service.log"); got != want {
		t.Fatalf("LogPath()=%q want %q", got, want)
	}
	if got, want := LogDir(cfg), filepath.Join(cfg.DataDir, "logs"); got != want {
		t.Fatalf("LogDir()=%q want %q", got, want)
	}
}

// TestIdentityDefaultsResolveAtCallTime 是「延迟解析」的核心回归：
// 注入新身份之后，所有派生名与默认路径必须立刻跟着变。
// 只要包里有任何一处把身份缓存进包级变量或 sync.Once，这个用例就会红。
func TestIdentityDefaultsResolveAtCallTime(t *testing.T) {
	const lateName = "later-injected-app"
	const latePort = 19999
	withIdentity(t, version.Identity{Name: lateName, DisplayName: "后注入的应用", DefaultPort: latePort})
	if got := AppName(); got != lateName {
		t.Fatalf("注入后 AppName()=%q want %q", got, lateName)
	}
	if got := ConfigFileName(); got != lateName+".config.json" {
		t.Fatalf("注入后 ConfigFileName()=%q", got)
	}
	if got := PIDFileName(); got != lateName+".pid" {
		t.Fatalf("注入后 PIDFileName()=%q", got)
	}
	if got := DefaultPort(); got != latePort {
		t.Fatalf("注入后 DefaultPort()=%d want %d", got, latePort)
	}
	if got, want := DisplayName(), "后注入的应用"; got != want {
		t.Fatalf("注入后 DisplayName()=%q want %q", got, want)
	}
	cfg := Config{DataDir: t.TempDir()}
	if !strings.HasSuffix(PIDPath(cfg), lateName+".pid") {
		t.Fatalf("注入后 PIDPath 仍是旧身份：%s", PIDPath(cfg))
	}
	if !strings.HasSuffix(DefaultConfigPath(), lateName+".config.json") {
		t.Fatalf("注入后 DefaultConfigPath 仍是旧身份：%s", DefaultConfigPath())
	}
}

// TestIdentityFallbacks 确认身份残缺时的回退链：显示名回退应用名、
// 应用名回退 version.AppName（ldflags 注入的那份）、端口回退底座兜底值。
func TestIdentityFallbacks(t *testing.T) {
	withIdentity(t, version.Identity{Name: "name-only-app"})
	if got := DisplayName(); got != "name-only-app" {
		t.Fatalf("显示名没回退到应用名：%q", got)
	}
	// Configure 只覆盖非零字段，要演「应用没给端口」必须把身份里的端口清零。
	version.Ident.DefaultPort = 0
	if got := DefaultPort(); got != 8080 {
		t.Fatalf("端口没回退到底座兜底值：%d", got)
	}
	if got := (Config{Port: DefaultPort(), DataDir: "data", WebDir: "www"}).Args(); !strings.Contains(strings.Join(got, " "), "-port 8080") {
		t.Fatalf("默认端口应进 Args：%v", got)
	}

	withIdentity(t, version.Identity{DisplayName: "只给了显示名"})
	version.Ident.Name = ""
	version.AppName = "ldflags-app"
	if got := AppName(); got != "ldflags-app" {
		t.Fatalf("应用名没回退到 version.AppName：%q", got)
	}
	if got := ConfigFileName(); got != "ldflags-app.config.json" {
		t.Fatalf("配置文件名没跟着回退：%q", got)
	}

	version.AppName = "   "
	if got := AppName(); got != "app" {
		t.Fatalf("两份身份都空时应给中性兜底词：%q", got)
	}
}

// TestDefaultConfigPathPrefersCurrentDir 覆盖默认路径的优先级：
// 当前目录已有配置文件就用它的绝对路径，方便用户在哪跑就在哪读配置。
func TestDefaultConfigPathPrefersCurrentDir(t *testing.T) {
	dir := t.TempDir()
	name := ConfigFileName()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	if got, want := DefaultConfigPath(), filepath.Join(dir, name); got != want {
		t.Fatalf("DefaultConfigPath()=%q want %q", got, want)
	}

	// 当前目录没有配置文件时，退到可执行文件同级目录（文件名必须还是 <应用名>.config.json）。
	empty := t.TempDir()
	t.Chdir(empty)
	if got := DefaultConfigPath(); filepath.Base(got) != name {
		t.Fatalf("默认路径文件名应为 %s，实得 %s", name, got)
	}
}

// TestResolveConfigPathKeepsConfigOptional 是「配置文件路径可选」的口径：
// 不传、传空串、传空白都用默认路径；传了非空就用它。
func TestResolveConfigPathKeepsConfigOptional(t *testing.T) {
	if got := ResolveConfigPath(); got != DefaultConfigPath() {
		t.Fatalf("不传路径应回退默认：%q != %q", got, DefaultConfigPath())
	}
	if got := ResolveConfigPath(""); got != DefaultConfigPath() {
		t.Fatalf("传空串应回退默认：%q", got)
	}
	if got := ResolveConfigPath("  ", "/tmp/kit-daemon-a.json"); got != "/tmp/kit-daemon-a.json" {
		t.Fatalf("应取第一个非空路径：%q", got)
	}
}

// TestCommandNameMatchesExecutable 确认提示语里的命令名来自可执行文件，
// 这样「以后运行：<命令> start」在 Windows 上带 .exe、在 Linux 上带真名，不会写死。
func TestCommandNameMatchesExecutable(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Skip("拿不到可执行文件路径：", err)
	}
	if got, want := CommandName(), filepath.Base(exe); got != want {
		t.Fatalf("CommandName()=%q want %q", got, want)
	}
}

// TestNoHardcodedIdentity 守卫用例：公共包里不许出现任何具体应用的名字与端口。
// 参考实现是从两个应用各自复制一份，移植到底座时必须换成身份派生。
func TestNoHardcodedIdentity(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	banned := []string{"rental", "reminders", "8906", "8910"}
	checked := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		checked++
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, word := range banned {
			if strings.Contains(string(data), word) {
				t.Errorf("%s 里出现了具体应用身份 %q，必须改成 version.Ident 派生", file, word)
			}
		}
	}
	if checked < 6 {
		t.Fatalf("只检查了 %d 个源文件，包结构可能被改坏了", checked)
	}
}

// TestNoIdentityInPackageVarInitializers 守卫用例：包级变量初始化早于应用注入身份，
// 所以禁止 var x = AppName() + ... 这类写法，一律走函数在调用时解析。
func TestNoIdentityInPackageVarInitializers(t *testing.T) {
	earlyDefault := regexp.MustCompile(`(?m)^var\s+\w+.*=.*(AppName|DisplayName|DefaultPort|ConfigFileName|PIDFileName|DefaultConfigPath)\(`)
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if hit := earlyDefault.FindString(string(data)); hit != "" {
			t.Errorf("%s 在包级变量里读了应用身份，必须改成函数延迟解析：%s", file, hit)
		}
	}
}
