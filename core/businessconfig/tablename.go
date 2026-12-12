// tablename.go：表名的运行时派生 + RegisterModels + Migrate（建表 + 幂等回填）。
// 底座规矩：包 init() 早于应用 main() 里的 version.Configure，所以表名不能在 init 里读身份，
// 只能在 TableName() 每次被调用时现读现算——GORM 建表 / 查询 / 迁移都走这个方法。
// 参考 core/sysconfig/registry.go 的 DefaultFunc 注释，同一份「延迟到读取时求值」的规矩。
package businessconfig

import (
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/TechFunWay/appforge/core/database"
	"github.com/TechFunWay/appforge/core/version"
	"gorm.io/gorm"
)

// fallbackTableName 是身份尚未 Configure 时使用的中性表名。
// 例：单元测试直接 import 本包（没有应用 main）；或极少数应用启动顺序把 Migrate 放到了
// manifest.Inject / version.Configure 之前——本仓库不允许这种写法，但也不能因为写错顺序就崩。
// 表名用中性 appforge_ 前缀，方便一眼看出「这里身份没配置」，不与应用真实表混。
const fallbackTableName = "appforge_business_configs"

// tableNamePattern 是 SQL 标识符的宽松白名单：小写字母开头，只含 [a-z0-9_]，长度 4~63。
// 应用短名（version.Ident.ShortName()）经 sanitizeIdent 后一定满足这个规则；
// 不满足就回退到中性表名，绝不拼出会被 SQLite 拒的怪名字。
var tableNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{2,62}$`)

// TableName 返回业务配置表在当前应用身份下的实际表名。
//
// 规则（优先级从高到低）：
//  1. 应用短名（version.Ident.ShortName()，已去掉 techfunway- 前缀）规范化后作前缀，
//     拼上 _business_configs——与首个应用的 <短名>_business_configs 命名保持一致；
//  2. 短名为空、身份仍是库默认 appforge-app，或规范化结果不合 SQL 标识符白名单，
//     回退到中性表名 appforge_business_configs。
//
// 每次调用现读现算：绝不能在包 init() 里调，也不能把结果缓存进变量后长期复用——
// 身份可能在 init 之后才被 Configure（这是底座默认值规矩的一部分）。
func TableName() string {
	short := version.Ident.ShortName()
	if short == "" || short == "appforge-app" {
		return fallbackTableName
	}
	candidate := sanitizeIdent(short) + "_business_configs"
	if !tableNamePattern.MatchString(candidate) {
		return fallbackTableName
	}
	return candidate
}

// Entity.TableName 让 GORM 在运行时按当前身份解析表名。
// GORM 建表 / 查询每次都会调用，所以 Configure 晚于 init 也不会写错表。
func (Entity) TableName() string { return TableName() }

// RequiredTables 是本件在「备份必备表清单」里的贡献。
//
// 集成点（写在这里由父仓库统一接线，本包不改 core/backup）：
//
//	应用要在自己的 backup / restore 校验里调 businessconfig.RequiredTables()，
//	把结果并到「必备表」白名单里。这样：
//	- 上传的备份文件如果缺本表，会被 verifyBackupFile 拒（用户不会拿到「恢复后配置丢失」的坑）；
//	- 换机迁移、跨版本恢复，业务配置表都在校验范围内。
//
// 现有 core/backup/upload.go 的 verifyBackupFile 只硬校验了 users 表；扩展点是
// 让 backup 提供一个可注册的「必备表清单」（例如 backup.RequireTables("<app>_business_configs")）。
// 该能力由父仓库补到 core/backup，本包只提供数据源。
func RequiredTables() []string {
	return []string{TableName()}
}

// modelsOnce 保证 database.RegisterModels 只执行一次（RegisterModels 与 Migrate 都能触发）。
var modelsOnce sync.Once

// RegisterModels 把业务配置表加进底座 AutoMigrate 清单。
// 应用 init() 调一次即可（多次调用无副作用）：
//
//	func init() {
//	    businessconfig.RegisterModels()
//	    businessconfig.RegisterDefaults(...)
//	}
//
// 单独提供这个函数而不是在 init 里自动调用，是为了让「不用本件的应用」零负担——
// 只要没有 import 本包，就不会往 database.AutoMigrate 里塞表；
// import 了但忘了调 RegisterModels 也会被 Migrate 兜底（内部会 sync.Once 触发一次）。
func RegisterModels() {
	modelsOnce.Do(func() {
		database.RegisterModels(&Entity{})
	})
}

// Migrate 建表 + 幂等回填。
//
// 应用在自己的 apps.App.Migrate 里调：
//
//	apps.Register(apps.App{
//	    Migrate: businessconfig.Migrate,
//	})
//
// 语义与首个应用参考实现 seedBusinessConfigs 的语义一致：
//   - 库里已有的 key 一律不覆盖 value（管理员改过就永久保留，不追溯改写历史数据）；
//   - 库里没有的 key 用 DefaultValue 补种；
//   - 只补种已注册（RegisterDefaults）过的 key，注册之外的历史遗留 key 不动；
//   - 若身份未 Configure，走中性表名 appforge_business_configs，不污染真实应用的表。
func Migrate(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("businessconfig: Migrate 传入 db 为空")
	}
	RegisterModels()
	if err := db.AutoMigrate(&Entity{}); err != nil {
		return fmt.Errorf("businessconfig: AutoMigrate 失败: %w", err)
	}
	for _, d := range DefSnapshot() {
		var count int64
		// map 条件跨方言安全（反引号只有 MySQL/SQLite 认，PG 会炸）
		if err := db.Model(&Entity{}).Where(map[string]interface{}{"key": d.Key}).Count(&count).Error; err != nil {
			return fmt.Errorf("businessconfig: 检查 key %q 是否存在失败: %w", d.Key, err)
		}
		if count > 0 {
			continue
		}
		optsRaw, err := marshalOptions(d.ResolvedOptions())
		if err != nil {
			return fmt.Errorf("businessconfig: 配置 %q options 序列化失败: %w", d.Key, err)
		}
		valueCanonical, err := NormalizeDefault(d.Key, string(d.Type), []byte(optsRaw), d.DefaultValue())
		if err != nil {
			return fmt.Errorf("businessconfig: 配置 %q 默认值非法: %w", d.Key, err)
		}
		row := &Entity{
			Name:        d.Name,
			Key:         d.Key,
			Type:        string(d.Type),
			Value:       valueCanonical,
			Options:     optsRaw,
			Description: d.Description,
			Group:       d.Group,
			System:      d.System,
			Enabled:     d.Enabled,
			Sort:        d.Sort,
		}
		if err := db.Create(row).Error; err != nil {
			return fmt.Errorf("businessconfig: 补种 key %q 失败: %w", d.Key, err)
		}
	}
	return nil
}

// sanitizeIdent 把任意字符串规范成合法 SQL 标识符：
//   - 转小写；
//   - 非 [a-z0-9_] 一律替换为 _；
//   - 首字符若非字母，前面补 _；
//   - 连续多个 _ 合并；
//   - 长度截断到 40，避免拼出的表名超过 SQLite 建议上限。
//
// 例："techfunway.family-hub" → "techfunway_family_hub"；"My App!" → "my_app"。
func sanitizeIdent(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	b.Grow(len(s))
	prevUnder := false
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			prevUnder = false
		default:
			if !prevUnder {
				b.WriteByte('_')
				prevUnder = true
			}
		}
	}
	out := strings.Trim(b.String(), "_")
	if out == "" {
		return ""
	}
	if r := out[0]; !(r >= 'a' && r <= 'z') {
		out = "_" + out
	}
	if len(out) > 40 {
		out = out[:40]
		out = strings.TrimRight(out, "_")
	}
	return out
}
