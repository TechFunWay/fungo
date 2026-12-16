package config

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/TechFunWay/fungo/core/version"
)

type Config struct {
	Port int
	// Host 是监听地址：留空（默认）只绑本机回环与各网卡局域网 IPv4（不监听 IPv6 全地址）；
	// 0.0.0.0 恢复全部地址（IPv4 + IPv6 双栈，公网可达）；127.0.0.1 只允许本机访问。
	// 交互式 setup 会逐项问这一条（技能 app-setup，2026-12-09），所以底座必须真的按它绑端口。
	Host    string
	DataDir string
	WebDir  string
	// GatewayWebDir 是飞牛网关前缀版前端目录（2026-12-07「双入口拆分」口径）；
	// WebDir 始终是直连端口版前端目录。两者不同时才启用双入口，相同或留空
	// 保持旧的单路由行为，存量应用升级底座不受影响。
	GatewayWebDir string
	UploadDir     string
	// UploadProfile 决定 /api/upload 收什么文件：image（默认，只收图片）/
	// document（文档、表格、压缩包、音视频白名单）/ all（除脚本可执行外都收）。
	UploadProfile string
	// UploadMaxMB 是单个上传文件的上限（MB，默认 20）。
	UploadMaxMB int
	LogMode     string
	JWTSecret   string
	DBPath      string
	// DBDriver 选数据库驱动（默认 sqlite）；DBDSN 给服务型库（MySQL/PG）整串连接参数。
	// 文件型库仍用 DBPath，两者都给时以 DBDSN 为准（由驱动实现判断）。
	DBDriver           string
	DBDSN              string
	ShowVersion        bool
	ShowHelp           bool
	ResetAdminPassword bool
	AppName            string
	RateLimit          int
	CORSOrigin         string
	LogDir             string
	LogRetentionDays   int
	// LogConsole mirrors every log entry to stdout. Docker deployments and
	// foreground dev runs typically enable it; NAS gateway mode keeps
	// file-only logs.
	LogConsole bool
	// FnOSApp enables the fnOS unified-gateway integration. Ordinary binaries
	// and Docker deployments keep their TCP listener and never trust fnOS
	// gateway identity headers.
	FnOSApp       bool
	GatewaySocket string
	GatewayPrefix string
	// DeviceType 标识部署形态（fnos|docker|空），仅用于匿名统计上报的
	// 平台分布；不参与任何业务逻辑。
	DeviceType string
	// DisableStats 关闭匿名使用统计上报（也可用环境变量 DISABLE_STATS=1）。
	DisableStats bool
}

var C Config

func Parse() Config {
	cfg, err := ParseWithError()
	if err != nil {
		// 保持 Parse() 签名不变（调用方众多），同时把配置错误明确记录到 stderr；
		// 需要程序化处理错误的调用方可改用 ParseWithError。
		fmt.Fprintf(os.Stderr, "配置错误: %v\n", err)
	}
	return cfg
}

// ParseWithError 与 Parse 相同，但把非法环境变量、目录创建失败等配置错误返回给调用方。
// Parse 仍是兼容入口（记录错误后继续返回解析结果）。
func ParseWithError() (Config, error) {
	var errs []string
	flag.IntVar(&C.Port, "port", version.Ident.Port(), "服务监听端口（环境变量 PORT）")
	flag.StringVar(&C.Host, "host", "", "监听地址：留空只监听本机回环与局域网 IPv4（不监听 IPv6 全地址）；0.0.0.0 全部地址（含 IPv6，公网可达）；127.0.0.1 只允许本机（环境变量 HOST）")
	flag.StringVar(&C.DataDir, "data-dir", "./data", "数据目录：数据库、上传文件、日志（环境变量 DATA_DIR）")
	flag.StringVar(&C.WebDir, "web-dir", "./", "直连端口版前端静态文件目录（环境变量 WEB_DIR）")
	flag.StringVar(&C.GatewayWebDir, "gateway-web-dir", "", "飞牛网关前缀版前端目录（仅 -fnos-app；默认与 -web-dir 相同，环境变量 GATEWAY_WEB_DIR）")
	flag.StringVar(&C.UploadDir, "upload-dir", "", "上传文件目录（默认 <data-dir>/uploads）")
	flag.StringVar(&C.UploadProfile, "upload-profile", "image", "上传档位：image（只收图片，默认）/ document（文档与压缩包白名单）/ all（除脚本可执行外都收）（环境变量 UPLOAD_PROFILE）")
	flag.IntVar(&C.UploadMaxMB, "upload-max-mb", 20, "单个上传文件大小上限（MB，默认 20）（环境变量 UPLOAD_MAX_MB）")
	flag.StringVar(&C.DBDriver, "db-driver", "sqlite", "数据库驱动：sqlite（默认，文件库）/ mysql / postgres。后两者需要 main.go 空白导入对应驱动包，否则启动即报未登记（环境变量 DB_DRIVER）")
	flag.StringVar(&C.DBDSN, "db-dsn", "", "服务型库的完整连接串（mysql user:pass@tcp(host:3306)/db?charset=utf8mb4；postgres host=... user=... dbname=... sslmode=disable）。留空则用数据目录下的 SQLite 文件（环境变量 DB_DSN）")
	flag.StringVar(&C.LogMode, "logmode", "release", "日志模式：release 或 debug（环境变量 ENV）")
	flag.BoolVar(&C.ShowVersion, "version", false, "显示版本信息后退出")
	flag.BoolVar(&C.ShowHelp, "help", false, "显示帮助信息")
	flag.BoolVar(&C.ShowHelp, "h", false, "显示帮助信息")
	flag.BoolVar(&C.ResetAdminPassword, "reset-admin-password", false, "将管理员密码重置为 admin123 后退出")
	flag.IntVar(&C.RateLimit, "rate-limit", 20, "公开接口每分钟最大请求数，0 表示不限（环境变量 RATE_LIMIT）")
	flag.StringVar(&C.CORSOrigin, "cors-origin", "*", "允许的 CORS 来源，* 表示全部（环境变量 CORS_ORIGIN）")
	flag.IntVar(&C.LogRetentionDays, "log-retention-days", 30, "日志文件保留天数，0 表示永久保留（环境变量 LOG_RETENTION_DAYS）")
	flag.BoolVar(&C.LogConsole, "log-console", false, "日志同时输出到终端（环境变量 LOG_CONSOLE）")
	flag.BoolVar(&C.FnOSApp, "fnos-app", false, "以飞牛 fnOS 统一网关应用模式运行")
	flag.StringVar(&C.GatewaySocket, "gateway-socket", "", "飞牛统一网关 Unix Socket 路径（仅 -fnos-app）")
	flag.StringVar(&C.GatewayPrefix, "gateway-prefix", version.Ident.GatewayPrefix(), "飞牛统一网关路径前缀（仅 -fnos-app）")
	flag.StringVar(&C.DeviceType, "device-type", "", "部署形态标识（fnos/docker，仅用于匿名统计的平台分布，环境变量 DEVICE_TYPE）")
	flag.BoolVar(&C.DisableStats, "disable-stats", false, "禁用匿名使用统计上报（也可设置环境变量 DISABLE_STATS=1）")
	flag.Usage = PrintHelp
	flag.Parse()

	// 记录调用方是否显式指定前端目录：只有没指定时才自动探测；显式指定时
	// 只做「目录里没有 index.html 就用兄弟目录」的容错，不改变部署意图。
	webDirExplicit := false
	gatewayWebDirExplicit := false
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "web-dir":
			webDirExplicit = true
		case "gateway-web-dir":
			gatewayWebDirExplicit = true
		}
	})

	// `<应用名> help` (positional) or `-help`/`-h` both request help. Help and
	// version are print-and-exit modes, so return early without creating the
	// data directory as a side effect.
	if flag.NArg() > 0 && flag.Arg(0) == "help" {
		C.ShowHelp = true
	}
	if C.ShowHelp || C.ShowVersion {
		return C, nil
	}

	applyIntEnv("PORT", &C.Port, &errs)
	if v := strings.TrimSpace(os.Getenv("HOST")); v != "" {
		C.Host = v
	}
	if v := os.Getenv("DATA_DIR"); v != "" {
		C.DataDir = v
	}
	if v := os.Getenv("WEB_DIR"); v != "" {
		C.WebDir = v
		webDirExplicit = true
	}
	if v := os.Getenv("GATEWAY_WEB_DIR"); v != "" {
		C.GatewayWebDir = v
		gatewayWebDirExplicit = true
	}
	if v := os.Getenv("DB_PATH"); v != "" {
		C.DBPath = v
	}
	if v := os.Getenv("DB_DRIVER"); v != "" {
		C.DBDriver = v
	}
	if v := os.Getenv("DB_DSN"); v != "" {
		C.DBDSN = v
	}
	if v := strings.TrimSpace(os.Getenv("UPLOAD_PROFILE")); v != "" {
		C.UploadProfile = v
	}
	applyIntEnv("UPLOAD_MAX_MB", &C.UploadMaxMB, &errs)
	if v := os.Getenv("ENV"); v != "" {
		C.LogMode = v
	}
	applyIntEnv("RATE_LIMIT", &C.RateLimit, &errs)
	if v := os.Getenv("CORS_ORIGIN"); v != "" {
		C.CORSOrigin = v
	}
	applyIntEnv("LOG_RETENTION_DAYS", &C.LogRetentionDays, &errs)
	if v := os.Getenv("LOG_CONSOLE"); v != "" {
		C.LogConsole = v == "true" || v == "1"
	}
	if v := os.Getenv("DEVICE_TYPE"); v != "" {
		C.DeviceType = v
	}
	if os.Getenv("DISABLE_STATS") == "1" || os.Getenv("DISABLE_STATS") == "true" {
		C.DisableStats = true
	}

	if C.UploadDir == "" {
		C.UploadDir = filepath.Join(C.DataDir, "uploads")
	}
	if C.DBPath == "" {
		C.DBPath = filepath.Join(C.DataDir, "db", version.Ident.DBFileName())
	}
	if C.LogDir == "" {
		C.LogDir = filepath.Join(C.DataDir, "logs")
	}

	C.WebDir = resolveWebDir(C.WebDir, webDirExplicit)
	if C.FnOSApp {
		if strings.TrimSpace(C.GatewayWebDir) == "" {
			C.GatewayWebDir = C.WebDir
		} else {
			C.GatewayWebDir = resolveWebDir(C.GatewayWebDir, gatewayWebDirExplicit)
		}
	}

	if err := ensureDataDirs(C); err != nil {
		errs = append(errs, err.Error())
	}
	if len(errs) > 0 {
		return C, fmt.Errorf("%s", strings.Join(errs, "；"))
	}
	return C, nil
}

// applyIntEnv 读取整数环境变量；非法值记入 errs 而不静默退回默认值。
func applyIntEnv(name string, target *int, errs *[]string) {
	v := os.Getenv(name)
	if v == "" {
		return
	}
	i, err := strconv.Atoi(v)
	if err != nil {
		*errs = append(*errs, fmt.Sprintf("环境变量 %s=%q 不是合法整数", name, v))
		return
	}
	*target = i
}

// ensureDataDirs 创建数据目录并返回全部错误，避免目录创建失败被静默忽略。
func ensureDataDirs(c Config) error {
	dirs := []string{
		c.DataDir,
		filepath.Join(c.DataDir, "db"),
		filepath.Join(c.DataDir, "logs"),
		filepath.Join(c.DataDir, "uploads"),
		c.UploadDir,
	}
	var errs []string
	for _, dir := range dirs {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			errs = append(errs, fmt.Sprintf("创建目录 %s 失败: %v", dir, err))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "；"))
	}
	return nil
}

// DualEntry 判断当前是否处于飞牛双入口形态：网关 socket 与直连 TCP 各用一套
// 前端与 API 路径（2026-12-07 全应用定调）。只有一版前端时返回 false，
// 底座继续走旧的「直连端口重定向到网关前缀」单路由行为。
func (c Config) DualEntry() bool {
	if !c.FnOSApp {
		return false
	}
	gateway := strings.TrimSpace(c.GatewayWebDir)
	return gateway != "" && filepath.Clean(gateway) != filepath.Clean(c.WebDir)
}

// webDirCandidates 是没显式指定 -web-dir 时的探测顺序，覆盖本机开发（"."）、
// 桌面安装包（www/）、飞牛网关包（ui/）与 Docker（static/dist）四种布局。
var webDirCandidates = []string{".", "./www", "./ui", "./static/dist"}

// hasIndexFile 判断目录里是否有前端入口页。
func hasIndexFile(dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(dir, "index.html"))
	return err == nil && !info.IsDir()
}

// siblingWebDirWithIndex 处理「包里只带一套前端」的场景：-web-dir 指向 www/ 但安装
// 目录里只有 ui/（或反过来）。返回同父目录下带 index.html 的兄弟目录，找不到返回空串。
func siblingWebDirWithIndex(dir string) string {
	if strings.TrimSpace(dir) == "" {
		return ""
	}
	clean := filepath.Clean(dir)
	base := filepath.Base(clean)
	parent := filepath.Dir(clean)
	for _, name := range []string{"www", "ui", "static/dist"} {
		if name == base {
			continue
		}
		if candidate := filepath.Join(parent, name); hasIndexFile(candidate) {
			return candidate
		}
	}
	return ""
}

// resolveWebDir 解析一套前端目录：命中入口页原样返回；否则先看兄弟目录
// （双入口包只带一套前端时兜底），再按探测顺序找（仅限调用方没显式指定）；
// 都不命中就原样返回，交给静态注册去 404。
func resolveWebDir(dir string, explicit bool) string {
	if hasIndexFile(dir) {
		return dir
	}
	if sibling := siblingWebDirWithIndex(dir); sibling != "" {
		fmt.Printf("前端目录 %s 下没有 index.html，改用 %s\n", dir, sibling)
		return sibling
	}
	if !explicit {
		for _, candidate := range webDirCandidates {
			if hasIndexFile(candidate) {
				return candidate
			}
		}
	}
	return dir
}

// PrintHelp prints a user-facing guide to the startup parameters. It is wired
// as flag.Usage so it also shows on invalid flags.
func PrintHelp() {
	fmt.Printf(`%s — 基于 Fungo 底座的应用

用法:
  %s [选项]
  %s help            显示本帮助
  %s -version        显示版本信息

启动参数:
  -port int
        服务监听端口（默认 %d，环境变量 PORT）
  -host string
        监听地址：留空（默认）只监听本机回环与局域网 IPv4（不监听 IPv6 全地址）；
        0.0.0.0 全部地址（IPv4 + IPv6 双栈，公网可达）；127.0.0.1 只允许本机
        （环境变量 HOST；对应交互式 setup 的「监听地址」一项）
  -data-dir string
        数据目录，存放数据库、上传文件与日志（默认 "./data"，环境变量 DATA_DIR）
  -db-driver string
        数据库驱动：sqlite（默认）/ mysql / postgres（环境变量 DB_DRIVER）
  -db-dsn string
        服务型库的完整连接串（环境变量 DB_DSN）
  -web-dir string
        直连端口版前端静态文件目录（默认 "./"，环境变量 WEB_DIR）
        未显式指定时按 "." → ./www → ./ui → ./static/dist 探测含 index.html 的目录
  -gateway-web-dir string
        飞牛网关前缀版前端目录（默认与 -web-dir 相同，仅 -fnos-app，环境变量 GATEWAY_WEB_DIR）
        与 -web-dir 不同时启用双入口：直连端口只服务本目录与 /api/*，网关只服务本目录与 <前缀>/api/*
  -upload-dir string
        上传文件目录（默认 "<data-dir>/uploads"）
  -upload-profile string
        上传档位：image（默认）/ document / all（环境变量 UPLOAD_PROFILE）
  -upload-max-mb int
        单个上传文件大小上限（MB，默认 20）（环境变量 UPLOAD_MAX_MB）
  -logmode string
        日志模式：release 或 debug（默认 "release"，环境变量 ENV）
  -rate-limit int
        公开接口每分钟最大请求数，0 表示不限（默认 20，环境变量 RATE_LIMIT）
  -cors-origin string
        允许的 CORS 来源，* 表示全部（默认 "*"，环境变量 CORS_ORIGIN）
  -log-retention-days int
        日志文件保留天数，0 表示永久保留（默认 30，环境变量 LOG_RETENTION_DAYS）
  -log-console
        日志同时输出到终端（默认 false，环境变量 LOG_CONSOLE）
  -fnos-app
        以飞牛 fnOS 统一网关应用模式运行（默认 false）
  -gateway-socket string
        飞牛统一网关 Unix Socket 路径（仅 -fnos-app）
  -gateway-prefix string
        飞牛统一网关路径前缀（默认 %q，仅 -fnos-app）
  -device-type string
        部署形态标识（fnos/docker，仅用于匿名统计的平台分布，环境变量 DEVICE_TYPE）
  -disable-stats
        禁用匿名使用统计上报（默认 false，也可设置环境变量 DISABLE_STATS=1）
  -reset-admin-password
        将管理员密码重置为 admin123 后退出
  -version
        显示版本信息后退出
  -help, -h
        显示本帮助

环境变量:
  HOST、PORT、DATA_DIR、DB_PATH、DB_DRIVER、DB_DSN、ENV、WEB_DIR、GATEWAY_WEB_DIR、
  UPLOAD_PROFILE、UPLOAD_MAX_MB、RATE_LIMIT、CORS_ORIGIN、LOG_RETENTION_DAYS、
  LOG_CONSOLE、DEVICE_TYPE、DISABLE_STATS
  环境变量的优先级高于启动参数。

示例:
  %s -port 8080 -data-dir /var/lib/%s
  DATA_DIR=/app/data RATE_LIMIT=0 %s
`,
		version.Ident.DisplayName, version.AppName, version.AppName, version.AppName,
		version.Ident.Port(), version.Ident.GatewayPrefix(),
		version.AppName, version.AppName, version.AppName)
}
