// Package ical 提供 iCalendar（RFC 5545）订阅的最小实现：
// VCALENDAR 文本构建（转义、75 字节折行、全天/时刻两种 DTSTART）与
// 只读订阅令牌（每成员一枚、可吊销）。家庭日历的 iCal 出站走它——
// 家人把订阅链接导入手机自带日历即可准时提醒，不依赖任何推送通道。
package ical

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/model"

	"gorm.io/gorm"
)

// Token 是日历订阅令牌：一个成员在一个空间一枚，可吊销。
// 明文令牌只在生成时返回一次（与管理端建号的初始密码同口径）。
type Token struct {
	ID        uint       `gorm:"primarykey" json:"id"`
	UserID    uint       `gorm:"not null;index" json:"user_id"`
	SpaceID   uint       `gorm:"not null;index" json:"space_id"`
	TokenHash string     `gorm:"size:64;not null;uniqueIndex" json:"-"` // sha256(plain)
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

// TableName 固定表名：默认复数会推导成通用名 tokens，容易与应用/其它模块同名表冲突。
func (Token) TableName() string { return "ical_tokens" }

func init() {
	database.RegisterModels(&Token{})
	model.Register(model.Spec{Table: "ical_tokens", Owner: "ical", Bundle: model.BundleAdvisory, Comment: "日历订阅令牌"})
}

// GenerateToken 生成订阅令牌：明文返回一次，库存 sha256 哈希。
// 每次生成一枚新令牌；旧令牌由调用方按需吊销（明文无法找回）。
func GenerateToken(db *gorm.DB, userID uint, spaceID uint) (plain string, token Token, err error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", Token{}, err
	}
	plain = hex.EncodeToString(b)
	token = Token{UserID: userID, SpaceID: spaceID, TokenHash: hashToken(plain)}
	if err := db.Create(&token).Error; err != nil {
		return "", Token{}, err
	}
	return plain, token, nil
}

// RevokeToken 吊销令牌（只能吊销自己的）。
func RevokeToken(db *gorm.DB, userID uint, tokenID uint) error {
	now := time.Now()
	result := db.Model(&Token{}).
		Where("id = ? AND user_id = ? AND revoked_at IS NULL", tokenID, userID).
		Update("revoked_at", now)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return errors.New("令牌不存在或已吊销")
	}
	return nil
}

// ValidateToken 校验明文令牌：存在、未吊销。返回归属的用户与空间。
func ValidateToken(db *gorm.DB, plain string) (userID uint, spaceID uint, err error) {
	if plain == "" {
		return 0, 0, errors.New("令牌为空")
	}
	var token Token
	if err := db.Where("token_hash = ? AND revoked_at IS NULL", hashToken(plain)).
		First(&token).Error; err != nil {
		return 0, 0, errors.New("订阅令牌无效或已吊销")
	}
	return token.UserID, token.SpaceID, nil
}

func hashToken(plain string) string {
	// sha256 足够：令牌是 24 字节随机数的高熵串，不需要 bcrypt 慢哈希。
	sum := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(sum[:])
}

// VEvent 是一条日历事件。
type VEvent struct {
	UID         string
	Summary     string
	Start       time.Time
	End         *time.Time // 空表示只给 DTSTART
	AllDay      bool
	Description string
	Location    string
	// RRule 如 "FREQ=YEARLY"（生日）；空则不输出。
	RRule string
}

// sanitizeToken 去掉 UID / RRULE 里的换行。两者是结构化值，不能走 escapeText
// （会把逗号、分号也转义掉），但必须防 CRLF 注入出额外的属性行或 VEVENT。
func sanitizeToken(s string) string {
	return strings.NewReplacer("\r", "", "\n", "").Replace(s)
}

// Render 输出 VCALENDAR 文本。now 用作全事件的 DTSTAMP。
func Render(calendarName string, events []VEvent, now time.Time) string {
	var b strings.Builder
	b.WriteString("BEGIN:VCALENDAR\r\n")
	b.WriteString("VERSION:2.0\r\n")
	b.WriteString("PRODID:-//TechFunWay//fungo ical//CN\r\n")
	b.WriteString("CALSCALE:GREGORIAN\r\n")
	if calendarName != "" {
		b.WriteString(line("X-WR-CALNAME", escapeText(calendarName)))
	}
	stamp := now.UTC().Format("20060102T150405Z")
	for _, e := range events {
		b.WriteString("BEGIN:VEVENT\r\n")
		b.WriteString(line("UID", sanitizeToken(e.UID)))
		b.WriteString(line("DTSTAMP", stamp))
		b.WriteString(line("SUMMARY", escapeText(e.Summary)))
		if e.AllDay {
			b.WriteString(line("DTSTART;VALUE=DATE", e.Start.Format("20060102")))
			end := e.Start.AddDate(0, 0, 1)
			if e.End != nil {
				end = *e.End
			}
			b.WriteString(line("DTEND;VALUE=DATE", end.Format("20060102")))
		} else {
			b.WriteString(line("DTSTART", e.Start.UTC().Format("20060102T150405Z")))
			end := e.Start.Add(time.Hour)
			if e.End != nil {
				end = *e.End
			}
			b.WriteString(line("DTEND", end.UTC().Format("20060102T150405Z")))
		}
		if e.RRule != "" {
			b.WriteString(line("RRULE", sanitizeToken(e.RRule)))
		}
		if e.Description != "" {
			b.WriteString(line("DESCRIPTION", escapeText(e.Description)))
		}
		if e.Location != "" {
			b.WriteString(line("LOCATION", escapeText(e.Location)))
		}
		b.WriteString("END:VEVENT\r\n")
	}
	b.WriteString("END:VCALENDAR\r\n")
	return foldLines(b.String())
}

// escapeText 处理 RFC 5545 的保留字符与换行。
func escapeText(s string) string {
	replacer := strings.NewReplacer("\\", "\\\\", ";", "\\;", ",", "\\,", "\n", "\\n", "\r", "")
	return replacer.Replace(s)
}

// line 输出一行 NAME:VALUE（不折行，foldLines 统一处理）。
func line(name, value string) string {
	return name + ":" + value + "\r\n"
}

// foldLines 按 RFC 5545 把超过 75 字节的行折行（续行以空格开头）。
// 以字节为单位切（UTF-8 中文一行很长是常态），切点绝不落在多字节序列中间。
func foldLines(content string) string {
	var out strings.Builder
	for _, line := range strings.Split(content, "\r\n") {
		if line == "" {
			continue
		}
		out.WriteString(foldOne(line))
		out.WriteString("\r\n")
	}
	return out.String()
}

func foldOne(line string) string {
	if len(line) <= 75 {
		return line
	}
	var b strings.Builder
	first := cutSafe(line, 75)
	b.WriteString(first)
	// 剩余部分必须从安全切点继续推进，否则续行会从多字节序列中间开始。
	rest := line[len(first):]
	for len(rest) > 0 {
		limit := 74 // 续行以一个空格开头
		if len(rest) < limit {
			limit = len(rest)
		}
		piece := cutSafe(rest, limit)
		b.WriteString("\r\n ")
		b.WriteString(piece)
		rest = rest[len(piece):]
	}
	return b.String()
}

// cutSafe 在不超过 max 字节的前提下截断，避免切断 UTF-8 多字节序列。
func cutSafe(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut-- // 回退到 UTF-8 首字节
	}
	return s[:cut]
}
