package database

import "strings"

// IsUniqueViolation 报告错误是否由唯一键冲突引起。
//
// 三种驱动（SQLite / MySQL / PostgreSQL）的文案分别是
// "UNIQUE constraint failed"、"Duplicate entry"、"duplicate key value"，
// 统一在这里判断，避免 iam、space 等件各写一份字符串匹配。
func IsUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "unique") || strings.Contains(message, "duplicate")
}
