package version_test

import (
	"strings"
	"testing"

	"github.com/TechFunWay/appforge/core/version"
)

func TestCompare(t *testing.T) {
	tests := []struct {
		name string
		a, b string
		want int
	}{
		{name: "equal", a: "1.2.3", b: "1.2.3", want: 0},
		{name: "lower v prefix", a: "v1.2.3", b: "1.2.3", want: 0},
		{name: "upper v prefix", a: "V1.2.3", b: "1.2.3", want: 0},
		{name: "surrounding whitespace compatibility", a: "  v1.2.3  ", b: "1.2.3", want: 0},
		{name: "omitted minor and patch", a: "1", b: "1.0.0", want: 0},
		{name: "omitted patch", a: "1.2", b: "1.2.0", want: 0},
		{name: "patch", a: "1.2.4", b: "1.2.3", want: 1},
		{name: "minor", a: "1.3", b: "1.2.99", want: 1},
		{name: "major", a: "2", b: "1.999.999", want: 1},
		{name: "older", a: "0.9.9", b: "0.10.0", want: -1},
		{name: "build metadata ignored", a: "1.2.3+build.001", b: "1.2.3+other", want: 0},
		{name: "prerelease build metadata ignored", a: "1.2.3-rc.1+build.2", b: "V1.2.3-rc.1+build.1", want: 0},
		{name: "stable outranks prerelease", a: "1.2.3", b: "1.2.3-rc.1", want: 1},
		{name: "prerelease on newer core", a: "1.2.4-rc.1", b: "1.2.3", want: 1},
		{name: "numeric prerelease below alphanumeric", a: "1.0.0-1", b: "1.0.0-alpha", want: -1},
		{name: "longer prerelease set", a: "1.0.0-alpha.1", b: "1.0.0-alpha", want: 1},
		{name: "nonnumeric ASCII precedence", a: "1.0.0-beta", b: "1.0.0-alpha", want: 1},
		{name: "hyphen in prerelease", a: "1.0.0-alpha-2", b: "1.0.0-alpha-1", want: 1},
		{name: "nonnumeric prerelease may have leading zero", a: "1.0.0-01alpha", b: "1.0.0-1", want: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := version.Compare(tt.a, tt.b)
			if err != nil {
				t.Fatalf("Compare(%q, %q) error: %v", tt.a, tt.b, err)
			}
			if got != tt.want {
				t.Fatalf("Compare(%q, %q) = %d, want %d", tt.a, tt.b, got, tt.want)
			}
			reverse, err := version.Compare(tt.b, tt.a)
			if err != nil {
				t.Fatalf("reverse Compare error: %v", err)
			}
			if reverse != -tt.want {
				t.Fatalf("reverse Compare(%q, %q) = %d, want %d", tt.b, tt.a, reverse, -tt.want)
			}
		})
	}
}

func TestComparePrereleasePrecedence(t *testing.T) {
	ordered := []string{
		"1.0.0-alpha",
		"1.0.0-alpha.1",
		"1.0.0-alpha.beta",
		"1.0.0-beta",
		"1.0.0-beta.2",
		"1.0.0-beta.11",
		"1.0.0-rc.1",
		"1.0.0",
	}
	for i, a := range ordered {
		for j, b := range ordered {
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			got, err := version.Compare(a, b)
			if err != nil || got != want {
				t.Errorf("Compare(%q, %q) = (%d, %v), want (%d, nil)", a, b, got, err, want)
			}
		}
	}
}

func TestCompareHugeNumericIdentifiers(t *testing.T) {
	hundredNines := strings.Repeat("9", 100)
	tests := []struct {
		name string
		a, b string
		want int
	}{
		{
			name: "core compares by digits without overflow",
			a:    hundredNines + ".0.0",
			b:    strings.Repeat("9", 99) + "8.0.0",
			want: 1,
		},
		{
			name: "core length outranks lexicographic prefix",
			a:    "1" + strings.Repeat("0", 100),
			b:    hundredNines,
			want: 1,
		},
		{
			name: "prerelease compares by digits without overflow",
			a:    "1.0.0-" + hundredNines,
			b:    "1.0.0-" + strings.Repeat("9", 99) + "8",
			want: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := version.Compare(tt.a, tt.b)
			if err != nil || got != tt.want {
				t.Fatalf("Compare() = (%d, %v), want (%d, nil)", got, err, tt.want)
			}
		})
	}
}

func TestCompareRejectsInvalidVersions(t *testing.T) {
	invalid := []string{
		"",
		"   ",
		"dev",
		"v",
		"V",
		"vv1.0.0",
		"1.2.3.4",
		"1..2",
		".1",
		"1.",
		"-1.0.0",
		"+build",
		"1.0.0-",
		"1.0.0+",
		"1.0.0-alpha..1",
		"1.0.0+build..1",
		"01",
		"1.01",
		"1.0.01",
		"1.0.0-01",
		"1.0.0-alpha.01",
		"1.0.0-ä",
		"1.0.0_alpha",
		"1.0.0+build_foo",
		"1.0.0+build+again",
	}
	for _, value := range invalid {
		t.Run(value, func(t *testing.T) {
			if got, err := version.Compare(value, "2.0.0"); err == nil {
				t.Errorf("Compare(%q, valid) = (%d, nil), want error", value, got)
			}
			if got, err := version.Compare("2.0.0", value); err == nil {
				t.Errorf("Compare(valid, %q) = (%d, nil), want error", value, got)
			}
		})
	}
}
