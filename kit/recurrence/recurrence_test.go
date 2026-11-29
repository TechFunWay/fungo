package recurrence

import (
	"encoding/json"
	"testing"
	"time"
)

func mustDate(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.ParseInLocation("2006-01-02", s, time.Local)
	if err != nil {
		t.Fatalf("bad date %q: %v", s, err)
	}
	return v
}

func TestNext(t *testing.T) {
	cases := []struct {
		name string
		rule Rule
		base string
		want string
	}{
		{"interval", Rule{Kind: KindInterval, IntervalDays: 90}, "2026-01-01", "2026-04-01"},
		{"after_completion 等价 interval", Rule{Kind: KindAfterCompltion, AfterDays: 7}, "2026-11-29", "2026-12-06"},
		{"weekly 命中下一个周三", Rule{Kind: KindWeekly, Weekdays: []int{3}}, "2026-11-29", "2026-12-02"},     // 11-29 周日 → 12-02 周三
		{"weekly 当天不算，下周同日", Rule{Kind: KindWeekly, Weekdays: []int{0}}, "2026-11-29", "2026-12-06"},   // 11-29 本身周日 → 下个周日
		{"weekly 多天取最近", Rule{Kind: KindWeekly, Weekdays: []int{1, 3, 5}}, "2026-11-29", "2026-11-30"}, // 周一/三/五 → 下个周一 11-30
		{"monthly 31 号小月收敛月末", Rule{Kind: KindMonthly, MonthDay: 31}, "2026-04-15", "2026-04-30"},
		{"monthly 31 号大月取 31", Rule{Kind: KindMonthly, MonthDay: 31}, "2026-12-01", "2026-12-31"},
		{"monthly 基准之后本月还有日子", Rule{Kind: KindMonthly, MonthDay: 10}, "2026-11-05", "2026-11-10"},
		{"monthly 本月已过取下月", Rule{Kind: KindMonthly, MonthDay: 10}, "2026-11-20", "2026-12-10"},
		{"monthly 2 月收敛 28", Rule{Kind: KindMonthly, MonthDay: 31}, "2026-01-31", "2026-02-28"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.rule.Validate(); err != nil {
				t.Fatalf("validate: %v", err)
			}
			got := Next(tc.rule, mustDate(t, tc.base))
			if got.Format("2006-01-02") != tc.want {
				t.Fatalf("Next = %s, want %s", got.Format("2006-01-02"), tc.want)
			}
		})
	}
}

func TestWeeklyMultiDay(t *testing.T) {
	// 2026-11-29 是周日。周一(1)/周三(3)/周五(5) → 下一个是 11-30 周一。
	r := Rule{Kind: KindWeekly, Weekdays: []int{1, 3, 5}}
	got := Next(r, mustDate(t, "2026-11-29"))
	if got.Format("2006-01-02") != "2026-11-30" {
		t.Fatalf("Next = %s, want 2026-11-30", got.Format("2006-01-02"))
	}
}

func TestValidate(t *testing.T) {
	bad := []Rule{
		{Kind: "nope"},
		{Kind: KindInterval},
		{Kind: KindWeekly},
		{Kind: KindWeekly, Weekdays: []int{7}},
		{Kind: KindMonthly, MonthDay: 0},
		{Kind: KindMonthly, MonthDay: 32},
	}
	for i, r := range bad {
		if err := r.Validate(); err == nil {
			t.Fatalf("case %d: want error", i)
		}
	}
	good := Rule{Kind: KindWeekly, Weekdays: []int{0, 6}}
	if err := good.Validate(); err != nil {
		t.Fatalf("good rule rejected: %v", err)
	}
}

func TestParseRuleRoundtrip(t *testing.T) {
	raw := `{"kind":"monthly","month_day":15}`
	r, err := ParseRule(raw)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if r.Kind != KindMonthly || r.MonthDay != 15 {
		t.Fatalf("parsed = %+v", r)
	}
	out, err := json.Marshal(r)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	again, err := ParseRule(string(out))
	if err != nil || again.MonthDay != 15 {
		t.Fatalf("roundtrip broken: %v %+v", err, again)
	}
	if _, err := ParseRule(""); err == nil {
		t.Fatal("empty rule must fail")
	}
}

func TestCatchUp(t *testing.T) {
	r := Rule{Kind: KindInterval, IntervalDays: 3}
	got := CatchUp(r, mustDate(t, "2026-11-01"), mustDate(t, "2026-11-10"))
	want := []string{"2026-11-04", "2026-11-07", "2026-11-10"}
	if len(got) != len(want) {
		t.Fatalf("CatchUp = %v", got)
	}
	for i, g := range got {
		if g.Format("2006-01-02") != want[i] {
			t.Fatalf("CatchUp[%d] = %s, want %s", i, g.Format("2006-01-02"), want[i])
		}
	}
	if got := CatchUp(r, mustDate(t, "2026-11-07"), mustDate(t, "2026-11-10")); len(got) != 1 || got[0].Format("2006-01-02") != "2026-11-10" {
		t.Fatalf("strictly-after semantics broken: %v", got)
	}
	if got := CatchUp(r, mustDate(t, "2026-11-09"), mustDate(t, "2026-11-10")); len(got) != 0 {
		t.Fatalf("next due beyond window must be empty: %v", got)
	}
}
