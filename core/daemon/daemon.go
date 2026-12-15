// Package daemon 给接入底座的应用提供统一的「交互式 setup 向导 + 后台守护进程」，
// 对齐父仓库技能 .agents/skills/app-setup/SKILL.md（2026-12-09 定调，后续应用统一执行）。
//
// 应用侧接入只要三步，全在自己的 main.go 里：
//
//	manifest.MustParse(manifestData).Inject()      // 1. 注入身份：包名、显示名、默认端口
//	if handled, err := daemon.HandleCommand(os.Args[1:]); handled {   // 2. 守护子命令
//		if err != nil {
//			fmt.Fprintln(os.Stderr, "操作失败：", err)
//			os.Exit(1)
//		}
//		return
//	}
//	config.Parse()                                 // 3. 原来的前台启动方式一字不改
//	server.Start()
//
// 包内不出现任何应用名、显示名与端口：PID 文件名、配置文件名与向导默认端口都在
// 调用时从 core/version 的应用身份解析（见 identity.go），因为包 init() 早于注入身份。
package daemon

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Option 调整单次 Start/Stop/Restart/Status 的行为；不传就是用默认配置文件、不开浏览器。
type Option func(*options)

type options struct {
	configPath  string
	openBrowser bool
}

// WithConfig 指定配置文件路径。不传、或传空串，都用默认路径 <应用名>.config.json。
// 调用时机：应用自己解析了 -config，或一台机器上要多实例并存时。
func WithConfig(path string) Option {
	return func(o *options) { o.configPath = path }
}

// WithOpenBrowser 等价于 `start --open`：首次启动成功后、以及发现服务已经在运行时，
// 都要打开浏览器。调用时机：应用解析到 --open 参数时传 true，其余情况不必调用。
func WithOpenBrowser(open bool) Option {
	return func(o *options) { o.openBrowser = open }
}

func applyOptions(opts []Option) *options {
	o := &options{}
	for _, opt := range opts {
		opt(o)
	}
	o.configPath = ResolveConfigPath(o.configPath)
	return o
}

// childBuilder 决定后台子进程怎么起。生产路径就是「当前可执行文件 + 配置生成的参数」；
// 留出这个变量只为让测试能复用 Start 的全部行为（写 PID、轮询健康、超时回收），
// 不必真去 exec 一个应用。它不含应用身份，允许是包级变量；测试用完必须复原。
var childBuilder = func(exe string, cfg Config) *exec.Cmd {
	cmd := exec.Command(exe, cfg.Args()...)
	cmd.Dir = filepath.Dir(exe)
	return cmd
}

// openBrowserFunc 是「打开浏览器」这一步的注入点，生产就是 OpenBrowser；
// 单测里换成计数函数，避免真把用户的浏览器拉起来。不含应用身份，允许是包级变量。
var openBrowserFunc = OpenBrowser

// Start 按配置文件后台拉起服务，等价于 `<应用> start`：
// 已经就绪就只提示；PID 指向自家仍在启动的进程就继续等；否则先试绑定端口
// （被占用时给一句能照着做的话），再 fork 一个脱离终端的子进程、写 PID、
// 轮询 /api/health 到就绪；超时则结束子进程、清掉 PID 并提示日志路径。
// 调用时机：应用的 start 子命令，以及 Setup 走完向导后的默认启动。
func Start(opts ...Option) error {
	o := applyOptions(opts)
	cfg, err := Load(o.configPath)
	if err != nil {
		return err
	}
	if Healthy(cfg) {
		fmt.Printf("%s已在运行：%s\n", DisplayName(), URL(cfg))
		if o.openBrowser {
			_ = openBrowserFunc(cfg)
		}
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if pid, pidErr := readPID(PIDPath(cfg)); pidErr == nil && pid > 0 && processRunning(pid) && processMatches(pid, exe) {
		fmt.Printf("%s进程已在运行（PID %d），等待健康检查…\n", DisplayName(), pid)
		if waitForHealthy(cfg, cfg.StartTimeout()) {
			fmt.Printf("%s已运行：%s\n", DisplayName(), URL(cfg))
			if o.openBrowser {
				_ = openBrowserFunc(cfg)
			}
			return nil
		}
		return fmt.Errorf("%s进程已在运行（PID %d），但健康检查超时，请查看日志：%s", DisplayName(), pid, LogPath(cfg))
	}
	if err := checkPortBindable(cfg); err != nil {
		return err
	}
	if err := os.MkdirAll(LogDir(cfg), 0o755); err != nil {
		return err
	}
	logPath := LogPath(cfg)
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("打开日志文件失败：%w", err)
	}
	defer logFile.Close()
	cmd := childBuilder(exe, cfg)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	configureBackground(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("后台启动失败：%w", err)
	}
	pidPath := PIDPath(cfg)
	if err := os.WriteFile(pidPath, []byte(strconv.Itoa(cmd.Process.Pid)), 0o600); err != nil {
		_ = cmd.Process.Kill()
		_ = os.Remove(pidPath)
		return fmt.Errorf("写入 PID 文件失败：%w", err)
	}
	if waitForHealthy(cfg, cfg.StartTimeout()) {
		fmt.Printf("%s已后台启动。\n访问地址：%s\nPID：%d\n日志：%s\n", DisplayName(), URL(cfg), cmd.Process.Pid, logPath)
		if o.openBrowser {
			_ = openBrowserFunc(cfg)
		}
		return nil
	}
	_ = cmd.Process.Kill()
	_ = os.Remove(pidPath)
	return fmt.Errorf("启动后健康检查超时（等待 %s），请查看日志：%s", cfg.StartTimeout(), logPath)
}

// waitForHealthy 在超时内轮询健康接口。首次启动的等待、以及「进程已在跑但还在迁移」
// 的等待共用这一段，超时统一由 Config.StartTimeout 控制。
func waitForHealthy(cfg Config, timeout time.Duration) bool {
	if timeout <= 0 {
		timeout = DefaultStartTimeout
	}
	deadline := time.Now().Add(timeout)
	for {
		if Healthy(cfg) {
			return true
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return false
		}
		interval := 250 * time.Millisecond
		if remaining < interval {
			interval = remaining
		}
		time.Sleep(interval)
	}
}

// WaitForHealthy 在给定超时内轮询健康接口，就绪返回 true。
//
// 导出它是因为「拉起服务之后必须等真正就绪，才能对外说已经启动」这条要求不只属于
// start 子命令：飞牛 fnpack 的 start 必须轮询 /api/health 到 code:0 且 status:"ok"
// 才退出 0（否则应用中心会在数据库迁移前显示「打开」，用户点进去是 Bad Gateway），
// 应用自更新与集成测试也要复用同一份等待逻辑，不该各写一遍。
// 调用时机：任何「已经 fork 了服务进程，但要把就绪与否当成功判据」的地方。
func WaitForHealthy(cfg Config, timeout time.Duration) bool {
	return waitForHealthy(cfg, timeout)
}

// checkPortBindable 在 fork 子进程之前先试绑定一次监听地址。
// 端口被别的进程占着时，子进程只会静默绑不上，用户最后看到一句看不懂的「健康检查超时」；
// 提前检查可以换成「端口被占用、换端口或先停掉占用者」这种可操作的提示。
// 这是尽力而为的预检：检查通过到子进程真正 bind 之间仍有竞态，真失败时日志里照样有原因。
func checkPortBindable(cfg Config) error {
	addr := listenAddress(cfg.Host, cfg.Port)
	ln, err := net.Listen("tcp", addr)
	if err == nil {
		_ = ln.Close()
		return nil
	}
	return fmt.Errorf("无法监听 %s：%w（端口 %d 可能已被其他进程占用：请先停止占用者，或重新运行 %s setup 换一个端口）",
		addr, err, cfg.Port, CommandName())
}

// listenAddress 返回预检用的监听地址：通配地址按 ":端口" 检查，与底座
// core/server 的 net.Listen("tcp", ":端口") 完全一致；指定具体地址时按该地址检查。
func listenAddress(host string, port int) string {
	host = strings.TrimSpace(host)
	if isWildcardHost(host) {
		return ":" + strconv.Itoa(port)
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

// Stop 停掉后台服务，等价于 `<应用> stop`：先读 PID，再核对 PID 对应的可执行文件
// 是不是自家进程——过期 PID（哪怕进程号已被无关程序占用）只清文件、绝不误杀。
// 停止优先 SIGTERM（Windows 走 CTRL_BREAK），超时后再强制结束，最后确认端口已释放。
// 调用时机：应用的 stop 子命令、restart 的前半段，以及安装包里的「停止」脚本。
func Stop(opts ...Option) error {
	o := applyOptions(opts)
	cfg, err := Load(o.configPath)
	if err != nil {
		return err
	}
	pidPath := PIDPath(cfg)
	pid, err := readPID(pidPath)
	if err != nil || pid <= 0 {
		if Healthy(cfg) {
			return fmt.Errorf("服务仍在运行，但 PID 文件缺失；请先手动结束占用 %d 端口的进程", cfg.Port)
		}
		fmt.Printf("%s当前未运行。\n", DisplayName())
		return nil
	}
	if !processRunning(pid) && !Healthy(cfg) {
		_ = os.Remove(pidPath)
		fmt.Printf("%s当前未运行。\n", DisplayName())
		return nil
	}
	exe, _ := os.Executable()
	if !processMatches(pid, exe) {
		_ = os.Remove(pidPath)
		if Healthy(cfg) {
			return fmt.Errorf("PID 文件已过期，未终止无关进程；请手动结束占用 %d 端口的进程", cfg.Port)
		}
		fmt.Printf("%s当前未运行（已清理过期 PID 文件）。\n", DisplayName())
		return nil
	}
	if err := terminateProcess(pid); err != nil {
		return fmt.Errorf("停止进程失败：%w", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if !processRunning(pid) && !Healthy(cfg) {
			_ = os.Remove(pidPath)
			fmt.Printf("%s已停止。\n", DisplayName())
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	_ = forceKill(pid)
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !processRunning(pid) && !Healthy(cfg) {
			_ = os.Remove(pidPath)
			fmt.Printf("%s已强制停止。\n", DisplayName())
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("强制停止后服务仍在运行，请检查 PID %d 与端口 %d", pid, cfg.Port)
}

// Restart 先 Stop 再 Start，等价于 `<应用> restart`。
// 调用时机：应用的 restart 子命令、setup 改完配置之后、以及自更新流程替换二进制后。
func Restart(opts ...Option) error {
	if err := Stop(opts...); err != nil {
		return err
	}
	return Start(opts...)
}

// Status 打印运行状态、配置文件、访问地址、监听端口、数据目录、日志与 PID，
// 等价于 `<应用> status`；PID 进程已经不在了会额外注明「PID 文件可能过期」。
// 调用时机：应用的 status 子命令与平台启动脚本（*.sh / *.bat）里的状态查询。
func Status(opts ...Option) error {
	o := applyOptions(opts)
	cfg, err := Load(o.configPath)
	if err != nil {
		return err
	}
	running := Healthy(cfg)
	state := "已停止"
	if running {
		state = "运行中"
	}
	host := cfg.Host
	if strings.TrimSpace(host) == "" {
		host = DefaultHost
	}
	fmt.Printf("%s：%s\n", DisplayName(), state)
	fmt.Printf("配置文件：%s\n", o.configPath)
	fmt.Printf("访问地址：%s\n", URL(cfg))
	fmt.Printf("监听地址：%s:%d\n", host, cfg.Port)
	fmt.Printf("数据目录：%s\n", cfg.DataDir)
	fmt.Printf("日志文件：%s\n", LogPath(cfg))
	if pid, pidErr := readPID(PIDPath(cfg)); pidErr == nil && pid > 0 {
		note := ""
		if !processRunning(pid) {
			note = "（进程已不存在，PID 文件可能过期）"
		}
		fmt.Printf("PID：%d%s\n", pid, note)
	}
	if !running {
		fmt.Printf("启动命令：%s start\n", CommandName())
	}
	return nil
}

// HandleCommand 识别 setup/start/stop/restart/status 五个守护子命令并执行。
// 参数传 os.Args[1:]：第一个参数不是这五个子命令时返回 handled=false，应用继续走
// 原来的前台启动流程（-port、-data-dir 等一切已有 flag 不受影响）。
// start 支持 --open；四个子命令都支持 -config 指定配置文件。
// 调用时机：应用 main() 注入身份之后、config.Parse 之前。
func HandleCommand(args []string) (handled bool, err error) {
	if len(args) == 0 {
		return false, nil
	}
	switch args[0] {
	case "setup":
		return true, Setup(args[1:])
	case "start", "stop", "restart", "status":
	default:
		return false, nil
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	configPath := fs.String("config", "", "配置文件路径（默认 <应用名>.config.json）")
	open := fs.Bool("open", false, "启动后打开浏览器（仅 start 有效）")
	if parseErr := fs.Parse(args[1:]); parseErr != nil {
		if errors.Is(parseErr, flag.ErrHelp) {
			return true, nil
		}
		return true, parseErr
	}
	var opts []Option
	if strings.TrimSpace(*configPath) != "" {
		opts = append(opts, WithConfig(*configPath))
	}
	switch args[0] {
	case "start":
		err = Start(append(opts, WithOpenBrowser(*open))...)
	case "stop":
		err = Stop(opts...)
	case "restart":
		err = Restart(opts...)
	case "status":
		err = Status(opts...)
	}
	return true, err
}

// Healthy 判断服务是否真的可用：HTTP 200 且响应体是 {code:0,data:{status:"ok"}}。
// 只看状态码会把「端口被别人占着」当成自己起来了，所以必须校验载荷。
// 调用时机：Start 的启动等待、Stop 的释放确认、Status 的状态判定。
func Healthy(cfg Config) bool {
	client := http.Client{Timeout: 1200 * time.Millisecond}
	resp, err := client.Get(URL(cfg) + "/api/health")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	var payload struct {
		Code int `json:"code"`
		Data struct {
			Status string `json:"status"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return false
	}
	return payload.Code == 0 && payload.Data.Status == "ok"
}

// URL 返回用户能直接点开的访问地址：通配监听地址一律显示成 127.0.0.1，
// 指定地址时原样显示。调用时机：向导输出、Start/Status 提示与健康检查。
func URL(cfg Config) string {
	return "http://" + net.JoinHostPort(displayHost(cfg.Host), strconv.Itoa(cfg.Port))
}

// displayHost 把「绑哪个网卡」翻译成「用户敲什么地址」。
func displayHost(host string) string {
	host = strings.TrimSpace(host)
	if host == "" || host == DefaultHost || host == "::" || host == "[::]" {
		return "127.0.0.1"
	}
	return host
}

func readPID(path string) (int, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(data)))
}

// processMatches 核对 PID 对应的可执行文件是不是当前这个二进制，是才允许停止。
func processMatches(pid int, exe string) bool {
	return sameExecutable(processExecutable(pid), exe)
}

// sameExecutable 只接受同一个可执行文件：先比字符串，再比文件身份与绝对/真实路径，
// 最后才在不带路径的 comm 场景下做完整 basename 相等比较。
// 绝不能用 strings.Contains，否则一个叫 not-<应用> 的进程会被误判成自己人。
func sameExecutable(got, want string) bool {
	got = trimDeletedExecutableSuffix(got)
	want = trimDeletedExecutableSuffix(want)
	if got == "" || want == "" {
		return false
	}
	if got == want {
		return true
	}
	if gotInfo, err := os.Stat(got); err == nil {
		if wantInfo, err := os.Stat(want); err == nil && os.SameFile(gotInfo, wantInfo) {
			return true
		}
	}
	gotAbs, gotErr := filepath.Abs(got)
	wantAbs, wantErr := filepath.Abs(want)
	if gotErr == nil && wantErr == nil {
		if gotAbs == wantAbs || (runtime.GOOS == "windows" && strings.EqualFold(gotAbs, wantAbs)) {
			return true
		}
		if gotReal, err := filepath.EvalSymlinks(gotAbs); err == nil {
			if wantReal, err := filepath.EvalSymlinks(wantAbs); err == nil {
				if gotReal == wantReal || (runtime.GOOS == "windows" && strings.EqualFold(gotReal, wantReal)) {
					return true
				}
			}
		}
	}
	if !strings.ContainsAny(got, `/\`) {
		return got == filepath.Base(want)
	}
	return false
}

// trimDeletedExecutableSuffix 去掉 Linux /proc/<pid>/exe 在可执行文件被替换或
// 删除后追加的 " (deleted)" 后缀：自更新先换二进制再 restart 时，旧进程仍应被
// 认成自家进程，否则 Stop 会误判为过期 PID 并拒绝停止。
func trimDeletedExecutableSuffix(path string) string {
	path = strings.TrimSpace(path)
	return strings.TrimSuffix(path, " (deleted)")
}

// OpenBrowser 打开访问地址：Windows 用 rundll32、macOS 用 open、其他平台用 xdg-open。
// 只 Start 不 Wait，打不开也不影响服务已经起来这件事，因此调用方一律忽略返回值。
// 调用时机：setup 向导最后一问回答 Y、以及 `start --open`。
func OpenBrowser(cfg Config) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", URL(cfg))
	case "darwin":
		cmd = exec.Command("open", URL(cfg))
	default:
		cmd = exec.Command("xdg-open", URL(cfg))
	}
	return cmd.Start()
}
