// Package money 是金额计算的纯函数层：金额统一用「分」（int64）表示，
// 提供分位四舍五入、比例计算、按权重分摊、抹零与解析/格式化。
//
// 为什么不用 float：0.1+0.2 之类的二进制误差在账单、分摊、抹零里会变成
// 真金白银的差错；本包全部走整数与 math/big，除法只在最后一步做半进位。
//
// 约定：
//   - 金额单位是分；正负号表示收入/支出或借贷方向。
//   - 四舍五入是「远离零」：0.5 分进位，-0.5 分也进位到 -1 分。
//   - 除数为 0 属于编程错误，MulDiv 直接 panic；业务输入请先校验。
package money

import (
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
)

// YuanRounding 是「抹零到元」的口径。
type YuanRounding string

const (
	// RoundNone 不抹零。
	RoundNone YuanRounding = "none"
	// RoundFloor 向下抹零（只舍不入）。
	RoundFloor YuanRounding = "floor"
	// RoundHalfUp 四舍五入到元。
	RoundHalfUp YuanRounding = "half_up"
	// RoundCeil 向上进整（只入不舍）。
	RoundCeil YuanRounding = "ceil"
)

// MulDiv 计算 value * numerator / denominator，结果四舍五入（远离零）。
// 用 big.Int 避免 int64 中间结果溢出；denominator 为 0 时 panic。
func MulDiv(value, numerator, denominator int64) int64 {
	if denominator == 0 {
		panic("money.MulDiv: denominator 不能为 0")
	}
	product := new(big.Int).Mul(big.NewInt(value), big.NewInt(numerator))
	divisor := big.NewInt(denominator)
	quotient, remainder := new(big.Int).QuoRem(product, divisor, new(big.Int))
	// |remainder| * 2 >= |denominator| 时向远离零方向进一位。
	twice := new(big.Int).Abs(remainder)
	twice.Lsh(twice, 1)
	if twice.Cmp(new(big.Int).Abs(divisor)) >= 0 {
		if product.Sign() >= 0 {
			quotient.Add(quotient, big.NewInt(1))
		} else {
			quotient.Sub(quotient, big.NewInt(1))
		}
	}
	if !quotient.IsInt64() {
		panic("money.MulDiv: 结果超出 int64")
	}
	return quotient.Int64()
}

// ApplyBasisPoints 按万分比计价：cents * bp / 10000，四舍五入。
// 例：10000 分（100 元）的 8.5% = 850 分（8.50 元）。
func ApplyBasisPoints(cents, bp int64) int64 {
	return MulDiv(cents, bp, 10000)
}

// RoundToYuan 按口径把金额抹到整元（仍以分返回）。
func RoundToYuan(cents int64, mode YuanRounding) int64 {
	switch mode {
	case RoundNone, "":
		return cents
	case RoundFloor:
		return floorDiv(cents, 100) * 100
	case RoundCeil:
		return ceilDiv(cents, 100) * 100
	case RoundHalfUp:
		return MulDiv(cents, 1, 100) * 100
	}
	return cents
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}
	return q
}

func ceilDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && (a < 0) == (b < 0) {
		q++
	}
	return q
}

// Allocate 按权重把 total 分摊成整数分，保证各份之和严格等于 total。
// 采用「最大余数法」：先按比例取整，剩下的分按余数从大到小逐分补齐，
// 余数相同按权重下标先后，结果稳定可复现。
//
// total 可为负（退款/冲减），结果同样按绝对值分摊后取负。
// weights 必须非空、非负且至少一个大于 0。
func Allocate(total int64, weights []int64) ([]int64, error) {
	if len(weights) == 0 {
		return nil, fmt.Errorf("分摊权重不能为空")
	}
	var sum int64
	for _, w := range weights {
		if w < 0 {
			return nil, fmt.Errorf("分摊权重不能为负")
		}
		sum += w
	}
	if sum == 0 {
		return nil, fmt.Errorf("分摊权重之和必须大于 0")
	}
	sign := int64(1)
	absTotal := total
	if absTotal < 0 {
		if absTotal == math.MinInt64 {
			return nil, fmt.Errorf("分摊金额超出可表示范围")
		}
		sign = -1
		absTotal = -absTotal
	}
	amounts := make([]int64, len(weights))
	remainders := make([]*big.Int, len(weights))
	distributed := int64(0)
	for i, w := range weights {
		if w == 0 {
			remainders[i] = big.NewInt(0)
			continue
		}
		product := new(big.Int).Mul(big.NewInt(absTotal), big.NewInt(w))
		q, r := new(big.Int).QuoRem(product, big.NewInt(sum), new(big.Int))
		amounts[i] = q.Int64()
		remainders[i] = r
		distributed += amounts[i]
	}
	leftover := absTotal - distributed
	// 每个非零权重的余数都小于 sum，leftover 一定小于非零权重个数；
	// 这里按余数从大到小补，最多补 leftover 次。
	for ; leftover > 0; leftover-- {
		best := -1
		for i, w := range weights {
			if w == 0 {
				continue
			}
			if best == -1 || remainders[i].Cmp(remainders[best]) > 0 {
				best = i
			}
		}
		if best == -1 {
			break
		}
		amounts[best]++
		remainders[best] = big.NewInt(-1) // 本轮已补，下一轮让给别的余数
	}
	for i := range amounts {
		amounts[i] *= sign
	}
	return amounts, nil
}

// Sum 求和。
func Sum(values ...int64) int64 {
	var total int64
	for _, v := range values {
		total += v
	}
	return total
}

// Parse 解析用户输入的金额为分：支持 ¥/￥/逗号/正负号与 1~2 位小数。
// 超过两位小数、空串、非数字一律报错，不做静默截断。
func Parse(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	s = strings.NewReplacer("¥", "", "￥", "", ",", "", " ", "").Replace(s)
	if s == "" {
		return 0, fmt.Errorf("金额不能为空")
	}
	negative := false
	switch s[0] {
	case '-':
		negative = true
		s = s[1:]
	case '+':
		s = s[1:]
	}
	if s == "" {
		return 0, fmt.Errorf("金额格式不正确")
	}
	parts := strings.Split(s, ".")
	if len(parts) > 2 {
		return 0, fmt.Errorf("金额格式不正确")
	}
	whole := parts[0]
	if whole == "" {
		whole = "0"
	}
	for _, r := range whole {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("金额包含非数字字符")
		}
	}
	frac := ""
	if len(parts) == 2 {
		frac = parts[1]
		if len(frac) > 2 {
			return 0, fmt.Errorf("金额最多两位小数")
		}
		for _, r := range frac {
			if r < '0' || r > '9' {
				return 0, fmt.Errorf("金额包含非数字字符")
			}
		}
		for len(frac) < 2 {
			frac += "0"
		}
	} else {
		frac = "00"
	}
	digits := whole + frac
	value, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("金额超出可表示范围")
	}
	if negative {
		value = -value
	}
	return value, nil
}

// Format 把分格式化成「1234.56」，负数保留符号。
func Format(cents int64) string {
	sign, abs := magnitude(cents)
	return fmt.Sprintf("%s%d.%02d", sign, abs/100, abs%100)
}

// FormatThousands 在 Format 基础上给整数部分加千分位：1,234.56。
func FormatThousands(cents int64) string {
	sign, abs := magnitude(cents)
	whole := strconv.FormatUint(abs/100, 10)
	var b strings.Builder
	for i, r := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	return fmt.Sprintf("%s%s.%02d", sign, b.String(), abs%100)
}

// magnitude 拆出符号与绝对值。负数取绝对值走无符号运算，
// 否则 math.MinInt64 取负会溢出成自身，格式化会输出「….-08」这种非法金额。
func magnitude(cents int64) (string, uint64) {
	if cents < 0 {
		return "-", -uint64(cents)
	}
	return "", uint64(cents)
}
