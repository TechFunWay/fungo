package money

import "testing"

func TestMulDiv(t *testing.T) {
	cases := []struct {
		value, num, den int64
		want            int64
	}{
		{100, 1, 3, 33},
		{101, 1, 2, 51},   // 50.5 远离零
		{-101, 1, 2, -51}, // -50.5 远离零
		{10000, 850, 10000, 850},
		{199, 1, 100, 2},
		{0, 5, 3, 0},
	}
	for _, tc := range cases {
		if got := MulDiv(tc.value, tc.num, tc.den); got != tc.want {
			t.Fatalf("MulDiv(%d,%d,%d) = %d, want %d", tc.value, tc.num, tc.den, got, tc.want)
		}
	}
}

func TestApplyBasisPoints(t *testing.T) {
	if got := ApplyBasisPoints(10000, 850); got != 850 {
		t.Fatalf("8.5%% of 100 yuan = %d, want 850", got)
	}
	if got := ApplyBasisPoints(333, 5000); got != 167 { // 1.665 -> 1.67
		t.Fatalf("50%% of 3.33 = %d, want 167", got)
	}
}

func TestRoundToYuan(t *testing.T) {
	cases := []struct {
		cents int64
		mode  YuanRounding
		want  int64
	}{
		{12345, RoundNone, 12345},
		{12345, RoundFloor, 12300},
		{12345, RoundHalfUp, 12300},
		{12350, RoundHalfUp, 12400},
		{12301, RoundCeil, 12400},
		{12300, RoundCeil, 12300},
		{-12345, RoundFloor, -12400},
		{-12345, RoundCeil, -12300},
	}
	for _, tc := range cases {
		if got := RoundToYuan(tc.cents, tc.mode); got != tc.want {
			t.Fatalf("RoundToYuan(%d,%s) = %d, want %d", tc.cents, tc.mode, got, tc.want)
		}
	}
}

func TestAllocate(t *testing.T) {
	cases := []struct {
		total   int64
		weights []int64
		want    []int64
	}{
		{100, []int64{1, 1, 1}, []int64{34, 33, 33}},
		{100, []int64{1, 2, 3}, []int64{17, 33, 50}},
		{1, []int64{1, 1, 1}, []int64{1, 0, 0}},
		{-100, []int64{1, 1, 1}, []int64{-34, -33, -33}},
		{100, []int64{0, 1, 0}, []int64{0, 100, 0}},
	}
	for _, tc := range cases {
		got, err := Allocate(tc.total, tc.weights)
		if err != nil {
			t.Fatalf("Allocate(%d,%v): %v", tc.total, tc.weights, err)
		}
		if len(got) != len(tc.want) {
			t.Fatalf("len = %d", len(got))
		}
		var sum int64
		for i := range got {
			sum += got[i]
			if got[i] != tc.want[i] {
				t.Fatalf("Allocate(%d,%v) = %v, want %v", tc.total, tc.weights, got, tc.want)
			}
		}
		if sum != tc.total {
			t.Fatalf("sum = %d, want %d", sum, tc.total)
		}
	}
}

func TestAllocateErrors(t *testing.T) {
	if _, err := Allocate(100, nil); err == nil {
		t.Fatal("empty weights should error")
	}
	if _, err := Allocate(100, []int64{0, 0}); err == nil {
		t.Fatal("zero weights should error")
	}
	if _, err := Allocate(100, []int64{1, -1}); err == nil {
		t.Fatal("negative weight should error")
	}
}

func TestParseAndFormat(t *testing.T) {
	cases := []struct {
		raw  string
		want int64
	}{
		{"1234.56", 123456},
		{"¥1,234.56", 123456},
		{"1.5", 150},
		{"1.", 100},
		{".5", 50},
		{"-0.05", -5},
		{"+12", 1200},
	}
	for _, tc := range cases {
		got, err := Parse(tc.raw)
		if err != nil || got != tc.want {
			t.Fatalf("Parse(%q) = %d, %v; want %d", tc.raw, got, err, tc.want)
		}
		if round, err := Parse(Format(got)); err != nil || round != got {
			t.Fatalf("Parse(Format(%d)) = %d, %v", got, round, err)
		}
	}
	for _, bad := range []string{"", "abc", "1.234", "1..2", "-", "12元"} {
		if _, err := Parse(bad); err == nil {
			t.Fatalf("Parse(%q) should error", bad)
		}
	}
}

func TestFormatThousands(t *testing.T) {
	cases := []struct {
		cents int64
		want  string
	}{
		{123456789, "1,234,567.89"},
		{-123456789, "-1,234,567.89"},
		{5, "0.05"},
		{0, "0.00"},
	}
	for _, tc := range cases {
		if got := FormatThousands(tc.cents); got != tc.want {
			t.Fatalf("FormatThousands(%d) = %q, want %q", tc.cents, got, tc.want)
		}
	}
}

// 最小整数取负会溢出成自身，格式化和分摊都必须在入口挡住。
func TestMinInt64DoesNotOverflow(t *testing.T) {
	const min = -1 << 63
	if got := Format(min); got != "-92233720368547758.08" {
		t.Fatalf("Format(MinInt64) = %q", got)
	}
	if got := FormatThousands(min); got != "-92,233,720,368,547,758.08" {
		t.Fatalf("FormatThousands(MinInt64) = %q", got)
	}
	if _, err := Allocate(min, []int64{1}); err == nil {
		t.Fatal("MinInt64 分摊应直接报错，不能溢出后继续算")
	}
}

func TestSum(t *testing.T) {
	if got := Sum(100, -30, 5); got != 75 {
		t.Fatalf("Sum = %d", got)
	}
}
