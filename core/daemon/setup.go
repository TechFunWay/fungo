package daemon

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// 限流与日志保留天数的输入上界：只用来挡住明显的手滑误输入（把限流填成八位数、
// 把保留天数填成一万年），不是业务上限。
const (
	maxRateLimitInput        = 1_000_000
	maxLogRetentionDaysInput = 36_500
)

// webDirCandidates 是前端目录的探测顺序，覆盖桌面安装包（www/）、本机开发（./）、
// 飞牛网关包（ui/）与 Docker（static/dist）四种布局，口径与 core/config 一致。
var webDirCandidates = []string{"./www", "./", "./ui", "./static/dist"}

// wizardValues 是 setup 向导收集到的输入（还没做绝对路径化，那一步在 Setup 里）。
type wizardValues struct {
	host             string
	port             int
	dataDir          string
	webDir           string
	uploadDir        string
	logMode          string
	rateLimit        int
	corsOrigin       string
	logRetentionDays int
	disableStats     bool
	start            bool
	openBrowser      bool
}

// Setup 运行交互式配置向导并把结果写进配置文件，等价于 `<应用> setup`。
//
// 行为：stdin 是终端且命令行没有显式给参数时逐项询问（直接回车取方括号里的默认值）；
// 否则照命令行参数生成配置，便于脚本化。所有路径一律存成绝对路径，避免以后从别的
// 目录 start 时找不到数据与前端。默认端口取 DefaultPort()（应用身份），配置文件默认
// 路径取 DefaultConfigPath()，两者都在调用时解析。保存后默认直接后台启动，
// Windows/macOS 默认再打开浏览器。
// 调用时机：应用 main() 里 `setup` 子命令，或 Windows 首次双击「启动.bat」。
func Setup(args []string) error {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	host := fs.String("host", DefaultHost, "监听地址")
	port := fs.Int("port", DefaultPort(), "监听端口")
	dataDir := fs.String("data-dir", "./data", "数据目录")
	webDir := fs.String("web-dir", detectWebDir(), "前端目录")
	uploadDir := fs.String("upload-dir", "", "上传目录（默认 <数据目录>/uploads）")
	logMode := fs.String("logmode", DefaultLogMode, "日志模式 release/debug")
	rateLimit := fs.Int("rate-limit", DefaultRateLimit, "公开接口每分钟限流，0 表示不限")
	corsOrigin := fs.String("cors-origin", DefaultCORSOrigin, "允许的 CORS 来源，* 表示全部")
	logRetention := fs.Int("log-retention-days", DefaultLogRetentionDays, "日志保留天数，0 表示永久保留")
	disableStats := fs.Bool("disable-stats", false, "禁用匿名使用统计上报")
	configPath := fs.String("config", "", "配置文件保存路径（默认 <应用名>.config.json）")
	startTimeout := fs.Int("start-timeout", DefaultStartTimeoutSeconds, "启动健康检查超时（秒）")
	noStart := fs.Bool("no-start", false, "只保存配置，不启动")
	noBrowser := fs.Bool("no-browser", false, "启动后不打开浏览器")
	// setup 的用法与参数错误都面向正在填向导的人，一律打到标准输出，方便对着终端看。
	fs.SetOutput(os.Stdout)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	values := wizardValues{
		host: *host, port: *port, dataDir: *dataDir, webDir: *webDir, uploadDir: *uploadDir,
		logMode: *logMode, rateLimit: *rateLimit, corsOrigin: *corsOrigin,
		logRetentionDays: *logRetention, disableStats: *disableStats,
		start: !*noStart, openBrowser: !*noBrowser,
	}
	if isTerminal(os.Stdin) && fs.NFlag() == 0 {
		fmt.Printf("%s 交互式配置\n", DisplayName())
		fmt.Printf("直接回车使用方括号里的默认值；配置会保存到 %s。\n", ConfigFileName())
		fmt.Println()
		// 命令行显式给了 -no-start / -no-browser 时不再多问一遍，尊重调用方意图。
		values = runWizard(bufio.NewReader(os.Stdin), values, !*noStart, !*noBrowser)
	}

	absData, err := filepath.Abs(values.dataDir)
	if err != nil {
		return err
	}
	absWeb, err := filepath.Abs(values.webDir)
	if err != nil {
		return err
	}
	if strings.TrimSpace(values.uploadDir) == "" {
		values.uploadDir = filepath.Join(absData, "uploads")
	}
	absUpload, err := filepath.Abs(values.uploadDir)
	if err != nil {
		return err
	}
	cfg := Config{
		Host: strings.TrimSpace(values.host), Port: values.port, DataDir: absData, WebDir: absWeb,
		UploadDir: absUpload, LogMode: strings.TrimSpace(values.logMode), LogConsole: false,
		RateLimit: values.rateLimit, CORSOrigin: strings.TrimSpace(values.corsOrigin),
		LogRetentionDays: values.logRetentionDays, DisableStats: values.disableStats,
		StartTimeoutSeconds: *startTimeout,
	}
	if cfg.Host == "" {
		cfg.Host = DefaultHost
	}
	if cfg.CORSOrigin == "" {
		cfg.CORSOrigin = DefaultCORSOrigin
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		return fmt.Errorf("创建数据目录失败：%w", err)
	}
	path := ResolveConfigPath(*configPath)
	if err := Save(path, cfg); err != nil {
		return err
	}

	fmt.Println()
	fmt.Println("配置已保存：", path)
	fmt.Printf("  监听地址：%s\n", cfg.Host)
	fmt.Printf("  访问地址：%s\n", URL(cfg))
	fmt.Printf("  数据目录：%s\n", cfg.DataDir)
	fmt.Printf("  前端目录：%s\n", cfg.WebDir)
	fmt.Printf("  上传目录：%s\n", cfg.UploadDir)
	fmt.Printf("  公开接口限流：%d 次/分钟（0 表示不限）\n", cfg.RateLimit)
	fmt.Printf("  允许的跨域来源：%s\n", cfg.CORSOrigin)
	fmt.Printf("  日志保留天数：%d（0 表示永久保留）\n", cfg.LogRetentionDays)
	fmt.Printf("  匿名使用统计：%s\n", enabledText(!cfg.DisableStats))
	fmt.Printf("  启动健康检查超时：%s\n", cfg.StartTimeout())
	// 只有接入方显式关掉了透传（HostFlagName 置空）才会出现这种「填了但不生效」的情况，
	// 必须在向导结果里说清楚，否则用户以为已经只允许本机访问了。
	if HostFlagName == "" && !isWildcardHost(cfg.Host) {
		fmt.Printf("  注意：本应用没有将监听地址透传给服务进程（daemon.HostFlagName 被设成空串），\n"+
			"      %q 只用于显示访问地址，服务实际仍监听全部网卡的 %d 端口。\n"+
			"      需要「只允许本机访问」时删掉这行赋值，用默认的 -host 即可。\n", cfg.Host, cfg.Port)
	}
	if !values.start {
		fmt.Printf("\n尚未启动。以后运行：%s start\n", CommandName())
		return nil
	}
	return Start(WithConfig(path), WithOpenBrowser(values.openBrowser))
}

// runWizard 按 app-setup 技能规定的顺序逐项询问，直接回车都取默认值。
// 拆成独立函数是为了让整条问答序列可以用一段字符串做单测，不必伪造终端。
func runWizard(reader *bufio.Reader, v wizardValues, askStart, askOpenBrowser bool) wizardValues {
	v.host = prompt(reader, "监听地址", v.host)
	v.port = promptInt(reader, "监听端口", v.port)
	v.dataDir = prompt(reader, "数据目录", v.dataDir)
	v.webDir = prompt(reader, "前端目录", v.webDir)
	v.uploadDir = prompt(reader, "上传目录", filepath.Join(v.dataDir, "uploads"))
	v.logMode = prompt(reader, "日志模式（release/debug）", v.logMode)
	v.rateLimit = promptIntRange(reader, "公开接口限流（次/分钟，0 表示不限）", v.rateLimit, 0, maxRateLimitInput)
	v.corsOrigin = prompt(reader, "允许的跨域来源（* 表示全部）", v.corsOrigin)
	v.logRetentionDays = promptIntRange(reader, "日志保留天数（0 表示永久保留）", v.logRetentionDays, 0, maxLogRetentionDaysInput)
	v.disableStats = promptBool(reader, "是否关闭匿名使用统计", v.disableStats)
	if askStart {
		v.start = promptBool(reader, "是否立即后台启动", true)
	}
	if askOpenBrowser && v.start {
		v.openBrowser = promptBool(reader, "是否现在打开浏览器", DefaultOpenBrowser())
	}
	return v
}

// enabledText 把布尔值翻成提示语里的「已开启/已关闭」。
func enabledText(on bool) string {
	if on {
		return "已开启"
	}
	return "已关闭"
}

// DefaultOpenBrowser 返回「是否现在打开浏览器」的默认值：
// Windows/macOS 默认 Y（桌面用户就在本机点链接）；Linux 等其他平台只在确实有
// 图形会话、且找得到 xdg-open 时才默认 Y——SSH 与容器里没有浏览器，
// 默认 Y 会让用户以为程序卡住了（技能 app-setup 向导第 8 条）。
// 调用时机：setup 向导的布尔问答。
func DefaultOpenBrowser() bool {
	switch runtime.GOOS {
	case "windows", "darwin":
		return true
	}
	return browserLikelyAvailable()
}

// browserLikelyAvailable 判断当前会话有没有可用的浏览器打开命令。
func browserLikelyAvailable() bool {
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return false
	}
	_, err := exec.LookPath("xdg-open")
	return err == nil
}

// detectWebDir 按探测顺序找带 index.html 的前端目录，都找不到时回退 ./www。
func detectWebDir() string {
	for _, dir := range webDirCandidates {
		if _, err := os.Stat(filepath.Join(dir, "index.html")); err == nil {
			return dir
		}
	}
	return "./www"
}

// isTerminal 判断输入是不是真实终端；管道与脚本里没有终端，setup 就不该提问。
func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// prompt 问一个文本项，直接回车取默认值。
func prompt(reader *bufio.Reader, label, def string) string {
	if def == "" {
		fmt.Printf("%s: ", label)
	} else {
		fmt.Printf("%s [%s]: ", label, def)
	}
	text, err := reader.ReadString(0x0a)
	if err != nil && strings.TrimSpace(text) == "" {
		return def
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return def
	}
	return text
}

// promptInt 问一个端口，重复提问直到落在 1–65535。
func promptInt(reader *bufio.Reader, label string, def int) int {
	return promptIntRange(reader, label, def, 1, 65535)
}

// promptIntRange 问一个整数，超出范围或不是数字就重新问；直接回车取默认值。
func promptIntRange(reader *bufio.Reader, label string, def, min, max int) int {
	for {
		text := prompt(reader, label, strconv.Itoa(def))
		value, err := strconv.Atoi(text)
		if err == nil && value >= min && value <= max {
			return value
		}
		fmt.Printf("请输入 %d–%d 之间的整数。\n", min, max)
	}
}

// promptBool 问一个是非项。必须把可输入的字母与回车默认值写在问题里，
// 不能只显示 [Y] 让用户猜（技能 app-setup 的硬要求）。
func promptBool(reader *bufio.Reader, label string, def bool) bool {
	defText := "N"
	hint := "y/N"
	if def {
		defText = "Y"
		hint = "Y/n"
	}
	for {
		text := strings.ToLower(prompt(reader, fmt.Sprintf("%s（%s，回车默认 %s）", label, hint, defText), ""))
		switch text {
		case "y", "yes", "是":
			return true
		case "n", "no", "否":
			return false
		case "":
			return def
		default:
			fmt.Println("请输入 y 或 n。")
		}
	}
}
