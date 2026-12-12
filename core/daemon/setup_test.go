package daemon

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// TestPromptIntAndBool 交互输入解析：非法值要重新问，不能把 0 或 70000 当端口收下。
func TestPromptIntAndBool(t *testing.T) {
	reader := strings.NewReader("0\n70000\n1234\n")
	if got := promptInt(readerFor(reader), "监听端口", testDefaultPort); got != 1234 {
		t.Fatalf("promptInt=%d", got)
	}
	boolReader := strings.NewReader("maybe\nn\n")
	if promptBool(readerFor(boolReader), "是否", true) {
		t.Fatal("promptBool should be false")
	}
}

// TestPromptKeepsDefaultsOnEnter 直接回车必须逐项取默认值 —— 小白用户一路回车就能配好。
func TestPromptKeepsDefaultsOnEnter(t *testing.T) {
	base := wizardValues{
		host: DefaultHost, port: testDefaultPort, dataDir: "./data", webDir: "./www",
		logMode: DefaultLogMode, rateLimit: DefaultRateLimit, corsOrigin: DefaultCORSOrigin,
		logRetentionDays: DefaultLogRetentionDays, start: true, openBrowser: DefaultOpenBrowser(),
	}
	var v wizardValues
	answers := strings.Repeat("\n", 24)
	captureStdout(t, func() {
		v = runWizard(readerFor(strings.NewReader(answers)), base, true, true)
	})
	if v.host != DefaultHost || v.port != testDefaultPort || v.dataDir != "./data" || v.webDir != "./www" {
		t.Fatalf("网络与目录默认值被改坏：%#v", v)
	}
	if v.uploadDir != filepath.Join("./data", "uploads") {
		t.Fatalf("上传目录默认值应为 <数据目录>/uploads：%q", v.uploadDir)
	}
	if v.logMode != DefaultLogMode || v.rateLimit != DefaultRateLimit || v.corsOrigin != DefaultCORSOrigin {
		t.Fatalf("日志/限流/跨域默认值被改坏：%#v", v)
	}
	if v.logRetentionDays != DefaultLogRetentionDays || v.disableStats {
		t.Fatalf("保留天数/统计开关默认值被改坏：%#v", v)
	}
	if !v.start {
		t.Fatal("后台启动必须默认 Y")
	}
	if v.openBrowser != DefaultOpenBrowser() {
		t.Fatalf("打开浏览器默认值应与平台一致：%v vs %v", v.openBrowser, DefaultOpenBrowser())
	}
}

// TestWizardCollectsCustomAnswers 逐项输入非默认值，每一项都要被收下，
// 覆盖 rate_limit / cors_origin / log_retention_days / disable_stats 这四个
// 参考实现里没问、只在配置文件中写死的项目。
func TestWizardCollectsCustomAnswers(t *testing.T) {
	answers := strings.Join([]string{
		"127.0.0.1", "18999", "/srv/app/data", "/srv/app/www", "/srv/app/upload", "debug",
		"0", "https://demo.example", "7", "y", "n",
	}, "\n") + "\n"
	var v wizardValues
	captureStdout(t, func() {
		v = runWizard(readerFor(strings.NewReader(answers)), wizardValues{
			host: DefaultHost, port: testDefaultPort, dataDir: "./data", webDir: "./www",
			logMode: DefaultLogMode, rateLimit: DefaultRateLimit, corsOrigin: DefaultCORSOrigin,
			logRetentionDays: DefaultLogRetentionDays,
		}, true, true)
	})
	want := wizardValues{
		host: "127.0.0.1", port: 18999, dataDir: "/srv/app/data", webDir: "/srv/app/www",
		uploadDir: "/srv/app/upload", logMode: "debug", rateLimit: 0, corsOrigin: "https://demo.example",
		logRetentionDays: 7, disableStats: true, start: false, openBrowser: false,
	}
	if v != want {
		t.Fatalf("向导收集结果不符\n得到：%#v\n期望：%#v", v, want)
	}
}

// TestWizardSkipsAnsweredQuestions 命令行显式给了 -no-start / -no-browser 时，
// 向导不该再把同一件事问一遍（也保证不会多吃掉一行输入）。
func TestWizardSkipsAnsweredQuestions(t *testing.T) {
	var v wizardValues
	captureStdout(t, func() {
		v = runWizard(readerFor(strings.NewReader("10.0.0.5\n")), wizardValues{
			host: DefaultHost, port: testDefaultPort, dataDir: "./data", webDir: "./www",
			logMode: DefaultLogMode, rateLimit: DefaultRateLimit, corsOrigin: DefaultCORSOrigin,
			logRetentionDays: DefaultLogRetentionDays, start: false, openBrowser: false,
		}, false, false)
	})
	if v.host != "10.0.0.5" {
		t.Fatalf("第一问没吃到输入：%q", v.host)
	}
	if v.start || v.openBrowser {
		t.Fatalf("显式指定过就不该被改写：start=%v open=%v", v.start, v.openBrowser)
	}
}

// TestPromptIntRangeBounds 端口之外的整数项：负数、越界要重问，0 合法（表示不限/永久保留）。
func TestPromptIntRangeBounds(t *testing.T) {
	var got int
	captureStdout(t, func() {
		got = promptIntRange(readerFor(strings.NewReader("-1\n99999999\n0\n7\n")), "日志保留天数", 30, 0, 100)
	})
	if got != 0 {
		t.Fatalf("0 表示永久保留，必须收下，实得 %d", got)
	}
	captureStdout(t, func() {
		got = promptIntRange(readerFor(strings.NewReader("abc\n365\n45\n")), "日志保留天数", 30, 0, 100)
	})
	if got != 45 {
		t.Fatalf("非数字与越界应重问后取 45，实得 %d", got)
	}
}

// TestPromptTextAndEOF 文本项：输入正常值取输入，EOF 且没内容时取默认值。
func TestPromptTextAndEOF(t *testing.T) {
	if got := prompt(readerFor(strings.NewReader("custom\n")), "跨域来源", "*"); got != "custom" {
		t.Fatalf("prompt=%q", got)
	}
	if got := prompt(readerFor(strings.NewReader("   \n")), "跨域来源", "*"); got != "*" {
		t.Fatalf("空白输入应取默认值：%q", got)
	}
	if got := prompt(readerFor(strings.NewReader("")), "跨域来源", "*"); got != "*" {
		t.Fatalf("EOF 应取默认值：%q", got)
	}
}

// TestDetectWebDir 前端目录探测顺序：www → ./ → ui → static/dist，都没有时回退 ./www。
func TestDetectWebDir(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if got := detectWebDir(); got != "./www" {
		t.Fatalf("都没有 index.html 时应回退 ./www，实得 %q", got)
	}
	writeIndex(t, filepath.Join(dir, "ui"))
	if got := detectWebDir(); got != "./ui" {
		t.Fatalf("应探测到 ./ui，实得 %q", got)
	}
	writeIndex(t, filepath.Join(dir, "www"))
	if got := detectWebDir(); got != "./www" {
		t.Fatalf("www 应优先于 ui，实得 %q", got)
	}
}

// TestIsTerminal 普通文件不是终端：脚本与 CI 里跑 setup 不该提问。
func TestIsTerminal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "in.txt")
	if err := os.WriteFile(path, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if isTerminal(f) {
		t.Fatal("普通文件不该被当成终端")
	}
}

// TestSetupWritesAbsolutePathsAndDefaults 非交互 setup（脚本化路径）：
// 路径全部绝对化、上传目录默认 <数据目录>/uploads、限流等项按底座默认值落盘，
// 配置文件权限 0600。
func TestSetupWritesAbsolutePathsAndDefaults(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, ConfigFileName())
	dataDir := filepath.Join(dir, "data")
	webDir := filepath.Join(dir, "www")
	var err error
	captureStdout(t, func() {
		err = Setup([]string{"-config", configPath, "-data-dir", dataDir, "-web-dir", webDir, "-no-start"})
	})
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("配置文件权限必须 0600，实得 %o", perm)
	}
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Port != DefaultPort() {
		t.Errorf("端口应取应用注入的默认端口：%d != %d", cfg.Port, DefaultPort())
	}
	if cfg.DataDir != dataDir || cfg.WebDir != webDir {
		t.Errorf("目录没按参数写入：%#v", cfg)
	}
	if cfg.UploadDir != filepath.Join(dataDir, "uploads") {
		t.Errorf("上传目录默认值错：%q", cfg.UploadDir)
	}
	if cfg.Host != DefaultHost || cfg.LogMode != DefaultLogMode || cfg.RateLimit != DefaultRateLimit {
		t.Errorf("默认项错：%#v", cfg)
	}
	if cfg.CORSOrigin != DefaultCORSOrigin || cfg.LogRetentionDays != DefaultLogRetentionDays {
		t.Errorf("跨域/保留天数默认项错：%#v", cfg)
	}
	if cfg.StartTimeout() != DefaultStartTimeout {
		t.Errorf("启动超时默认值错：%v", cfg.StartTimeout())
	}
	if !filepath.IsAbs(cfg.DataDir) || !filepath.IsAbs(cfg.UploadDir) {
		t.Errorf("配置里的路径必须是绝对路径：%#v", cfg)
	}
}

// TestSetupHonoursEveryConfigurableField 规范要求的可配项都要能配下来：
// rate_limit / cors_origin / log_retention_days / disable_stats / start-timeout。
func TestSetupHonoursEveryConfigurableField(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, ConfigFileName())
	var err error
	captureStdout(t, func() {
		err = Setup([]string{
			"-config", configPath, "-host", "127.0.0.1", "-port", "18333",
			"-data-dir", filepath.Join(dir, "d"), "-web-dir", filepath.Join(dir, "w"),
			"-upload-dir", filepath.Join(dir, "u"), "-logmode", "debug",
			"-rate-limit", "5", "-cors-origin", "https://a.example",
			"-log-retention-days", "7", "-disable-stats", "-start-timeout", "120", "-no-start",
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		Host: "127.0.0.1", Port: 18333, DataDir: filepath.Join(dir, "d"), WebDir: filepath.Join(dir, "w"),
		UploadDir: filepath.Join(dir, "u"), LogMode: "debug", LogConsole: false, RateLimit: 5,
		CORSOrigin: "https://a.example", LogRetentionDays: 7, DisableStats: true, StartTimeoutSeconds: 120,
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("配置项不符\n得到：%#v\n期望：%#v", cfg, want)
	}
}

// TestSetupRejectsInvalidValues 向导与命令行都要挡住坏输入：端口越界、非法监听地址、
// 未知日志模式、负数启动超时，都不能写出配置。
func TestSetupRejectsInvalidValues(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"端口越界", []string{"-port", "99999"}, "端口"},
		{"端口为零", []string{"-port", "0"}, "端口"},
		{"监听地址非法", []string{"-host", "127.0.0.1:8080"}, "监听地址"},
		{"日志模式非法", []string{"-logmode", "trace"}, "日志模式"},
		{"启动超时为负", []string{"-start-timeout", "-5"}, "启动健康检查超时"},
		{"限流为负", []string{"-rate-limit", "-1"}, "限流"},
		{"保留天数为负", []string{"-log-retention-days", "-1"}, "保留天数"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configPath := filepath.Join(dir, tc.name+".json")
			args := append([]string{"-config", configPath, "-data-dir", dir, "-web-dir", dir, "-no-start"}, tc.args...)
			var err error
			captureStdout(t, func() { err = Setup(args) })
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%s 应被拒绝：%v", tc.name, err)
			}
			if _, statErr := os.Stat(configPath); statErr == nil {
				t.Fatalf("%s 被拒绝后不该留下配置文件", tc.name)
			}
		})
	}
}

// TestSetupHelpReturnsNil `-h` 只打印用法，不该报错、也不该写配置。
func TestSetupHelpReturnsNil(t *testing.T) {
	var err error
	out := captureStdout(t, func() { err = Setup([]string{"-h"}) })
	if err != nil {
		t.Fatalf("setup -h 不该报错：%v", err)
	}
	if !strings.Contains(out, "-log-retention-days") || !strings.Contains(out, "-start-timeout") {
		t.Errorf("setup 用法里要能看到可调项：%s", out)
	}
}

// TestSetupStartsServiceByDefault 走完向导默认要启动服务（规范：默认 Y）：
// 这里把子进程换成假应用，断言 PID 文件真的写出来了、日志也落盘了。
func TestSetupStartsServiceByDefault(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, ConfigFileName())
	dataDir := filepath.Join(dir, "data")
	port := freePort(t)
	var child childCapture
	withChildBuilder(t, child.builder(fakeAppChild(0)))
	var err error
	out := captureStdout(t, func() {
		err = Setup([]string{
			"-config", configPath, "-port", strconv.Itoa(port),
			"-data-dir", dataDir, "-web-dir", filepath.Join(dir, "www"),
			"-start-timeout", "30", "-no-browser",
		})
	})
	if err != nil {
		t.Fatalf("setup 默认应启动成功：%v（输出：%s）", err, out)
	}
	child.reap()
	defer func() {
		if stopErr := Stop(WithConfig(configPath)); stopErr != nil {
			t.Errorf("收尾停止失败：%v", stopErr)
		}
	}()
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "已后台启动") || !strings.Contains(out, URL(cfg)) {
		t.Errorf("setup 输出应带访问地址：%s", out)
	}
	if _, err := os.Stat(PIDPath(cfg)); err != nil {
		t.Errorf("PID 文件应存在：%v", err)
	}
	if _, err := os.Stat(LogPath(cfg)); err != nil {
		t.Errorf("日志文件应存在：%v", err)
	}
}

// TestSetupNoStartHintUsesCommandName 只保存配置时，提示语要给出真正能敲的命令名。
func TestSetupNoStartHintUsesCommandName(t *testing.T) {
	dir := t.TempDir()
	var err error
	out := captureStdout(t, func() {
		err = Setup([]string{"-config", filepath.Join(dir, ConfigFileName()), "-data-dir", dir, "-web-dir", dir, "-no-start"})
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "以后运行：" + CommandName() + " start"
	if !strings.Contains(out, want) {
		t.Fatalf("提示语应包含 %q，实得：%s", want, out)
	}
}

// TestDefaultOpenBrowserPlatformRule 规范：Windows/macOS 打开浏览器默认 Y。
func TestDefaultOpenBrowserPlatformRule(t *testing.T) {
	switch runtime.GOOS {
	case "windows", "darwin":
		if !DefaultOpenBrowser() {
			t.Fatal("桌面平台应默认打开浏览器")
		}
	}
}

// TestBrowserLikelyAvailableNeedsSession 没有图形会话时不许默认打开浏览器
// （SSH、容器、CI 里默认 Y 会让用户以为程序卡住）。
func TestBrowserLikelyAvailableNeedsSession(t *testing.T) {
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	if browserLikelyAvailable() {
		t.Fatal("无图形会话时不该认为有浏览器")
	}
	t.Setenv("DISPLAY", ":0")
	_, err := exec.LookPath("xdg-open")
	if got := browserLikelyAvailable(); got != (err == nil) {
		t.Fatalf("有 DISPLAY 时结果应与 xdg-open 是否存在一致：got=%v lookPathErr=%v", got, err)
	}
}

// TestSaveLoadMissingDir 配置目录不存在时 Save 要自己建出来（首装用户没有配置目录）。
func TestSaveLoadMissingDir(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "deep", ConfigFileName())
	cfg := Config{Host: DefaultHost, Port: testDefaultPort, DataDir: "data", WebDir: "www"}
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err != nil {
		t.Fatal(err)
	}
}

// TestSaveRejectsInvalidConfig 坏配置一律写不进去，避免 start 时才炸。
func TestSaveRejectsInvalidConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), ConfigFileName())
	if err := Save(path, Config{Port: 70000, DataDir: "data", WebDir: "www"}); err == nil {
		t.Fatal("越界端口不该保存成功")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("校验失败时不该留下配置文件")
	}
}

// readerFor 把字符串变成向导用的读取器。
func readerFor(r *strings.Reader) *bufio.Reader { return bufio.NewReader(r) }

// writeIndex 在目录里放一个最小的前端入口页，供 detectWebDir 探测。
func writeIndex(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html><body>ok</body></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
}
