package daemon

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// 与具体应用无关的中性默认值。端口不在这里出现：它属于应用身份，
// 必须调用 DefaultPort() 在运行时从 version.Ident 取。
const (
	// DefaultHost 是默认监听地址：空串（不是 0.0.0.0）。空 = core/server 的受限默认
	// （本机回环 + 局域网 IPv4，不监听 IPv6 全地址）；0.0.0.0 是「全部地址（IPv4+IPv6
	// 双栈、公网可达）」的显式开关。它也是 setup 向导的默认值。
	DefaultHost = ""
	// DefaultLogMode 是日志模式默认值（release/debug 二选一）。
	DefaultLogMode = "release"
	// DefaultRateLimit 对齐 core/config 的 -rate-limit 默认值（次/分钟，0 表示不限）。
	DefaultRateLimit = 20
	// DefaultCORSOrigin 对齐 core/config 的 -cors-origin 默认值。
	DefaultCORSOrigin = "*"
	// DefaultLogRetentionDays 对齐 core/config 的 -log-retention-days 默认值（0 表示永久保留）。
	DefaultLogRetentionDays = 30
	// DefaultStartTimeoutSeconds 兼容旧配置：没写启动超时时按 60 秒等待，
	// 避免大库迁移期间端口尚未监听就被守护逻辑误杀。
	DefaultStartTimeoutSeconds = 60
)

// DefaultStartTimeout 是启动健康检查的默认等待时长。
const DefaultStartTimeout = time.Duration(DefaultStartTimeoutSeconds) * time.Second

// HostFlagName 是应用命令行里「监听地址」这个参数的名字，默认 "-host"。
//
// 底座 core/config 自 2026-12-11 起提供 -host（默认留空只绑本机回环 + 局域网 IPv4，
// 0.0.0.0 = 全部地址含 IPv6，127.0.0.1 只允许本机），所以 setup 问到的「监听地址」
// 默认就能真的生效。
// 万一某个应用的命令行自己占了 -host 这个名字、或者压根不认它，把它改成别的名字
// 或设成空串（空串 = 不透传监听地址）即可：
//
//	daemon.HostFlagName = "-listen-addr"   // 换名
//	daemon.HostFlagName = ""               // 干脆不传
//
// 必须在 config.Parse 之前、且在调用 Setup/Start 之前设置；本包只在生成子进程
// 参数时读取它，不涉及应用身份，所以允许是包级变量。
var HostFlagName = "-host"

// Config 是一份 <应用名>.config.json 的内容：setup 写它，start/stop/restart/status 读它。
// 字段名与 core/config 的启动参数一一对应，改这里必须同步 Args()。
type Config struct {
	// Host 是监听地址。底座当前只用它拼访问地址与健康检查地址；
	// 应用自己提供 -host 时把它设成 127.0.0.1 即可只允许本机访问。
	Host string `json:"host"`
	// Port 是监听端口，1–65535。
	Port int `json:"port"`
	// DataDir 是数据目录（数据库、上传、日志、PID 都在它下面），保存为绝对路径。
	DataDir string `json:"data_dir"`
	// WebDir 是直连端口版前端目录，保存为绝对路径。
	WebDir string `json:"web_dir"`
	// UploadDir 是上传目录，留空按 <数据目录>/uploads 推导。
	UploadDir string `json:"upload_dir,omitempty"`
	// LogMode 是日志模式：release 或 debug。
	LogMode string `json:"log_mode"`
	// LogConsole 是否把日志同时打到终端；后台守护进程默认 false（日志已落盘）。
	LogConsole bool `json:"log_console"`
	// RateLimit 是公开接口每分钟限流，0 表示不限。
	RateLimit int `json:"rate_limit"`
	// CORSOrigin 是允许的跨域来源，* 表示全部。
	CORSOrigin string `json:"cors_origin"`
	// LogRetentionDays 是日志保留天数，0 表示永久保留。
	LogRetentionDays int `json:"log_retention_days"`
	// DisableStats 关闭匿名使用统计上报。
	DisableStats bool `json:"disable_stats"`
	// StartTimeoutSeconds 是启动后等待 /api/health 就绪的秒数，0 表示用默认值。
	StartTimeoutSeconds int `json:"start_timeout_seconds,omitempty"`
	// ExtraArgs 原样附加到子进程命令行末尾，供应用传递底座不认识的专业参数
	// （例如 -gateway-web-dir、-device-type）。不要在这里写 -port 之类已有字段。
	ExtraArgs []string `json:"extra_args,omitempty"`
}

// StartTimeout 返回启动健康检查的等待时长；未配置或为 0 时用 DefaultStartTimeout。
// 调用时机：Start 等待子进程就绪、以及发现旧进程仍在启动时。
func (cfg Config) StartTimeout() time.Duration {
	if cfg.StartTimeoutSeconds <= 0 {
		return DefaultStartTimeout
	}
	return time.Duration(cfg.StartTimeoutSeconds) * time.Second
}

// Load 读取并校验配置文件。path 传空串时按默认路径读取（调用方通常传
// ResolveConfigPath 的结果）。找不到文件会提示先运行 setup，让小白用户知道下一步做什么。
func Load(path string) (Config, error) {
	var cfg Config
	if strings.TrimSpace(path) == "" {
		path = DefaultConfigPath()
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, fmt.Errorf("读取配置失败：%w（请先运行 %s setup）", err, CommandName())
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("配置文件不是有效的 JSON：%w", err)
	}
	if err := cfg.Validate(); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// Save 以 0600 权限原子写入配置文件（同目录临时文件 + rename + fsync）。
// 临时文件用 os.CreateTemp 生成唯一名字，两个终端同时 setup 也不会互相覆盖；
// rename 之后目标文件权限一律是 0600，覆盖旧文件也不会漏出更宽的权限。
func Save(path string, cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	if strings.TrimSpace(path) == "" {
		path = DefaultConfigPath()
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, 0x0a)
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("创建配置目录失败：%w", err)
	}
	tmp, err := os.CreateTemp(dir, ConfigFileName()+".tmp")
	if err != nil {
		return fmt.Errorf("创建配置临时文件失败：%w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("写入配置失败：%w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("写入配置失败：%w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("写入配置失败：%w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("保存配置失败：%w", err)
	}
	return nil
}

// Validate 检查这份配置能不能真的把服务拉起来。所有失败都是硬错误：
// setup 在保存前调用它，start 在读文件后调用它，避免用户拿着坏配置去猜原因。
func (cfg Config) Validate() error {
	if cfg.StartTimeoutSeconds < 0 {
		return fmt.Errorf("启动健康检查超时不能为负数")
	}
	if cfg.Port < 1 || cfg.Port > 65535 {
		return fmt.Errorf("端口必须在 1–65535 之间")
	}
	if cfg.DataDir == "" || cfg.WebDir == "" {
		return fmt.Errorf("数据目录和前端目录不能为空")
	}
	if cfg.LogMode != "" && cfg.LogMode != "release" && cfg.LogMode != "debug" {
		return fmt.Errorf("日志模式只能是 release 或 debug")
	}
	if cfg.RateLimit < 0 {
		return fmt.Errorf("公开接口限流不能为负数（0 表示不限）")
	}
	if cfg.LogRetentionDays < 0 {
		return fmt.Errorf("日志保留天数不能为负数（0 表示永久保留）")
	}
	if !validHost(cfg.Host) {
		return fmt.Errorf("监听地址只能填 IP（例如 %s、127.0.0.1）或 localhost，当前为 %q", DefaultHost, cfg.Host)
	}
	return nil
}

// Args 生成后台子进程的启动参数，键名与 core/config 的 flag 完全一致。
// 调用时机：Start 组装 exec.Cmd 时。监听地址只在 HostFlagName 非空时才传
// （详见 HostFlagName 注释），传的是 setup 里用户填的那个地址。
func (cfg Config) Args() []string {
	host := cfg.Host
	if strings.TrimSpace(host) == "" {
		host = DefaultHost
	}
	logMode := cfg.LogMode
	if logMode == "" {
		logMode = DefaultLogMode
	}
	corsOrigin := cfg.CORSOrigin
	if corsOrigin == "" {
		corsOrigin = DefaultCORSOrigin
	}
	args := make([]string, 0, 16+len(cfg.ExtraArgs))
	if HostFlagName != "" {
		args = append(args, HostFlagName, host)
	}
	args = append(args,
		"-port", strconv.Itoa(cfg.Port),
		"-data-dir", cfg.DataDir,
		"-web-dir", cfg.WebDir,
		"-logmode", logMode,
		"-log-console="+strconv.FormatBool(cfg.LogConsole),
		"-rate-limit", strconv.Itoa(cfg.RateLimit),
		"-cors-origin", corsOrigin,
		"-log-retention-days", strconv.Itoa(cfg.LogRetentionDays),
	)
	if cfg.UploadDir != "" {
		args = append(args, "-upload-dir", cfg.UploadDir)
	}
	if cfg.DisableStats {
		args = append(args, "-disable-stats")
	}
	return append(args, cfg.ExtraArgs...)
}

// validHost 判断监听地址：允许留空、localhost 与任意 IP 字面量。
// 不接受带端口的写法（0.0.0.0:8080），那类输入只会让子进程绑不上。
func validHost(host string) bool {
	host = strings.TrimSpace(host)
	if host == "" || strings.EqualFold(host, "localhost") {
		return true
	}
	return net.ParseIP(host) != nil
}

// isWildcardHost 判断监听地址是不是「全部网卡」。
func isWildcardHost(host string) bool {
	host = strings.TrimSpace(host)
	return host == "" || host == DefaultHost || host == "::" || host == "[::]" || strings.EqualFold(host, "*")
}
