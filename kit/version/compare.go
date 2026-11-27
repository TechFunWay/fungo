package version

import (
	"fmt"
	"strings"
)

// comparableVersion 保留数字标识的字符串形式，避免任意长度的合法版本号
// 在转换为机器整数时溢出。省略的 minor/patch 以 "0" 补齐。
type comparableVersion struct {
	core       [3]string
	prerelease []string
}

// Compare 按 SemVer 2.0.0 优先级比较 a 与 b，返回 -1、0 或 1。
//
// 为兼容项目现有版本号，允许一个可选的 v/V 前缀、首尾空白，以及省略
// minor/patch 的 1~3 段数字核心。核心与数字预发布标识禁止前导零；构建
// 元数据会校验但不参与优先级。空串、dev 和其他非法版本返回错误。
func Compare(a, b string) (int, error) {
	left, err := parseComparableVersion(a)
	if err != nil {
		return 0, fmt.Errorf("invalid left version: %w", err)
	}
	right, err := parseComparableVersion(b)
	if err != nil {
		return 0, fmt.Errorf("invalid right version: %w", err)
	}

	for i := 0; i < len(left.core); i++ {
		if cmp := compareNumericIdentifier(left.core[i], right.core[i]); cmp != 0 {
			return cmp, nil
		}
	}
	return comparePrerelease(left.prerelease, right.prerelease), nil
}

func parseComparableVersion(input string) (comparableVersion, error) {
	parsed := comparableVersion{core: [3]string{"0", "0", "0"}}
	invalid := func() (comparableVersion, error) {
		return comparableVersion{}, fmt.Errorf("invalid version %q", input)
	}

	v := strings.TrimSpace(input)
	if len(v) > 0 && (v[0] == 'v' || v[0] == 'V') {
		v = v[1:]
	}
	if v == "" {
		return invalid()
	}

	if plus := strings.IndexByte(v, '+'); plus >= 0 {
		if !validVersionIdentifiers(v[plus+1:], false) {
			return invalid()
		}
		v = v[:plus]
	}
	if dash := strings.IndexByte(v, '-'); dash >= 0 {
		pre := v[dash+1:]
		if !validVersionIdentifiers(pre, true) {
			return invalid()
		}
		parsed.prerelease = strings.Split(pre, ".")
		v = v[:dash]
	}

	parts := strings.Split(v, ".")
	if len(parts) > 3 {
		return invalid()
	}
	for i, part := range parts {
		if !isNumericIdentifier(part) || (len(part) > 1 && part[0] == '0') {
			return invalid()
		}
		parsed.core[i] = part
	}
	return parsed, nil
}

func isNumericIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func validVersionIdentifiers(s string, prerelease bool) bool {
	if s == "" {
		return false
	}
	for _, id := range strings.Split(s, ".") {
		if id == "" {
			return false
		}
		numeric := true
		for i := 0; i < len(id); i++ {
			c := id[i]
			switch {
			case c >= '0' && c <= '9':
			case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '-':
				numeric = false
			default:
				return false
			}
		}
		// 只有预发布的纯数字标识禁止前导零；构建元数据不受此限。
		if prerelease && numeric && len(id) > 1 && id[0] == '0' {
			return false
		}
	}
	return true
}

func compareNumericIdentifier(a, b string) int {
	// 已验证的数字标识没有前导零，先比长度再比字典序即可避免整数溢出。
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func comparePrerelease(a, b []string) int {
	if len(a) == 0 || len(b) == 0 {
		switch {
		case len(a) == 0 && len(b) == 0:
			return 0
		case len(a) == 0:
			return 1 // 正式版高于同核心的任意预发布版。
		default:
			return -1
		}
	}

	for i := 0; i < len(a) && i < len(b); i++ {
		left, right := a[i], b[i]
		if left == right {
			continue
		}
		leftNumeric, rightNumeric := isNumericIdentifier(left), isNumericIdentifier(right)
		switch {
		case leftNumeric && rightNumeric:
			return compareNumericIdentifier(left, right)
		case leftNumeric:
			return -1 // 数字标识低于非数字标识。
		case rightNumeric:
			return 1
		case left < right:
			return -1
		default:
			return 1
		}
	}

	switch {
	case len(a) < len(b):
		return -1
	case len(a) > len(b):
		return 1
	default:
		return 0
	}
}
