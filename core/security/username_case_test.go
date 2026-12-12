package security

import (
	"testing"
)

// 找回流程按用户名查账号：大小写变体必须得到同样的结论（写侧由 core/user 规范小写，
// 查询入口在这里再规范一次，防应用直接传原始输入在 PostgreSQL 上查空）。
func TestForgotLookupCaseConsistent(t *testing.T) {
	db := newTestDB(t)
	seedUser(t, db, "recoverme")
	// 未配安全问题的账号：三种写法应得到同一个结论（同为错误或同为成功）。
	_, errA := GetSecurityQuestionsByUsername(db, "recoverme")
	_, errB := GetSecurityQuestionsByUsername(db, "RECOVERME")
	_, errC := GetSecurityQuestionsByUsername(db, " RecoverMe ")
	if (errA == nil) != (errB == nil) || (errA == nil) != (errC == nil) {
		t.Fatalf("大小写/空格改变了查询结论: %v / %v / %v", errA, errB, errC)
	}
	// 未命中路径也要一致：不存在的大小写组合应同样报错。
	if _, err := GetSecurityQuestionsByUsername(db, "ghost-9"); err == nil {
		t.Fatal("不存在的用户应报错")
	}
}
