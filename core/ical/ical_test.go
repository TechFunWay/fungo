package ical

import (
	"strings"
	"testing"
	"time"

	"github.com/TechFunWay/fungo/core/model"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func icalTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&Token{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

// 令牌表必须固定命名并登记进 core/model，避免默认复数 tokens 与别的模块撞表。
func TestTokenTableNameAndModelRegistration(t *testing.T) {
	if got := (Token{}).TableName(); got != "ical_tokens" {
		t.Fatalf("TableName = %q, want ical_tokens", got)
	}
	spec, ok := model.ByTable("ical_tokens")
	if !ok || spec.Owner != "ical" || spec.Bundle != model.BundleAdvisory {
		t.Fatalf("model registry = %+v, ok=%v", spec, ok)
	}
	if !icalTestDB(t).Migrator().HasTable("ical_tokens") {
		t.Fatal("ical_tokens 表未建立")
	}
}

func TestRenderStructure(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	start := time.Date(2026, 12, 5, 18, 30, 0, 0, time.UTC)
	events := []VEvent{
		{UID: "cal_event-1@familyhub", Summary: "奶奶生日", AllDay: true,
			Start: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC), RRule: "FREQ=YEARLY"},
		{UID: "cal_event-2@familyhub", Summary: "换滤芯", Start: start,
			Description: "空气净化器, 客厅; 别忘了\n顺手擦窗", Location: "客厅"},
	}
	out := Render("家庭日历", events, now)
	for _, want := range []string{
		"BEGIN:VCALENDAR", "VERSION:2.0", "X-WR-CALNAME:家庭日历",
		"UID:cal_event-1@familyhub", "DTSTART;VALUE=DATE:20261220",
		"DTEND;VALUE=DATE:20261221", "RRULE:FREQ=YEARLY",
		"DTSTART:20261205T183000Z", "SUMMARY:换滤芯",
		"DESCRIPTION:空气净化器\\, 客厅\\; 别忘了\\n顺手擦窗",
		"END:VCALENDAR",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if !strings.Contains(out, "DTSTAMP:20261129T120000Z") {
		t.Fatal("DTSTAMP missing or wrong")
	}
}

// UID / RRULE 是结构化值，不能被 CRLF 注入出额外的属性行。
func TestRenderStripsInjectedLines(t *testing.T) {
	now := time.Now()
	out := Render("", []VEvent{{
		UID:     "a\r\nSUMMARY:伪造",
		Summary: "正常",
		Start:   now,
		RRule:   "FREQ=DAILY\r\nLOCATION:伪造",
	}}, now)
	if strings.Contains(out, "\r\nSUMMARY:伪造") || strings.Contains(out, "\r\nLOCATION:伪造") {
		t.Fatalf("CRLF 注入未被清理:\n%s", out)
	}
}

func TestEscape(t *testing.T) {
	if got := escapeText(`a,b;c\d`); got != `a\,b\;c\\d` {
		t.Fatalf("escape = %q", got)
	}
	if got := escapeText("两行\n字"); got != "两行\\n字" {
		t.Fatalf("newline escape = %q", got)
	}
}

func TestFoldLines(t *testing.T) {
	// 长中文描述：行必须 ≤75 字节且续行以空格开头，重组后与原文一致。
	long := strings.Repeat("描述内容很长很长", 30) // 约 240 字节
	out := foldOne("DESCRIPTION:" + escapeText(long))
	for _, l := range strings.Split(out, "\r\n") {
		if len(l) > 75 {
			t.Fatalf("line exceeds 75 bytes: %d", len(l))
		}
	}
	// 折行重组（去掉续行前导空格与换行）后必须还原。
	joined := strings.ReplaceAll(out, "\r\n ", "")
	if joined != "DESCRIPTION:"+escapeText(long) {
		t.Fatalf("fold changed content")
	}
	// 确认没有切断多字节序列：每行都能正常按 UTF-8 解码。
	for _, l := range strings.Split(out, "\r\n") {
		if !utf8Valid(l) {
			t.Fatalf("fold cut inside a rune: %q", l)
		}
	}
}

func utf8Valid(s string) bool {
	for _, r := range s {
		if r == 0xFFFD {
			return false
		}
	}
	return true
}

func TestTokenLifecycle(t *testing.T) {
	db := icalTestDB(t)
	plain, token, err := GenerateToken(db, 7, 3)
	if err != nil || plain == "" || token.ID == 0 {
		t.Fatalf("generate: %v", err)
	}
	uid, sid, err := ValidateToken(db, plain)
	if err != nil || uid != 7 || sid != 3 {
		t.Fatalf("validate: %v %d %d", err, uid, sid)
	}
	// 库里不存明文。
	var row Token
	db.First(&row, token.ID)
	if row.TokenHash == plain {
		t.Fatal("token hash must not equal plaintext")
	}
	if err := RevokeToken(db, 7, token.ID); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if _, _, err := ValidateToken(db, plain); err == nil {
		t.Fatal("revoked token must fail validation")
	}
	// 别人不能吊销我的令牌。
	plain2, tok2, _ := GenerateToken(db, 8, 3)
	if err := RevokeToken(db, 7, tok2.ID); err == nil {
		t.Fatal("another user must not revoke")
	}
	if _, _, err := ValidateToken(db, plain2); err != nil {
		t.Fatalf("other's token still valid: %v", err)
	}
	if _, _, err := ValidateToken(db, ""); err == nil {
		t.Fatal("empty token must fail")
	}
	if _, _, err := ValidateToken(db, "garbage"); err == nil {
		t.Fatal("garbage token must fail")
	}
}
