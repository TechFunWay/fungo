// helpers.go：读取端强类型 helper。业务代码一行取到值，非法 / 缺省自动回落并记日志。
//
// 三层回落：
//  1. DB 里启用中的行 → 用它的 Value；
//  2. 第 1 层缺失 / 未启用 / 值不合法（历史脏数据、类型迁移漏了）→ 用 Def.DefaultValue()；
//  3. 注册默认也不合法（注册期写错）→ 类型零值。
//
// 第 2 层与第 3 层的降级都会打 WARN 日志，方便「配置写坏但业务还能跑」的排查。
//
// 只读、无缓存；批量导出前调用方自己拿一次 JSON/Strings 快照即可。
package businessconfig

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"

	"github.com/TechFunWay/appforge/core/logger"
	"gorm.io/gorm"
)

// rawValue 读一条启用中的配置原始值。返回 (raw, 是否存在)。
// 与首个应用参考实现 businessConfigRawValue 语义一致：db 为空、key 不存在、未启用一律 ok=false。
func rawValue(db *gorm.DB, key string) (string, bool) {
	if db == nil {
		return "", false
	}
	var row Entity
	if err := db.Where(map[string]interface{}{"key": key, "enabled": true}).First(&row).Error; err != nil {
		return "", false
	}
	return row.Value, true
}

// fallbackValue 返回给定 key 的注册默认值；未注册则返回空串。
func fallbackValue(key string) string {
	if d, ok := GetDef(key); ok {
		return d.DefaultValue()
	}
	return ""
}

// candidates 返回读取端按优先级尝试的字符串列表：DB 值 → 注册默认。
// 用于 Bool/Int/Float/Strings/JSON 这些需要「先试 DB、再回落到默认」的场景。
func candidates(db *gorm.DB, key string) []string {
	if raw, ok := rawValue(db, key); ok {
		def := fallbackValue(key)
		if def == "" || def == raw {
			return []string{raw}
		}
		return []string{raw, def}
	}
	if def := fallbackValue(key); def != "" {
		return []string{def}
	}
	return nil
}

// Bool 读一个 switch 配置：只认 "true"/"false"，其他一律按下一层回落。
func Bool(db *gorm.DB, key string) bool {
	for i, raw := range candidates(db, key) {
		switch strings.TrimSpace(raw) {
		case "true":
			return true
		case "false":
			return false
		}
		if i == 0 {
			logger.Warn("businessconfig: key %q 值 %q 不是合法 switch，尝试回落", key, raw)
		}
	}
	return false
}

// Int 读一个 number 配置并截成整数。缺省 / 非法一律回落到注册默认；仍拿不到时 0。
func Int(db *gorm.DB, key string) int {
	for i, raw := range candidates(db, key) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if v, err := strconv.Atoi(trimmed); err == nil {
			return v
		}
		if f, err := strconv.ParseFloat(trimmed, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			if math.Trunc(f) != f {
				logger.Warn("businessconfig: key %q 值 %q 不是整数，按截断处理", key, raw)
			}
			return int(f)
		}
		if i == 0 {
			logger.Warn("businessconfig: key %q 值 %q 无法解析为整数，尝试回落", key, raw)
		}
	}
	return 0
}

// Float 读一个 number 配置成 float64。缺省 / 非法回落到注册默认或 0。
func Float(db *gorm.DB, key string) float64 {
	for i, raw := range candidates(db, key) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if f, err := strconv.ParseFloat(trimmed, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f
		}
		if i == 0 {
			logger.Warn("businessconfig: key %q 值 %q 无法解析为数字，尝试回落", key, raw)
		}
	}
	return 0
}

// String 读一个 text 或 radio 配置成字符串。缺省回落到注册默认（未注册则空串）。
// 不做类型校验——text / radio 的存储就是原始字符串。
func String(db *gorm.DB, key string) string {
	if raw, ok := rawValue(db, key); ok {
		return raw
	}
	return fallbackValue(key)
}

// Choice 读一个 radio 配置，返回 value 与候选项里的 label；
// 若值不在候选项，label 返回空串。业务展示「用户选的是哪一档」用这个。
func Choice(db *gorm.DB, key string) (value string, label string) {
	value = String(db, key)
	if d, exists := GetDef(key); exists {
		for _, o := range d.ResolvedOptions().Options {
			if o.Value == value {
				return value, o.Label
			}
		}
	}
	return value, ""
}

// Strings 读一个 multiselect 配置。DB 值解析失败时回落到注册默认；仍失败返回空数组。
// 与业务代码「零值就是没选」的口径一致。
func Strings(db *gorm.DB, key string) []string {
	for i, raw := range candidates(db, key) {
		if arr, ok := parseStringsLiteral(raw); ok {
			return arr
		}
		if i == 0 {
			logger.Warn("businessconfig: key %q 值 %q 不是合法 JSON 数组，尝试回落", key, raw)
		}
	}
	return []string{}
}

// parseStringsLiteral 把一段 raw（应为 JSON 数组）解析成 []string；ok=false 表示语法失败。
// 数组里的非字符串元素直接跳过（不整体判定非法），对老数据宽容一点。
func parseStringsLiteral(raw string) ([]string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, false
	}
	var arr []interface{}
	if err := decodeJSON([]byte(trimmed), &arr); err != nil || arr == nil {
		return nil, false
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out, true
}

// JSON 读一个 json 配置。DB 值解析失败时回落到注册默认；仍失败返回空 map。
// 值以 json.Number 形式解析（不丢精度）；调用方按需 .(json.Number).Float64()。
func JSON(db *gorm.DB, key string) map[string]interface{} {
	for i, raw := range candidates(db, key) {
		if m, ok := parseJSONLiteral(raw); ok {
			return m
		}
		if i == 0 {
			logger.Warn("businessconfig: key %q 值 %q 不是合法 JSON 对象，尝试回落", key, raw)
		}
	}
	return map[string]interface{}{}
}

func parseJSONLiteral(raw string) (map[string]interface{}, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, false
	}
	out := map[string]interface{}{}
	if err := decodeJSON([]byte(trimmed), &out); err != nil {
		return nil, false
	}
	return out, true
}

// BoolField 从 json 类型配置里取一个布尔字段；缺字段回落到 defaultVal。
func BoolField(db *gorm.DB, key, field string, defaultVal bool) bool {
	obj := JSON(db, key)
	if v, ok := obj[field].(bool); ok {
		return v
	}
	return defaultVal
}

// IntField 从 json 类型配置里取一个整数字段；缺字段或非法回落到 defaultVal。
// 支持 JSON 数字与字符串数字（如 "2"）两种落库形态（对齐首个应用参考实现 businessConfigDecimal）。
func IntField(db *gorm.DB, key, field string, defaultVal int) int {
	obj := JSON(db, key)
	return intFieldFromValue(obj[field], defaultVal)
}

// intFieldFromValue 独立出来方便测试：把 JSON 值转成整数，非法或小数一律回落。
// 与首个应用参考实现 businessConfigDecimal 语义一致但不设上下界（业务侧自己判）。
func intFieldFromValue(value interface{}, fallback int) int {
	var number float64
	switch v := value.(type) {
	case json.Number:
		parsed, err := v.Float64()
		if err != nil {
			return fallback
		}
		number = parsed
	case float64:
		number = v
	case int:
		number = float64(v)
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return fallback
		}
		number = parsed
	default:
		return fallback
	}
	if math.IsNaN(number) || math.IsInf(number, 0) || math.Trunc(number) != number {
		return fallback
	}
	if number > 1<<31-1 || number < -1<<31 {
		return fallback
	}
	return int(number)
}
