package qrcode

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"time"

	"github.com/TechFunWay/appforge/core/logger"
	"github.com/TechFunWay/appforge/core/sysconfig"

	"gorm.io/gorm"
)

// 配置键。命名沿用底座既有风格（backup_auto_enabled / backup_keep_count /
// stats_enabled / log_retention_days）：模块前缀 + 名词短语，全小写下划线。
const (
	// ConfigRetainContent 是「是否留存出图原文」的唯一开关，system 作用域，默认 false。
	ConfigRetainContent = "qrcode_retain_content"
	// ConfigStatRetentionDays 是统计行的保留天数，默认 30 天；0 表示永久保留统计行
	// （与 log_retention_days 同口径）。能永久留的只有不含原文的统计行。
	ConfigStatRetentionDays = "qrcode_stat_retention_days"
	// ConfigContentRetentionDays 是原文列的保留天数：只在 qrcode_retain_content=true 时参与判断，
	// 超过它的行抹掉明文、保留统计行。开关关闭时这一项不参与判断——那时清理任务会把库里
	// 残留的原文一次性全部抹掉。
	ConfigContentRetentionDays = "qrcode_content_retention_days"

	DefaultStatRetentionDays    = 30
	DefaultContentRetentionDays = 7

	// maxContentRetentionDays 是原文保留天数的硬上限，挡住「开开关 + 配 99999 天」
	// 这种变相永久留存。统计行不受它限制（那一列已经没有原文）。
	maxContentRetentionDays = 30

	// fingerprintHexLen 是入库的指纹长度：8 个十六进制字符（32 bit）。
	// 够把「同一内容生成过多少次」聚出来，又短到不可能被当成可逆标识；
	// 真要更强去重应当换列重新设计，而不是把整段 sha256 塞回去——那等于换个形式继续留存。
	fingerprintHexLen = 8
)

// RetentionPolicy 是当下生效的留存口径。零值不安全，只经 Policy 构造。
type RetentionPolicy struct {
	// RetainPlaintext 为 true 时，新请求才会把原文写进 QRCodeStat.Content。
	RetainPlaintext bool
	// StatRetentionDays 是统计行的保留天数，<= 0 表示永久保留统计行。
	StatRetentionDays int
	// ContentRetentionDays 是原文列的保留天数，永远落在 1-maxContentRetentionDays。
	// 这就是「打开原文留存也必须有保留期」的落点：统计行可以永久，原文不行。
	ContentRetentionDays int
}

func init() {
	sysconfig.RegisterConfig(sysconfig.ConfigDef{
		Key:     ConfigRetainContent,
		Scope:   sysconfig.ScopeSystem,
		Type:    sysconfig.TypeBool,
		Default: "false",
		Group:   "system",
		Label:   "二维码原文留存",
		Description: "默认关闭：统计只记内容指纹（sha256 前 8 位）、原文字节数、尺寸与时间；" +
			"开启后每次出图才把原文写入数据库，且单条原文最久保留 " + strconv.Itoa(maxContentRetentionDays) + " 天",
	})
	sysconfig.RegisterConfig(sysconfig.ConfigDef{
		Key:         ConfigStatRetentionDays,
		Scope:       sysconfig.ScopeSystem,
		Type:        sysconfig.TypeInt,
		Default:     strconv.Itoa(DefaultStatRetentionDays),
		Group:       "system",
		Label:       "二维码统计保留天数",
		Description: "二维码统计行（指纹 / 字节数 / 尺寸 / 时间）的保留天数，0 表示永久保留",
	})
	sysconfig.RegisterConfig(sysconfig.ConfigDef{
		Key:     ConfigContentRetentionDays,
		Scope:   sysconfig.ScopeSystem,
		Type:    sysconfig.TypeInt,
		Default: strconv.Itoa(DefaultContentRetentionDays),
		Group:   "system",
		Label:   "二维码原文保留天数",
		Description: "开启原文留存后单条原文最多保留几天，超期只抹原文不删统计行；上限 " +
			strconv.Itoa(maxContentRetentionDays) + " 天；关闭开关时清理任务会把库里残留的原文一次性抹干净",
	})
}

// Fingerprint 返回 sha256(content) 十六进制的前 8 位。
// 它是本模块唯一允许外流的内容衍生物：日志、接口响应、导出都只出现它，不出现原文。
func Fingerprint(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])[:fingerprintHexLen]
}

// newStat 构造一行「默认口径」的统计：指纹、字节数、尺寸、时间，不带原文。
// 需要留原文时由调用方显式补 Content（先过开关）。
func newStat(content string, size int) QRCodeStat {
	return QRCodeStat{
		Fingerprint:  Fingerprint(content),
		ContentBytes: len(content),
		Size:         size,
		CreatedAt:    time.Now(),
	}
}

// Policy 读出当下生效的留存口径。读不到配置（还没跑 InitDefaultConfigs、
// 键没落库、值被改坏）一律回落到注册表默认值——失败永远往「不留存原文」的方向倒。
//
// 这里刻意每次现查 system_configs（(user_id, key) 唯一索引上的点查），不做 TTL 缓存：
// 出图本身是 CPU 密集的 PNG 编码，几次索引查询可以忽略；换来的是「管理员关掉开关，
// 下一个请求就不再有原文」——留存开关的生效延迟比省一次查询重要。
// 清理任务本来每天才跑一次，读三条配置更不是问题。
func Policy(db *gorm.DB) RetentionPolicy {
	return RetentionPolicy{
		RetainPlaintext:      boolConfig(db, ConfigRetainContent),
		StatRetentionDays:    intConfig(db, ConfigStatRetentionDays, DefaultStatRetentionDays),
		ContentRetentionDays: contentRetentionDays(db),
	}
}

// RetainPlaintext 是热路径专用：出图请求只关心这一个开关，
// 少两次查询就少两次 SQLite 往返（两个保留天数只在清理任务与统计接口里读）。
func RetainPlaintext(db *gorm.DB) bool {
	return boolConfig(db, ConfigRetainContent)
}

// contentRetentionDays 永远落在 1-maxContentRetentionDays：
// 原文没有「永久」这个选项，也没有 0（0 天等于刚写进去就抹，那不如直接关掉开关）。
func contentRetentionDays(db *gorm.DB) int {
	raw, err := sysconfig.GetConfig(db, ConfigContentRetentionDays, 0)
	if err != nil || raw == "" {
		return DefaultContentRetentionDays
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 0 {
		logger.Warn("qrcode: 配置 %s=%q 不是合法天数，按 %d 处理",
			ConfigContentRetentionDays, raw, DefaultContentRetentionDays)
		return DefaultContentRetentionDays
	}
	switch {
	case value == 0:
		return 1
	case value > maxContentRetentionDays:
		return maxContentRetentionDays
	default:
		return value
	}
}

// boolConfig 按 sysconfig 的布尔口径取值（值只允许 "true"/"false"）。
func boolConfig(db *gorm.DB, key string) bool {
	if db == nil {
		return registeredDefaultBool(key)
	}
	raw, err := sysconfig.GetConfig(db, key, 0)
	if err != nil {
		return registeredDefaultBool(key)
	}
	return raw == "true"
}

// registeredDefaultBool 取注册表里的默认值：库里还没落这一行时（首次启动、
// 或应用没跑 InitDefaultConfigs）也拿得到与文档一致的口径。
func registeredDefaultBool(key string) bool {
	def, ok := sysconfig.GetConfigDef(key)
	return ok && def.DefaultValue() == "true"
}

func intConfig(db *gorm.DB, key string, fallback int) int {
	if db == nil {
		return fallback
	}
	raw, err := sysconfig.GetConfig(db, key, 0)
	if err != nil || raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 0 {
		logger.Warn("qrcode: 配置 %s=%q 不是合法天数，按 %d 处理", key, raw, fallback)
		return fallback
	}
	return value
}
