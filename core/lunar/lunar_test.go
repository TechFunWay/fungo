package lunar

import (
	"testing"
	"time"
)

func fixedCST() *time.Location {
	return time.FixedZone("CST", 8*3600)
}

func TestFromTimeKnownDates(t *testing.T) {
	loc := fixedCST()
	cases := []struct {
		name               string
		year               int
		gregorianMonth     time.Month
		day                int
		wantYear           int
		wantMonth, wantDay int
	}{
		{"中秋节", 2026, time.September, 25, 2026, 8, 15},
		{"春节", 2026, time.February, 17, 2026, 1, 1},
		{"除夕（腊月廿九）", 2026, time.February, 16, 2025, 12, 29},
		{"闰六月十五", 2025, time.August, 8, 2025, -6, 15},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := FromTime(time.Date(tc.year, tc.gregorianMonth, tc.day, 12, 0, 0, 0, loc))
			if got.Year != tc.wantYear || got.Month != tc.wantMonth || got.Day != tc.wantDay {
				t.Fatalf("expected lunar %d-%d-%d, got %d-%d-%d",
					tc.wantYear, tc.wantMonth, tc.wantDay, got.Year, got.Month, got.Day)
			}
		})
	}
}

func TestToSolarKnownDates(t *testing.T) {
	loc := fixedCST()
	cases := []struct {
		name             string
		year, month, day int
		want             string
	}{
		{"农历2026八月十五（中秋）", 2026, 8, 15, "2026-09-25"},
		{"农历2026正月初一（春节）", 2026, 1, 1, "2026-02-17"},
		{"农历2025闰六月十五", 2025, -6, 15, "2025-08-08"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ToSolar(tc.year, tc.month, tc.day, loc)
			if err != nil {
				t.Fatal(err)
			}
			if got.Format("2006-01-02") != tc.want {
				t.Fatalf("expected %s, got %s", tc.want, got.Format("2006-01-02"))
			}
		})
	}
}

func TestToSolarDayThirtyFallsBackToLastDay(t *testing.T) {
	loc := fixedCST()
	// 农历2025年腊月只有二十九天，三十应回退到除夕 2026-02-16。
	got, err := ToSolar(2025, 12, 30, loc)
	if err != nil {
		t.Fatal(err)
	}
	if want := "2026-02-16"; got.Format("2006-01-02") != want {
		t.Fatalf("expected %s, got %s", want, got.Format("2006-01-02"))
	}
}

func TestToSolarLeapMonthFallsBackToRegularMonth(t *testing.T) {
	loc := fixedCST()
	// 2026 年没有闰六月，闰六月十五应回退为六月十五。
	got, err := ToSolar(2026, -6, 15, loc)
	if err != nil {
		t.Fatal(err)
	}
	lunarDate := FromTime(got)
	if lunarDate.Year != 2026 || lunarDate.Month != 6 || lunarDate.Day != 15 {
		t.Fatalf("expected lunar 2026-6-15, got %d-%d-%d", lunarDate.Year, lunarDate.Month, lunarDate.Day)
	}
}

func TestNextOccurrenceAdvancesYearly(t *testing.T) {
	loc := fixedCST()
	anchor := Date{Year: 1990, Month: 8, Day: 15}
	from := time.Date(2026, 9, 20, 8, 30, 0, 0, loc)
	got, err := NextOccurrence(anchor, from, loc, 1)
	if err != nil {
		t.Fatal(err)
	}
	// 2026 年八月十五（中秋）是 9 月 25 日。
	want := time.Date(2026, time.September, 25, 8, 30, 0, 0, loc)
	if !got.Equal(want) {
		t.Fatalf("expected %v, got %v", want, got)
	}
	// 再完成一次应推进到 2027 年的八月十五。
	next, err := NextOccurrence(anchor, got, loc, 1)
	if err != nil {
		t.Fatal(err)
	}
	check := FromTime(next)
	if check.Year != 2027 || check.Month != 8 || check.Day != 15 {
		t.Fatalf("expected lunar 2027-8-15, got %d-%d-%d", check.Year, check.Month, check.Day)
	}
}

func TestNextOccurrenceBeforeDateUsesSameYear(t *testing.T) {
	loc := fixedCST()
	anchor := Date{Year: 2000, Month: 8, Day: 15}
	from := time.Date(2026, 1, 1, 9, 0, 0, 0, loc)
	got, err := NextOccurrence(anchor, from, loc, 1)
	if err != nil {
		t.Fatal(err)
	}
	if want := "2026-09-25"; got.Format("2006-01-02") != want {
		t.Fatalf("expected %s, got %s", want, got.Format("2006-01-02"))
	}
}

func TestNextOccurrenceLunarTwelfthMonthAcrossGregorianYear(t *testing.T) {
	loc := fixedCST()
	// 腊月初八锚点：2026 年 1 月已过腊月初八（2026-01-26 属乙巳年腊月初八，未来），验证落在当年。
	anchor := Date{Year: 2000, Month: 12, Day: 8}
	from := time.Date(2026, 9, 1, 8, 0, 0, 0, loc)
	got, err := NextOccurrence(anchor, from, loc, 1)
	if err != nil {
		t.Fatal(err)
	}
	check := FromTime(got)
	if check.Month != 12 || check.Day != 8 {
		t.Fatalf("expected lunar 12-8, got %d-%d", check.Month, check.Day)
	}
}

func TestNextOccurrenceLeapMonthAnchorWithoutLeapYear(t *testing.T) {
	loc := fixedCST()
	anchor := Date{Year: 2025, Month: -6, Day: 15}
	from := time.Date(2026, 9, 20, 8, 0, 0, 0, loc)
	got, err := NextOccurrence(anchor, from, loc, 1)
	if err != nil {
		t.Fatal(err)
	}
	// 2027 年没有闰六月，应回退到六月十五（2027-07-18）。
	if want := "2027-07-18"; got.Format("2006-01-02") != want {
		t.Fatalf("expected %s, got %s", want, got.Format("2006-01-02"))
	}
}

// interval>1 的年度序列必须按 anchor.Year 起算（anchor.Year+k*interval），
// 不能因为查询发生在农历年末/年初而改变相位。
func TestNextOccurrenceIntervalAlignsToAnchorYear(t *testing.T) {
	loc := fixedCST()
	anchor := Date{Year: 1990, Month: 8, Day: 15}
	// 2026-01-01 仍属农历 2025 年；2026-1990=36 是 3 的倍数，下一次应是农历 2026 八月十五。
	from := time.Date(2026, 1, 1, 9, 0, 0, 0, loc)
	got, err := NextOccurrence(anchor, from, loc, 3)
	if err != nil {
		t.Fatal(err)
	}
	d := FromTime(got)
	if d.Year != 2026 || d.Month != 8 || d.Day != 15 {
		t.Fatalf("expected lunar 2026-8-15, got %d-%d-%d (%v)", d.Year, d.Month, d.Day, got)
	}
	if want := "2026-09-25"; got.Format("2006-01-02") != want {
		t.Fatalf("expected %s, got %s", want, got.Format("2006-01-02"))
	}
	// 同锚点、不同查询时间（已过当年八月十五）结果序列相位不变：下一次是 2029 年。
	next, err := NextOccurrence(anchor, time.Date(2026, 9, 20, 9, 0, 0, 0, loc), loc, 3)
	if err != nil {
		t.Fatal(err)
	}
	nd := FromTime(next)
	if nd.Year != 2026 || nd.Month != 8 || nd.Day != 15 {
		t.Fatalf("expected lunar 2026-8-15 for 2026-09-20, got %d-%d-%d (%v)", nd.Year, nd.Month, nd.Day, next)
	}
	after, err := NextOccurrence(anchor, got, loc, 3)
	if err != nil {
		t.Fatal(err)
	}
	ad := FromTime(after)
	if ad.Year != 2029 || ad.Month != 8 || ad.Day != 15 {
		t.Fatalf("expected next lunar 2029-8-15, got %d-%d-%d (%v)", ad.Year, ad.Month, ad.Day, after)
	}
}

// 农历每月重复跨闰月：2025 年有闰六月，从六月初一的下一次应是闰六月初一，而不是直接跳到七月。
func TestNextMonthlyOccurrenceVisitsLeapMonth(t *testing.T) {
	loc := fixedCST()
	from, err := ToSolar(2025, 6, 1, loc)
	if err != nil {
		t.Fatalf("ToSolar: %v", err)
	}
	got, err := NextMonthlyOccurrence(1, from, loc, 1)
	if err != nil {
		t.Fatalf("NextMonthlyOccurrence: %v", err)
	}
	d := FromTime(got)
	if d.Year != 2025 || d.Month != -6 || d.Day != 1 {
		t.Fatalf("expected lunar 2025 leap-6 day 1, got %d-%d-%d (%v)", d.Year, d.Month, d.Day, got)
	}
	// 从闰六月初一继续推进，应回到常规七月初一。
	next, err := NextMonthlyOccurrence(1, got, loc, 1)
	if err != nil {
		t.Fatalf("NextMonthlyOccurrence after leap: %v", err)
	}
	nd := FromTime(next)
	if nd.Year != 2025 || nd.Month != 7 || nd.Day != 1 {
		t.Fatalf("expected lunar 2025-7-1, got %d-%d-%d (%v)", nd.Year, nd.Month, nd.Day, next)
	}
}

func TestYearName(t *testing.T) {
	if got := YearName(2026); got != "丙午马年" {
		t.Fatalf("YearName(2026) = %q", got)
	}
}

func TestCalendarMonth(t *testing.T) {
	cells, err := CalendarMonth(2026, time.September, fixedCST())
	if err != nil {
		t.Fatalf("CalendarMonth: %v", err)
	}
	if len(cells) == 0 || len(cells)%7 != 0 {
		t.Fatalf("cells = %d, want multiple of 7", len(cells))
	}
	var mid *DayInfo
	inMonth := 0
	for i := range cells {
		if cells[i].InMonth {
			inMonth++
		}
		if cells[i].Year == 2026 && cells[i].Month == 9 && cells[i].Day == 25 {
			mid = &cells[i]
		}
	}
	if inMonth != 30 {
		t.Fatalf("in-month cells = %d, want 30", inMonth)
	}
	if mid == nil || mid.LunarMonth != 8 || mid.LunarDay != 15 || mid.Lunar != "十五" {
		t.Fatalf("2026-09-25 = %+v", mid)
	}
}
