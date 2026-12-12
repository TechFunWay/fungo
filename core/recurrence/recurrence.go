// Package recurrence 是底座调度器之上的周期任务语义层。
//
// kit/scheduler 负责「何时跑」（间隔/每日时刻），本包负责「下次到期是哪天」的
// 领域语义：每 N 天、每周几、每月几号、按完成时间推算。家务轮值、资产保修、
// 体检复查、车辆保养等模块共用这一套规则，到期生成 occurrence 落各自的表。
//
// Next 是纯函数：给定规则与基准时间，返回严格晚于基准的下一个到期日。
// 所有日期都截断到「当天零点」，跨月收敛（31 号在小月取月末）。
package recurrence

import (
	"encoding/json"
	"fmt"
	"time"
)

// 规则类型。interval 与 after_completion 的区别只在语义：前者按排班基准推算，
// 后者按上次完成时间推算（滤芯换了才开始数 90 天）。计算上两者等价。
const (
	KindInterval       = "interval"
	KindWeekly         = "weekly"
	KindMonthly        = "monthly"
	KindAfterCompltion = "after_completion"
)

// Rule 是一条周期规则，JSON 存各业务模块自己的表。
type Rule struct {
	Kind         string `json:"kind"`
	IntervalDays int    `json:"interval_days,omitempty"`
	// Weekdays 生效的星期，time.Weekday 语义（0=周日 … 6=周六）。weekly 必填。
	Weekdays []int `json:"weekdays,omitempty"`
	// MonthDay 每月几号（1-31）。monthly 必填；大月没有的日子收敛到月末。
	MonthDay int `json:"month_day,omitempty"`
	// AfterDays 完成后 N 天到期。after_completion 必填。
	AfterDays int `json:"after_days,omitempty"`
}

// ParseRule 从模块表里的 JSON 文本解析规则；空文本是错误（规则必填）。
func ParseRule(raw string) (Rule, error) {
	var r Rule
	if raw == "" {
		return r, fmt.Errorf("recurrence: 规则为空")
	}
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		return r, fmt.Errorf("recurrence: 规则 JSON 非法: %w", err)
	}
	if err := r.Validate(); err != nil {
		return r, err
	}
	return r, nil
}

// intervalDays 取规则的有效间隔天数（interval 用 interval_days，
// after_completion 用 after_days）。
func (r Rule) intervalDays() (int, error) {
	if r.Kind == KindAfterCompltion {
		if r.AfterDays <= 0 {
			return 0, fmt.Errorf("recurrence: after_completion 需要 after_days > 0")
		}
		return r.AfterDays, nil
	}
	if r.IntervalDays <= 0 {
		return 0, fmt.Errorf("recurrence: interval 需要 interval_days > 0")
	}
	return r.IntervalDays, nil
}

// Validate 校验规则本身。带病配置应当在写入时就退回，不让它流进每日扫描。
func (r Rule) Validate() error {
	switch r.Kind {
	case KindInterval, KindAfterCompltion:
		if _, err := r.intervalDays(); err != nil {
			return err
		}
	case KindWeekly:
		if len(r.Weekdays) == 0 {
			return fmt.Errorf("recurrence: weekly 需要 weekdays")
		}
		for _, w := range r.Weekdays {
			if w < 0 || w > 6 {
				return fmt.Errorf("recurrence: weekday %d 超出 0-6", w)
			}
		}
	case KindMonthly:
		if r.MonthDay < 1 || r.MonthDay > 31 {
			return fmt.Errorf("recurrence: monthly 需要 month_day 在 1-31")
		}
	default:
		return fmt.Errorf("recurrence: 未知规则类型 %q", r.Kind)
	}
	return nil
}

// Next 返回严格晚于 base 的下一个到期日（当天零点）。base 是上一次到期或
// 上一次完成时间；规则非法时返回 base 原值——先 Validate，别让坏规则走到这。
func Next(r Rule, base time.Time) time.Time {
	day := func(t time.Time) time.Time {
		y, m, d := t.Date()
		return time.Date(y, m, d, 0, 0, 0, 0, t.Location())
	}
	start := day(base)

	switch r.Kind {
	case KindInterval, KindAfterCompltion:
		days, _ := r.intervalDays()
		return start.AddDate(0, 0, days)

	case KindWeekly:
		inSet := map[int]bool{}
		for _, w := range r.Weekdays {
			inSet[w] = true
		}
		// 从 base 次日起找第一个命中星期的日子；最多扫 7 天。
		next := start.AddDate(0, 0, 1)
		for i := 0; i < 7; i++ {
			if inSet[int(next.Weekday())] {
				return next
			}
			next = next.AddDate(0, 0, 1)
		}
		return next

	case KindMonthly:
		y, m, _ := start.Date()
		first := time.Date(y, m, 1, 0, 0, 0, 0, start.Location())
		// 逐月找第一个「收敛日严格晚于 base」的月份；最多扫 32 个月必有解。
		for i := 0; i < 32; i++ {
			lastDay := time.Date(first.Year(), first.Month()+1, 0, 0, 0, 0, 0, first.Location()).Day()
			d := r.MonthDay
			if d > lastDay {
				d = lastDay
			}
			candidate := time.Date(first.Year(), first.Month(), d, 0, 0, 0, 0, first.Location())
			if candidate.After(start) {
				return candidate
			}
			first = first.AddDate(0, 1, 0)
		}
		return start

	default:
		return start
	}
}

// CatchUp 从 after 起把 (after, until] 里的全部到期日按序返回，供每日扫描
// 补生成逾期 occurrence（幂等键由调用方用 item+due_date 保证）。
func CatchUp(r Rule, after, until time.Time) []time.Time {
	var out []time.Time
	next := Next(r, after)
	for i := 0; i < 366 && !next.After(until); i++ {
		out = append(out, next)
		next = Next(r, next)
	}
	return out
}
