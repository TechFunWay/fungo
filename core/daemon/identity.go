package daemon

// 身份派生：本包不内置任何具体应用的名字、显示名、端口与文件名，全部从
// core/version 的应用身份读取。
//
// 为什么这里全是函数、没有包级变量：Go 的包级变量初始化与各 core 包的 init()
// 早于应用 main() 里的 manifest.Inject / version.Configure，一旦在包级变量里把
// 身份拼成 PID 名、配置文件名或默认端口，应用后来注入的身份就永远读不到了。
// 同一个坑在 core/sysconfig 的 ConfigDef.DefaultFunc 上修过一次（占位身份被写进
// 数据库）。daemon_test.go 有守卫用例，禁止 var x = AppName() + ... 这类写法。

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/TechFunWay/appforge/core/version"
)

// AppName 返回用于文件名的应用短名：配置文件是 <短名>.config.json、PID 是
// <短名>.pid，与存量应用的既有文件名保持一致（老用户已有的配置文件不用改名）。
//
// 身份里的 version.Ident.Name 是飞牛包名 techfunway-<仓库名>（包名六处同步的
// 家族口径），直接拿来当文件名会让用户在应用目录里看到
// techfunway-xxx.config.json 这种带前缀的长名字，所以这里剥掉前缀取短名；短名为空才回退包名，两者都为空用中性兜底词，
// 保证不会拼出孤零零的 ".pid"。
// 调用时机：所有需要文件名或提示语的导出函数内部（Setup/Start/Stop/Status/Load/Save）。
func AppName() string {
	if short := strings.TrimSpace(version.Ident.ShortName()); short != "" {
		return short
	}
	if name := strings.TrimSpace(version.Ident.Name); name != "" {
		return name
	}
	if name := strings.TrimSpace(version.AppName); name != "" {
		return name
	}
	return "app"
}

// PackageName 返回完整包名（techfunway-<仓库名>），只在需要与飞牛包名对齐的
// 提示或日志里用；文件名一律走 AppName()。调用时机：需要区分包名与短名的输出。
func PackageName() string {
	if name := strings.TrimSpace(version.Ident.Name); name != "" {
		return name
	}
	return AppName()
}

// DisplayName 返回提示语里用的应用显示名（version.Ident.DisplayName，留空回退
// AppName）。调用时机：向导标题，以及 Start/Stop/Status 的人机输出前缀。
func DisplayName() string {
	if display := strings.TrimSpace(version.Ident.DisplayName); display != "" {
		return display
	}
	return AppName()
}

// CommandName 返回用户在命令行里敲的应用名，取可执行文件名（Windows 保留 .exe）；
// 取不到可执行文件时回退 AppName。只用于提示语（例如「以后运行：<命令> start」），
// 不参与文件名与路径派生，免得把临时构建目录里的随机文件名写进配置。
func CommandName() string {
	if exe, err := os.Executable(); err == nil {
		base := filepath.Base(exe)
		if base != "" && base != "." && base != string(filepath.Separator) {
			return base
		}
	}
	return AppName()
}

// DefaultPort 返回应用注入的默认监听端口（version.Ident.Port()）。
// 调用时机：setup 向导给「监听端口」取默认值，绝不在包级变量初始化时读取。
func DefaultPort() int {
	return version.Ident.Port()
}

// ConfigFileName 返回配置文件名：<应用名>.config.json。
func ConfigFileName() string { return AppName() + ".config.json" }

// PIDFileName 返回 PID 文件名：<应用名>.pid。
func PIDFileName() string { return AppName() + ".pid" }

// DefaultConfigPath 返回默认配置文件路径：当前目录已有同名文件就用它的绝对路径
// （用户通常就是想在这个目录里跑），否则放到可执行文件同级目录，最后退化成相对名。
// 每次调用都重新解析身份，应用注入身份后立即生效。
func DefaultConfigPath() string {
	name := ConfigFileName()
	if _, err := os.Stat(name); err == nil {
		if abs, absErr := filepath.Abs(name); absErr == nil {
			return abs
		}
		return name
	}
	if exe, err := os.Executable(); err == nil {
		return filepath.Join(filepath.Dir(exe), name)
	}
	return name
}

// ResolveConfigPath 返回本次操作真正使用的配置文件路径：显式传了非空路径就用它，
// 不传（或传空串）就用 DefaultConfigPath()。导出是为了应用在自定义子命令里
// 复用同一套「配置文件路径可选」口径。
func ResolveConfigPath(configPath ...string) string {
	for _, path := range configPath {
		if trimmed := strings.TrimSpace(path); trimmed != "" {
			return trimmed
		}
	}
	return DefaultConfigPath()
}

// PIDPath 返回 PID 文件路径：<数据目录>/<应用名>.pid。
func PIDPath(cfg Config) string { return filepath.Join(cfg.DataDir, PIDFileName()) }

// LogDir 返回守护日志目录：<数据目录>/logs。
func LogDir(cfg Config) string { return filepath.Join(cfg.DataDir, "logs") }

// LogPath 返回后台进程的日志落盘位置：<数据目录>/logs/service.log。
// 启动超时、健康检查失败与停止失败都靠这个路径告诉用户去哪里看日志。
func LogPath(cfg Config) string { return filepath.Join(LogDir(cfg), "service.log") }
