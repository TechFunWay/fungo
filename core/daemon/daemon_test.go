package daemon

import (
	"bytes"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestConfigRoundTripAndArgs 配置读写往返：存进去的每个字段都要能原样读出来，
// 且 Args() 生成的参数要能被 core/config 的 flag 接住（键名必须逐字对齐）。
func TestConfigRoundTripAndArgs(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ConfigFileName())
	cfg := Config{
		Host: DefaultHost, Port: testDefaultPort, DataDir: filepath.Join(dir, "data"),
		WebDir: filepath.Join(dir, "www"), UploadDir: filepath.Join(dir, "uploads"),
		LogMode: DefaultLogMode, LogConsole: false, RateLimit: DefaultRateLimit, CORSOrigin: DefaultCORSOrigin,
		LogRetentionDays: DefaultLogRetentionDays, DisableStats: true, StartTimeoutSeconds: 90,
		ExtraArgs: []string{"-device-type", "docker"},
	}
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("配置文件权限必须是 0600，实得 %o", perm)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg, loaded) {
		t.Fatalf("config mismatch: %#v != %#v", cfg, loaded)
	}
	args := strings.Join(loaded.Args(), " ")
	for _, want := range []string{
		"-port " + strconv.Itoa(testDefaultPort),
		"-data-dir " + cfg.DataDir,
		"-web-dir " + cfg.WebDir,
		"-upload-dir " + cfg.UploadDir,
		"-logmode release",
		"-log-console=false",
		"-rate-limit 20",
		"-cors-origin *",
		"-log-retention-days 30",
		"-disable-stats",
		"-device-type docker",
	} {
		if !strings.Contains(args, want) {
			t.Errorf("args missing %q: %s", want, args)
		}
	}
	// 底座自 2026-12-11 起提供 -host，默认就要把 setup 问到的监听地址透传下去，
	// 否则「只允许本机访问」这个选项形同虚设。
	if !strings.Contains(args, "-host "+cfg.Host) {
		t.Errorf("默认应透传监听地址：%s", args)
	}
}

// TestArgsHostFlagIsOptIn 验证监听地址透传口径：默认参数名是 -host（底座已支持），
// 设成空串可以关掉透传，也可以按应用自己的 flag 叫法改名。
func TestArgsHostFlagIsOptIn(t *testing.T) {
	saved := HostFlagName
	t.Cleanup(func() { HostFlagName = saved })
	cfg := Config{Host: "127.0.0.1", Port: testDefaultPort, DataDir: "data", WebDir: "www"}

	if HostFlagName != "-host" {
		t.Fatalf("默认参数名应是 -host（core/config 自 2026-12-11 提供该参数），实为 %q", HostFlagName)
	}

	HostFlagName = ""
	if strings.Contains(strings.Join(cfg.Args(), " "), "-host") {
		t.Fatal("HostFlagName 为空时不该传监听地址参数")
	}

	HostFlagName = "-host"
	if args := strings.Join(cfg.Args(), " "); !strings.Contains(args, "-host 127.0.0.1") {
		t.Fatalf("声明 -host 后应带上该参数：%s", args)
	}

	HostFlagName = "-listen-addr"
	cfg.Host = ""
	if args := strings.Join(cfg.Args(), " "); !strings.Contains(args, "-listen-addr "+DefaultHost) {
		t.Fatalf("留空监听地址应按全部网卡下发：%s", args)
	}
}

// TestConfigValidatePort 端口校验：越界一律拒绝（setup 与 start 都靠它兜住误输入）。
func TestConfigValidatePort(t *testing.T) {
	for _, port := range []int{0, -1, 65536, 1 << 20} {
		cfg := Config{Port: port, DataDir: "data", WebDir: "www"}
		if err := cfg.Validate(); err == nil {
			t.Errorf("port %d should fail", port)
		}
	}
	cfg := Config{Port: testDefaultPort, DataDir: "data", WebDir: "www"}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}

// TestConfigValidateRejectsBadValues 覆盖其余字段的边界值：
// 非法监听地址、负限流、负保留天数、未知日志模式、空目录、负启动超时都必须报错。
func TestConfigValidateRejectsBadValues(t *testing.T) {
	base := func() Config {
		return Config{Host: DefaultHost, Port: testDefaultPort, DataDir: "data", WebDir: "www", LogMode: DefaultLogMode}
	}
	cases := []struct {
		name   string
		mutate func(*Config)
	}{
		{"监听地址带端口", func(c *Config) { c.Host = "127.0.0.1:8080" }},
		{"监听地址是域名", func(c *Config) { c.Host = "localhost.local" }},
		{"限流为负", func(c *Config) { c.RateLimit = -1 }},
		{"保留天数为负", func(c *Config) { c.LogRetentionDays = -1 }},
		{"未知日志模式", func(c *Config) { c.LogMode = "trace" }},
		{"数据目录为空", func(c *Config) { c.DataDir = "" }},
		{"前端目录为空", func(c *Config) { c.WebDir = "" }},
		{"启动超时为负", func(c *Config) { c.StartTimeoutSeconds = -1 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base()
			tc.mutate(&cfg)
			if err := cfg.Validate(); err == nil {
				t.Fatalf("%v 应当校验失败", cfg)
			}
		})
	}
}

// TestConfigValidateAcceptsHosts 合法监听地址：留空、localhost、IPv4、IPv6。
func TestConfigValidateAcceptsHosts(t *testing.T) {
	for _, host := range []string{"", "   ", "localhost", "LocalHost", DefaultHost, "127.0.0.1", "192.168.1.10", "::", "fe80::1"} {
		cfg := Config{Host: host, Port: testDefaultPort, DataDir: "data", WebDir: "www"}
		if err := cfg.Validate(); err != nil {
			t.Errorf("监听地址 %q 应当合法：%v", host, err)
		}
	}
}

// TestLoadRejectsBadJSON 坏配置与缺配置的报错都要能指路：
// 前者说明不是合法 JSON，后者提示先运行 setup。
func TestLoadRejectsBadJSON(t *testing.T) {
	_, err := Load(filepath.Join(t.TempDir(), "not-here.json"))
	if err == nil || !strings.Contains(err.Error(), "setup") {
		t.Fatalf("缺配置时应提示先运行 setup：%v", err)
	}
	path := filepath.Join(t.TempDir(), ConfigFileName())
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "JSON") {
		t.Fatalf("坏 JSON 应明确报错：%v", err)
	}
}

// TestURLAndDisplayHost 访问地址口径：绑全部网卡也要给用户一个能点的 127.0.0.1。
func TestURLAndDisplayHost(t *testing.T) {
	want := "http://127.0.0.1:" + strconv.Itoa(testDefaultPort)
	cases := []struct {
		host string
		want string
	}{
		{DefaultHost, want},
		{"", want},
		{"::", want},
		{"127.0.0.1", want},
		{"192.168.1.10", "http://192.168.1.10:" + strconv.Itoa(testDefaultPort)},
	}
	for _, tc := range cases {
		cfg := Config{Host: tc.host, Port: DefaultPort()}
		if got := URL(cfg); got != tc.want {
			t.Errorf("URL(%q)=%q want %q", tc.host, got, tc.want)
		}
	}
}

// TestListenAddress 端口预检的地址口径，必须与底座 core/server 的绑定方式一致。
func TestListenAddress(t *testing.T) {
	cases := []struct {
		host string
		want string
	}{
		{DefaultHost, ":8080"},
		{"", ":8080"},
		{"::", ":8080"},
		{"127.0.0.1", "127.0.0.1:8080"},
		{"::1", "[::1]:8080"},
	}
	for _, tc := range cases {
		if got := listenAddress(tc.host, 8080); got != tc.want {
			t.Errorf("listenAddress(%q)=%q want %q", tc.host, got, tc.want)
		}
	}
}

// TestProcessMatchesCurrentExecutable 停止前的可执行文件核对。
func TestProcessMatchesCurrentExecutable(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if !processMatches(os.Getpid(), exe) {
		t.Fatal("current process should match its executable")
	}
	if processMatches(999999, exe) {
		t.Fatal("invalid pid should not match")
	}
	// 名字里含当前可执行文件名的无关路径必须判不同名：旧的 strings.Contains 写法会误判。
	lookalike := filepath.Join(t.TempDir(), "not-"+strings.TrimSuffix(filepath.Base(exe), filepath.Ext(exe)))
	if processMatches(os.Getpid(), lookalike) {
		t.Fatalf("substring lookalike %q must not match %q", lookalike, exe)
	}
}

// Linux /proc/<pid>/exe 在可执行文件被替换后会带 " (deleted)" 后缀；
// 自更新换二进制后 stop/restart 必须仍能认出旧进程。
func TestSameExecutableStripsDeletedSuffix(t *testing.T) {
	if !sameExecutable("/opt/app/bin/app (deleted)", "/opt/app/bin/app") {
		t.Fatal("带 (deleted) 后缀的旧可执行路径应匹配当前二进制")
	}
	if !sameExecutable("/opt/app/bin/app", "/opt/app/bin/app (deleted)") {
		t.Fatal("want 侧的 (deleted) 后缀也应被剥离")
	}
	if sameExecutable("/opt/app/bin/app (deleted)", "/opt/app/bin/other") {
		t.Fatal("剥离后缀后不同二进制仍不得匹配")
	}
}

// 真实进程验证：运行中的二进制被 rename 替换后，processMatches 仍认自家进程。
func TestProcessMatchesAfterBinaryReplaced(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("依赖 Linux /proc/<pid>/exe 的 (deleted) 语义")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	appPath := filepath.Join(dir, "app")
	if err := os.WriteFile(appPath, data, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(appPath, "-test.run=TestStalePIDHelper", "-test.timeout=60s")
	cmd.Env = append(os.Environ(), "GO_WANT_DAEMON_HELPER=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	newPath := filepath.Join(dir, "app.new")
	if err := os.WriteFile(newPath, data, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(newPath, appPath); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	deadline := time.Now().Add(3 * time.Second)
	for {
		raw, _ := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
		if strings.HasSuffix(raw, " (deleted)") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("替换二进制后 /proc/%d/exe 仍是 %q，没测到 (deleted) 场景", pid, raw)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !processMatches(pid, appPath) {
		t.Fatalf("二进制被替换后旧进程 PID %d 未被识别为自家进程（自更新 restart 会失败）", pid)
	}
}

// TestStopDoesNotKillStalePIDProcess PID 过期不许误杀：PID 指向一个名字很像、
// 但不是本应用可执行文件的进程时，Stop 只清 PID 文件，进程必须活着。
func TestStopDoesNotKillStalePIDProcess(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	copyPath := filepath.Join(dir, "stale-"+filepath.Base(exe))
	if err := os.WriteFile(copyPath, data, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(copyPath, "-test.run=TestStalePIDHelper", "-test.timeout=60s")
	cmd.Env = append(os.Environ(), "GO_WANT_DAEMON_HELPER=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	cfg := Config{Host: "127.0.0.1", Port: 1, DataDir: dir, WebDir: dir}
	configPath := filepath.Join(dir, ConfigFileName())
	if err := Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(PIDPath(cfg), []byte(strconv.Itoa(cmd.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		if err := Stop(WithConfig(configPath)); err != nil {
			t.Errorf("Stop 不该报错：%v", err)
		}
	})
	if !processRunning(cmd.Process.Pid) {
		t.Fatal("stale PID pointed at an unrelated process which was terminated")
	}
	if _, err := os.Stat(PIDPath(cfg)); !os.IsNotExist(err) {
		t.Fatalf("stale PID file should be removed, stat err=%v", err)
	}
	if !strings.Contains(out, "已清理过期 PID") {
		t.Errorf("停止输出应说明清理了过期 PID：%s", out)
	}
}

// TestStalePIDHelper 是给上一个用例当「无关进程」的假应用：只睡觉，不监听端口。
func TestStalePIDHelper(t *testing.T) {
	if os.Getenv("GO_WANT_DAEMON_HELPER") != "1" {
		return
	}
	time.Sleep(time.Minute)
	os.Exit(0)
}

// TestHealthyRequiresSuccessfulPayload 健康检查必须看载荷：
// 只看状态码会把「别人的服务占着这个端口」当成自己起来了。
func TestHealthyRequiresSuccessfulPayload(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{"ok", http.StatusOK, `{"code":0,"data":{"status":"ok"}}`, true},
		{"http error", http.StatusServiceUnavailable, `{"code":0,"data":{"status":"ok"}}`, false},
		{"api error", http.StatusOK, `{"code":1,"data":{"status":"ok"}}`, false},
		{"not ready", http.StatusOK, `{"code":0,"data":{"status":"starting"}}`, false},
		{"invalid json", http.StatusOK, `ok`, false},
		{"missing status", http.StatusOK, `{"code":0,"data":{}}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/health" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			cfg := Config{Host: "127.0.0.1", Port: server.Listener.Addr().(*net.TCPAddr).Port}
			if got := Healthy(cfg); got != tc.want {
				t.Fatalf("Healthy=%v want %v", got, tc.want)
			}
		})
	}
}

// TestWaitForHealthyIsExported 导出的等待入口与内部实现同一套逻辑：
// 就绪返回 true、拿不到健康载荷在超时后返回 false（飞牛 start 靠它决定退出码）。
func TestWaitForHealthyIsExported(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"data":{"status":"ok"}}`))
	}))
	defer server.Close()
	cfg := Config{Host: "127.0.0.1", Port: server.Listener.Addr().(*net.TCPAddr).Port}
	if !WaitForHealthy(cfg, 2*time.Second) {
		t.Fatal("已就绪的服务应等待成功")
	}
	// freePort 立刻释放，端口上没有任何服务，等待必须在超时后返回 false。
	dead := Config{Host: "127.0.0.1", Port: freePort(t)}
	start := time.Now()
	if WaitForHealthy(dead, 300*time.Millisecond) {
		t.Fatal("没有服务时应等待失败")
	}
	if elapsed := time.Since(start); elapsed < 300*time.Millisecond {
		t.Fatalf("等待没有用满超时：%v", elapsed)
	}
}

// TestConfigStartTimeout 启动超时的默认值与显式值。
func TestConfigStartTimeout(t *testing.T) {
	if got := (Config{}).StartTimeout(); got != 60*time.Second {
		t.Fatalf("default StartTimeout=%v want 60s", got)
	}
	if got := (Config{StartTimeoutSeconds: 90}).StartTimeout(); got != 90*time.Second {
		t.Fatalf("custom StartTimeout=%v want 90s", got)
	}
	if err := (Config{StartTimeoutSeconds: -1}).Validate(); err == nil {
		t.Fatal("negative start timeout should fail validation")
	}
}

// TestLoadLegacyConfigUsesDefaultStartTimeout 老配置里没有 start_timeout_seconds 字段，
// 读进来必须按默认 60 秒等待，不能让存量应用升级底座后变成不等就判失败。
func TestLoadLegacyConfigUsesDefaultStartTimeout(t *testing.T) {
	path := filepath.Join(t.TempDir(), ConfigFileName())
	data := `{"host":"127.0.0.1","port":18210,"data_dir":"data","web_dir":"www"}`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.StartTimeout(); got != DefaultStartTimeout {
		t.Fatalf("legacy config StartTimeout=%v want %v", got, DefaultStartTimeout)
	}
	if got := cfg.CORSOrigin; got != "" {
		t.Fatalf("老配置不该凭空长出 cors_origin：%q", got)
	}
}

// TestWaitForHealthyAllowsSlowStartup 大库迁移要几十秒，等待逻辑必须给得起。
func TestWaitForHealthyAllowsSlowStartup(t *testing.T) {
	var ready atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ready.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"status":"ok"}}`))
	}))
	defer server.Close()
	cfg := Config{Host: "127.0.0.1", Port: server.Listener.Addr().(*net.TCPAddr).Port}
	go func() {
		time.Sleep(100 * time.Millisecond)
		ready.Store(true)
	}()
	if !waitForHealthy(cfg, 2*time.Second) {
		t.Fatal("slow-starting service should become healthy before timeout")
	}
}

// TestWaitForHealthyTimesOut 服务一直没起来时必须在超时后返回 false。
func TestWaitForHealthyTimesOut(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	cfg := Config{Host: "127.0.0.1", Port: server.Listener.Addr().(*net.TCPAddr).Port}
	if waitForHealthy(cfg, 20*time.Millisecond) {
		t.Fatal("unhealthy service should time out")
	}
}

// TestStartBackgroundChildAndStop 端到端跑一遍真实守护链路：
// 慢启动可等待、PID 落盘、日志落盘、重复 start 不再 fork、stop 收干净。
func TestStartBackgroundChildAndStop(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{
		Host: DefaultHost, Port: freePort(t), DataDir: dir, WebDir: dir,
		LogMode: DefaultLogMode, RateLimit: DefaultRateLimit, CORSOrigin: DefaultCORSOrigin,
		LogRetentionDays: DefaultLogRetentionDays, StartTimeoutSeconds: 30,
	}
	configPath := filepath.Join(dir, ConfigFileName())
	if err := Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	// 子进程故意延迟 300ms 才监听，顺带验证慢启动不会被误杀。
	var child childCapture
	withChildBuilder(t, child.builder(fakeAppChild(300*time.Millisecond)))
	if err := Start(WithConfig(configPath)); err != nil {
		t.Fatalf("后台启动失败：%v", err)
	}
	child.reap()
	pid, err := readPID(PIDPath(cfg))
	if err != nil {
		t.Fatalf("启动后应写入 PID 文件 %s：%v", PIDPath(cfg), err)
	}
	if pid <= 0 || !processRunning(pid) {
		t.Fatalf("启动后进程应在运行，PID=%d", pid)
	}
	if _, err := os.Stat(LogPath(cfg)); err != nil {
		t.Errorf("日志文件应落在 %s：%v", LogPath(cfg), err)
	}
	defer func() {
		_ = forceKill(pid)
	}()

	// 已经在跑，再 start 一次不该换 PID，也不该报「已在运行」之外的错。
	if err := Start(WithConfig(configPath)); err != nil {
		t.Fatalf("重复 start 应成功：%v", err)
	}
	if pid2, err := readPID(PIDPath(cfg)); err != nil || pid2 != pid {
		t.Fatalf("重复 start 换了 PID：%d -> %d (err=%v)", pid, pid2, err)
	}

	if err := Stop(WithConfig(configPath)); err != nil {
		t.Fatalf("停止失败：%v", err)
	}
	if _, err := os.Stat(PIDPath(cfg)); !os.IsNotExist(err) {
		t.Errorf("停止后应删除 PID 文件：%v", err)
	}
	if !waitGone(pid, 10*time.Second) {
		t.Fatalf("停止后进程仍活着（PID %d）", pid)
	}
}

// TestStartTimeoutKillsChild 子进程一直不健康：Start 必须报错、提示日志路径、
// 结束子进程并清掉 PID，不给用户留一个「看起来起来了其实没有」的僵尸。
func TestStartTimeoutKillsChild(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{Host: DefaultHost, Port: freePort(t), DataDir: dir, WebDir: dir, StartTimeoutSeconds: 1}
	configPath := filepath.Join(dir, ConfigFileName())
	if err := Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	var child childCapture
	withChildBuilder(t, child.builder(func(exe string, cfg Config) *exec.Cmd {
		return helperCommand(exe, "TestSilentHelper", "GO_WANT_DAEMON_SILENT_HELPER=1")
	}))
	err := Start(WithConfig(configPath))
	child.reap()
	if err == nil {
		t.Fatal("永不健康的子进程应启动失败")
	}
	if !strings.Contains(err.Error(), LogPath(cfg)) {
		t.Errorf("错误必须提示日志路径：%v", err)
	}
	if _, err := os.Stat(PIDPath(cfg)); !os.IsNotExist(err) {
		t.Errorf("超时后必须清掉 PID 文件：%v", err)
	}
	if child.pid() == 0 {
		t.Fatal("子进程没被拉起来，用例没测到东西")
	}
	if !waitGone(child.pid(), 10*time.Second) {
		t.Errorf("超时后子进程必须被结束（PID %d）", child.pid())
	}
}

// TestStartRejectsOccupiedPort 端口被别的进程占着时，必须在 fork 之前给一句
// 「无法监听 / 端口被占用」的可操作提示，而不是等健康检查超时。
func TestStartRejectsOccupiedPort(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	occupied := server.Listener.Addr().(*net.TCPAddr).Port

	dir := t.TempDir()
	cfg := Config{Host: "127.0.0.1", Port: occupied, DataDir: dir, WebDir: dir, StartTimeoutSeconds: 2}
	configPath := filepath.Join(dir, ConfigFileName())
	if err := Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	spawned := false
	withChildBuilder(t, func(exe string, cfg Config) *exec.Cmd {
		spawned = true
		return fakeAppChild(0)(exe, cfg)
	})
	err := Start(WithConfig(configPath))
	if err == nil || !strings.Contains(err.Error(), "无法监听") {
		t.Fatalf("端口被占用时应报「无法监听」：%v", err)
	}
	if spawned {
		t.Error("端口被占用时不该再 fork 子进程")
	}
	if _, err := os.Stat(PIDPath(cfg)); !os.IsNotExist(err) {
		t.Errorf("预检失败不该留下 PID 文件：%v", err)
	}
}

// TestStartWithBrowserOption 覆盖 start --open 的两条路径：
// 服务已在运行要开浏览器；真的启动了也要开。不传 WithOpenBrowser 就不开。
func TestStartWithBrowserOption(t *testing.T) {
	saved := openBrowserFunc
	var opened int32
	openBrowserFunc = func(Config) error {
		atomic.AddInt32(&opened, 1)
		return nil
	}
	t.Cleanup(func() { openBrowserFunc = saved })

	ready := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"data":{"status":"ok"}}`))
	}))
	defer ready.Close()
	dir := t.TempDir()
	cfg := Config{Host: "127.0.0.1", Port: ready.Listener.Addr().(*net.TCPAddr).Port, DataDir: dir, WebDir: dir}
	configPath := filepath.Join(dir, ConfigFileName())
	if err := Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	spawned := false
	withChildBuilder(t, func(exe string, cfg Config) *exec.Cmd {
		spawned = true
		return fakeAppChild(0)(exe, cfg)
	})

	if err := Start(WithConfig(configPath)); err != nil {
		t.Fatal(err)
	}
	if opened != 0 || spawned {
		t.Fatalf("默认不该开浏览器、不该 fork：opened=%d spawned=%v", opened, spawned)
	}
	if err := Start(WithConfig(configPath), WithOpenBrowser(true)); err != nil {
		t.Fatal(err)
	}
	if opened != 1 {
		t.Fatalf("已运行时 --open 也要打开浏览器，opened=%d", opened)
	}
	if spawned {
		t.Error("服务已就绪时不该重复 fork")
	}
}

// TestStatusReportsStoppedState status 在没起服务时要报「已停止」，
// 并带上显示名、配置文件路径、访问地址与启动命令提示。
func TestStatusReportsStoppedState(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{Host: DefaultHost, Port: freePort(t), DataDir: dir, WebDir: dir, StartTimeoutSeconds: 5}
	configPath := filepath.Join(dir, ConfigFileName())
	if err := Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		if err := Status(WithConfig(configPath)); err != nil {
			t.Errorf("status 不该报错：%v", err)
		}
	})
	for _, want := range []string{DisplayName(), "已停止", configPath, URL(cfg), LogPath(cfg), CommandName() + " start"} {
		if !strings.Contains(out, want) {
			t.Errorf("status 输出缺少 %q：%s", want, out)
		}
	}
}

// TestStatusFlagsStalePID status 要能点出「PID 文件过期」，别让用户以为还在跑。
func TestStatusFlagsStalePID(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{Host: DefaultHost, Port: freePort(t), DataDir: dir, WebDir: dir}
	configPath := filepath.Join(dir, ConfigFileName())
	if err := Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(PIDPath(cfg), []byte("999999"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		if err := Status(WithConfig(configPath)); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "PID 文件可能过期") {
		t.Errorf("status 应提示 PID 过期：%s", out)
	}
}

// TestStopWithoutPIDFileExplainsManualKill 没有 PID 文件但端口上有健康服务时，
// Stop 不能谎报停止成功，要让用户知道得手动结束占用端口的进程。
func TestStopWithoutPIDFileExplainsManualKill(t *testing.T) {
	ready := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"data":{"status":"ok"}}`))
	}))
	defer ready.Close()
	cfg := Config{Host: "127.0.0.1", Port: ready.Listener.Addr().(*net.TCPAddr).Port, DataDir: t.TempDir(), WebDir: t.TempDir()}
	configPath := filepath.Join(t.TempDir(), ConfigFileName())
	if err := Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	err := Stop(WithConfig(configPath))
	if err == nil || !strings.Contains(err.Error(), "PID 文件缺失") {
		t.Fatalf("应提示 PID 文件缺失：%v", err)
	}
}

// TestHandleCommandRoutesAndDelegates 子命令分派：非守护子命令必须原样交回应用，
// 免得把原有的 `-port`、`help` 等入口拦掉；守护子命令要带着 -config 走对函数。
func TestHandleCommandRoutesAndDelegates(t *testing.T) {
	for _, args := range [][]string{nil, {}, {"-port", "8080"}, {"help"}, {"-version"}, {"serve"}} {
		if handled, err := HandleCommand(args); handled || err != nil {
			t.Errorf("HandleCommand(%v)=(%v,%v)，应交回应用", args, handled, err)
		}
	}

	missing := filepath.Join(t.TempDir(), ConfigFileName())
	handled, err := HandleCommand([]string{"status", "-config", missing})
	if !handled {
		t.Fatal("status 应由守护接管")
	}
	if err == nil || !strings.Contains(err.Error(), "setup") {
		t.Fatalf("缺配置时应报错并指向 setup：%v", err)
	}

	if handled, err := HandleCommand([]string{"not-a-subcommand"}); handled || err != nil {
		t.Fatalf("未知子命令应交回应用：%v %v", handled, err)
	}
}

// TestHandleCommandStartWithOpen `start --open`（含 -open 写法）：
// 服务已在运行时不 fork、但要开浏览器；不带 --open 时不开浏览器。
func TestHandleCommandStartWithOpen(t *testing.T) {
	saved := openBrowserFunc
	var opened int32
	openBrowserFunc = func(Config) error {
		atomic.AddInt32(&opened, 1)
		return nil
	}
	t.Cleanup(func() { openBrowserFunc = saved })

	ready := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"data":{"status":"ok"}}`))
	}))
	defer ready.Close()
	dir := t.TempDir()
	cfg := Config{Host: "127.0.0.1", Port: ready.Listener.Addr().(*net.TCPAddr).Port, DataDir: dir, WebDir: dir}
	configPath := filepath.Join(dir, ConfigFileName())
	if err := Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	withChildBuilder(t, func(exe string, cfg Config) *exec.Cmd {
		t.Fatal("服务已就绪时不该 fork")
		return nil
	})

	if handled, err := HandleCommand([]string{"start", "-config", configPath}); err != nil || !handled {
		t.Fatalf("start 失败：%v %v", handled, err)
	}
	if opened != 0 {
		t.Fatalf("不带 --open 不该开浏览器：%d", opened)
	}
	if handled, err := HandleCommand([]string{"start", "-config", configPath, "--open"}); err != nil || !handled {
		t.Fatalf("start --open 失败：%v %v", handled, err)
	}
	if opened != 1 {
		t.Fatalf("--open 应打开浏览器一次：%d", opened)
	}
	// restart 走到 Stop 这一步：端口上有健康服务但没有 PID 文件，必须拒绝而不是谎报停止成功。
	if handled, err := HandleCommand([]string{"restart", "-config", configPath}); !handled || err == nil || !strings.Contains(err.Error(), "PID 文件缺失") {
		t.Fatalf("restart 在没有 PID 文件时应报「PID 文件缺失」：%v %v", handled, err)
	}
}

// TestHandleCommandSetupWritesConfig setup 子命令走到底：非交互（stdin 不是终端）
// 时按命令行参数落配置文件，且 -no-start 不会去 fork 应用。
func TestHandleCommandSetupWritesConfig(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, ConfigFileName())
	spawned := false
	withChildBuilder(t, func(exe string, cfg Config) *exec.Cmd {
		spawned = true
		return fakeAppChild(0)(exe, cfg)
	})
	_, err := captureHandleCommand(t, []string{
		"setup", "-config", configPath,
		"-data-dir", filepath.Join(dir, "data"), "-web-dir", filepath.Join(dir, "www"),
		"-upload-dir", filepath.Join(dir, "upload"), "-port", strconv.Itoa(testDefaultPort),
		"-no-start",
	})
	if err != nil {
		t.Fatal(err)
	}
	if spawned {
		t.Fatal("-no-start 不该 fork 子进程")
	}
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Port != testDefaultPort || cfg.DataDir != filepath.Join(dir, "data") {
		t.Fatalf("配置没按命令行写入：%#v", cfg)
	}
}

// ---- 测试辅助 ----

// childCapture 记录被 Start 拉起的子进程命令，测试收尾时由本进程 Wait 收尸。
//
// 为什么必须自己收尸：真实场景里 `start` 命令自己就退出了，它拉起的守护进程变成孤儿、
// 由 init 回收；但在测试进程内部，守护子进程是测试进程的亲儿子，退出后没人收尸就是僵尸，
// 而 kill(pid,0) 对僵尸仍然成功，processRunning 会一直返回 true，Stop 的等待条件永远
// 不满足。这是测试脚手架的事，不改生产行为。
//
// 用法：withChildBuilder(t, cap.builder(真生成器)) → Start/Setup → cap.reap() → 断言/Stop。
// 不能在 Start 之前 Wait：exec.Cmd 没启动就 Wait 会立刻返回错误，等于没收尸。
type childCapture struct {
	cmd *exec.Cmd
}

func (c *childCapture) builder(build func(exe string, cfg Config) *exec.Cmd) func(exe string, cfg Config) *exec.Cmd {
	return func(exe string, cfg Config) *exec.Cmd {
		c.cmd = build(exe, cfg)
		return c.cmd
	}
}

// reap 交给后台 goroutine 收尸，等到子进程真的退出才返回。
func (c *childCapture) reap() {
	if c.cmd != nil {
		go func() { _ = c.cmd.Wait() }()
	}
}

// pid 返回被记录子进程的进程号，没拉起来时返回 0。
func (c *childCapture) pid() int {
	if c.cmd != nil && c.cmd.Process != nil {
		return c.cmd.Process.Pid
	}
	return 0
}

// waitGone 在限时内等一个 PID 彻底消失（配合 childCapture.reap 使用）。
func waitGone(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !processRunning(pid) {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

// withChildBuilder 换掉子进程生成方式，用例结束复原。用它的用例都不要并行。
func withChildBuilder(t *testing.T, build func(exe string, cfg Config) *exec.Cmd) {
	t.Helper()
	saved := childBuilder
	childBuilder = build
	t.Cleanup(func() { childBuilder = saved })
}

// fakeAppChild 造一个「按配置端口提供 /api/health 的假应用」，delay 用来演慢启动。
func fakeAppChild(delay time.Duration) func(exe string, cfg Config) *exec.Cmd {
	return func(exe string, cfg Config) *exec.Cmd {
		cmd := helperCommand(exe, "TestFakeAppHelper",
			"GO_WANT_DAEMON_HEALTHY_HELPER=1",
			"DAEMON_TEST_PORT="+strconv.Itoa(cfg.Port),
			"DAEMON_TEST_DELAY="+delay.String())
		return cmd
	}
}

// helperCommand 生成一个只跑某个 helper 用例的子进程命令。
func helperCommand(exe, testName string, env ...string) *exec.Cmd {
	cmd := exec.Command(exe, "-test.run="+testName, "-test.timeout=120s")
	cmd.Env = append(os.Environ(), env...)
	return cmd
}

// TestFakeAppHelper 是假应用本体：按 DAEMON_TEST_PORT 起一个返回标准健康载荷的服务。
func TestFakeAppHelper(t *testing.T) {
	if os.Getenv("GO_WANT_DAEMON_HEALTHY_HELPER") != "1" {
		return
	}
	port, err := strconv.Atoi(os.Getenv("DAEMON_TEST_PORT"))
	if err != nil || port <= 0 {
		os.Exit(3)
	}
	if delay, derr := time.ParseDuration(os.Getenv("DAEMON_TEST_DELAY")); derr == nil && delay > 0 {
		time.Sleep(delay)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"message":"success","data":{"status":"ok","version":"test"}}`))
	})
	server := &http.Server{Addr: net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), Handler: mux}
	_ = server.ListenAndServe()
}

// TestSilentHelper 是一个永远不健康、只睡觉的假应用，用来演启动超时。
func TestSilentHelper(t *testing.T) {
	if os.Getenv("GO_WANT_DAEMON_SILENT_HELPER") != "1" {
		return
	}
	time.Sleep(5 * time.Minute)
}

// freePort 借一个没人用的端口：绑 0 端口再放开，端口号在测试期间足够稳定。
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// captureStdout 抓住一段函数里的标准输出，用来断言给人看的提示语。
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	readDone := make(chan string, 1)
	go func() {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r)
		readDone <- buf.String()
	}()
	os.Stdout = w
	fn()
	os.Stdout = orig
	_ = w.Close()
	select {
	case out := <-readDone:
		return out
	case <-time.After(5 * time.Second):
		t.Fatal("读取捕获输出超时")
		return ""
	}
}

// captureHandleCommand 抓住子命令处理过程的输出并返回它的错误。
func captureHandleCommand(t *testing.T, args []string) (string, error) {
	t.Helper()
	var err error
	out := captureStdout(t, func() {
		_, err = HandleCommand(args)
	})
	return out, err
}
