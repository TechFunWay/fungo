package security

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/TechFunWay/fungo/core/auth"
	"github.com/TechFunWay/fungo/core/database"
)

// TestSetSecurityQuestionsCreateThenUpdate 锁定 SetSecurityQuestions 的行为契约：
// 首次调用创建唯一行；再次调用整行覆盖（不新增行）；旧答案立即失效、新答案可用。
func TestSetSecurityQuestionsCreateThenUpdate(t *testing.T) {
	db := newTestDB(t)
	u := seedUser(t, db, "alice")

	if err := SetSecurityQuestions(db, u.ID, "q1", "a1", "q2", "a2", "q3", "a3"); err != nil {
		t.Fatalf("first set: %v", err)
	}
	if n := countQuestionRows(t, db, u.ID); n != 1 {
		t.Fatalf("row count after first set = %d, want 1", n)
	}

	got, err := GetSecurityQuestions(db, u.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	want := map[string]string{"question1": "q1", "question2": "q2", "question3": "q3"}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("%s = %v, want %q", k, got[k], v)
		}
	}
	if got["has_questions"] != true {
		t.Fatalf("has_questions = %v, want true", got["has_questions"])
	}

	// 覆盖更新：同一 user 仍只有一行，问题文本替换。
	if err := SetSecurityQuestions(db, u.ID, "Q1!", "b1", "Q2!", "b2", "Q3!", "b3"); err != nil {
		t.Fatalf("second set: %v", err)
	}
	if n := countQuestionRows(t, db, u.ID); n != 1 {
		t.Fatalf("row count after update = %d, want 1", n)
	}
	got, _ = GetSecurityQuestions(db, u.ID)
	if got["question1"] != "Q1!" {
		t.Fatalf("question1 after update = %v, want Q1!", got["question1"])
	}
	// 新答案可验证，旧答案失效。
	if err := VerifyAnswers(db, u.Username, "b1", "b2", "b3", "", "", ""); err != nil {
		t.Fatalf("verify new answers: %v", err)
	}
	if err := VerifyAnswers(db, u.Username, "a1", "a2", "a3", "", "", ""); err == nil || err.Error() != "安全问题验证失败" {
		t.Fatalf("verify stale answers: got %v, want 安全问题验证失败", err)
	}
}

// TestSetSecurityQuestionsStoresBcryptNotPlaintext 锁定“答案必须哈希存储”：
// 库里存 bcrypt（$2 前缀），不等于明文，也不等于明文哈希前的任何直传值。
func TestSetSecurityQuestionsStoresBcryptNotPlaintext(t *testing.T) {
	db := newTestDB(t)
	u := seedUser(t, db, "alice")
	answers := []string{"我的答案1", "answer-2", "a3 spaces "}
	if err := SetSecurityQuestions(db, u.ID, "q1", answers[0], "q2", answers[1], "q3", answers[2]); err != nil {
		t.Fatalf("set: %v", err)
	}
	sq := loadQuestions(t, db, u.ID)
	for i, stored := range []string{sq.Answer1, sq.Answer2, sq.Answer3} {
		if !isBcryptHash(stored) {
			t.Fatalf("answer%d stored = %q, want bcrypt hash", i+1, stored)
		}
		if stored == answers[i] {
			t.Fatalf("answer%d stored as plaintext", i+1)
		}
		if !auth.VerifyPassword(stored, answers[i]) {
			t.Fatalf("answer%d bcrypt hash does not verify against raw", i+1)
		}
	}
}

// TestSetSecurityQuestionsAnswerLengthBoundary 锁定 72 字节边界（bcrypt 上限）：
// <=72 字节通过；>72 字节返回 ErrAnswerTooLong；且失败发生在任何写之前，
// 已有记录不被部分覆盖。
func TestSetSecurityQuestionsAnswerLengthBoundary(t *testing.T) {
	long73 := strings.Repeat("x", 73)
	long72bytesCJK := strings.Repeat("答", 24) // 24*3=72 字节，UTF-8 边界内
	long75bytesCJK := strings.Repeat("答", 25) // 75 字节，超限

	cases := []struct {
		name   string
		a1     string
		a2     string
		a3     string
		wantOK bool
	}{
		{"72字节ASCII", strings.Repeat("x", 72), "b", "c", true},
		{"73字节ASCII超长", long73, "b", "c", false},
		{"每个位置单独超长", "a", long73, "c", false},
		{"第三位超长", "a", "b", long73, false},
		{"72字节中文", long72bytesCJK, "b", "c", true},
		{"75字节中文", long75bytesCJK, "b", "c", false},
		{"空答案在库层允许", "", "b", "c", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := newTestDB(t)
			u := seedUser(t, db, "alice")
			err := SetSecurityQuestions(db, u.ID, "q1", tc.a1, "q2", tc.a2, "q3", tc.a3)
			if tc.wantOK && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !tc.wantOK {
				if !errors.Is(err, ErrAnswerTooLong) {
					t.Fatalf("got %v, want ErrAnswerTooLong", err)
				}
				if err.Error() != "安全问题答案不能超过72字节" {
					t.Fatalf("message = %q", err.Error())
				}
				if n := countQuestionRows(t, db, u.ID); n != 0 {
					t.Fatalf("超限时不应留下记录, got %d rows", n)
				}
			}
		})
	}

	// 已存在记录时超限更新失败，旧值保持可用。
	db := newTestDB(t)
	u := seedUser(t, db, "alice")
	if err := SetSecurityQuestions(db, u.ID, "q1", "a1", "q2", "a2", "q3", "a3"); err != nil {
		t.Fatalf("set: %v", err)
	}
	if err := SetSecurityQuestions(db, u.ID, "q1", "a1", "q2", long73, "q3", "a3"); !errors.Is(err, ErrAnswerTooLong) {
		t.Fatalf("update too long: got %v", err)
	}
	if err := VerifyAnswers(db, u.Username, "a1", "a2", "a3", "", "", ""); err != nil {
		t.Fatalf("旧答案应保持可用: %v", err)
	}
}

// TestGetSecurityQuestionsNoRow 锁定“未设置”与“设置过”的读取契约：
// 无记录返回空串 + has_questions=false 且无错误；不存在的 userID 同样处理；
// 返回 map 里永远不含答案字段。
func TestGetSecurityQuestionsNoRow(t *testing.T) {
	db := newTestDB(t)
	u := seedUser(t, db, "alice")

	for _, id := range []uint{u.ID, 9999} {
		got, err := GetSecurityQuestions(db, id)
		if err != nil {
			t.Fatalf("get userID=%d: %v", id, err)
		}
		if got["has_questions"] != false {
			t.Fatalf("has_questions = %v, want false", got["has_questions"])
		}
		for _, k := range []string{"question1", "question2", "question3"} {
			if got[k] != "" {
				t.Fatalf("%s = %v, want empty", k, got[k])
			}
		}
	}

	if err := SetSecurityQuestions(db, u.ID, "q1", "a1", "q2", "a2", "q3", "a3"); err != nil {
		t.Fatalf("set: %v", err)
	}
	got, err := GetSecurityQuestions(db, u.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	for _, banned := range []string{"answer1", "answer2", "answer3", "Answer1", "a1", "a2", "a3"} {
		if _, ok := got[banned]; ok {
			t.Fatalf("返回 map 不应含字段 %q", banned)
		}
	}
}

// TestGetSecurityQuestionsByUsername 锁定按用户名读取契约：
// 有/无安全问题、用户不存在都成功返回统一空结果；不返回内部 user_id。
func TestGetSecurityQuestionsByUsername(t *testing.T) {
	db := newTestDB(t)
	a := seedUser(t, db, "alice")
	seedUser(t, db, "bob")
	if err := SetSecurityQuestions(db, a.ID, "qa1", "aa1", "qa2", "aa2", "qa3", "aa3"); err != nil {
		t.Fatalf("set: %v", err)
	}

	got, err := GetSecurityQuestionsByUsername(db, "alice")
	if err != nil {
		t.Fatalf("get alice: %v", err)
	}
	if got["has_questions"] != true || got["question1"] != "qa1" {
		t.Fatalf("alice = %v", got)
	}
	if _, hasID := got["user_id"]; hasID {
		t.Fatalf("响应不应包含内部 user_id: %v", got)
	}

	got, err = GetSecurityQuestionsByUsername(db, "bob")
	if err != nil {
		t.Fatalf("get bob: %v", err)
	}
	if got["has_questions"] != false {
		t.Fatalf("bob = %v", got)
	}
	if _, hasID := got["user_id"]; hasID {
		t.Fatalf("响应不应包含内部 user_id: %v", got)
	}

	// 不存在用户与未设置问题同形，不能用来枚举账号。
	ghost, err := GetSecurityQuestionsByUsername(db, "ghost")
	if err != nil || ghost["has_questions"] != false || ghost["question1"] != "" {
		t.Fatalf("ghost: got %v err %v, want empty set", ghost, err)
	}
	empty, err := GetSecurityQuestionsByUsername(db, "")
	if err != nil || empty["has_questions"] != false {
		t.Fatalf("空用户名: got %v err %v, want empty set", empty, err)
	}
}

// TestAccountIsolationAtDataLayer 锁定账号间隔离：A 的读/写/验证都不许触达 B 的行；
// B 未登录（不存在/无安全问题）时的查询也不泄露 A 的任何信息。
func TestAccountIsolationAtDataLayer(t *testing.T) {
	db := newTestDB(t)
	a := seedUser(t, db, "alice")
	b := seedUser(t, db, "bob")

	if err := SetSecurityQuestions(db, a.ID, "aq1", "aa1", "aq2", "aa2", "aq3", "aa3"); err != nil {
		t.Fatalf("set a: %v", err)
	}
	if err := SetSecurityQuestions(db, b.ID, "bq1", "ba1", "bq2", "ba2", "bq3", "ba3"); err != nil {
		t.Fatalf("set b: %v", err)
	}

	// 读隔离：各自只看到自己的问题。
	ga, _ := GetSecurityQuestions(db, a.ID)
	gb, _ := GetSecurityQuestions(db, b.ID)
	if ga["question1"] != "aq1" || gb["question1"] != "bq1" {
		t.Fatalf("隔离失败: a=%v b=%v", ga, gb)
	}

	// 改隔离：覆盖 A 不影响 B 的存储值与可用性。
	bBefore := loadQuestions(t, db, b.ID)
	if err := SetSecurityQuestions(db, a.ID, "new1", "na1", "new2", "na2", "new3", "na3"); err != nil {
		t.Fatalf("update a: %v", err)
	}
	bAfter := loadQuestions(t, db, b.ID)
	if bAfter.Question1 != bBefore.Question1 || bAfter.Answer2 != bBefore.Answer2 {
		t.Fatal("更新 A 时改动了 B 的行")
	}
	if err := VerifyAnswers(db, "bob", "ba1", "ba2", "ba3", "", "", ""); err != nil {
		t.Fatalf("B 的答案应仍然可用: %v", err)
	}

	// 验证隔离：拿 B 的答案验证 A 的账号必须失败（用户名不匹配时答案再对也没用）。
	if err := VerifyAnswers(db, "alice", "ba1", "ba2", "ba3", "", "", ""); err == nil {
		t.Fatal("跨账号答案不得通过验证")
	}
	// 拿 A 的新答案验证 B 的账号同样失败。
	if err := VerifyAnswers(db, "bob", "na1", "na2", "na3", "", "", ""); err == nil {
		t.Fatal("跨账号答案不得通过验证（反向）")
	}
}

// TestDBErrorBranches 锁定 DB 故障时的错误传播（表被删）：三个读取/写入函数
// 都返回错误而不是 panic，且不会误报“未设置”。
func TestDBErrorBranches(t *testing.T) {
	db := newTestDB(t)
	u := seedUser(t, db, "alice")
	if err := db.Migrator().DropTable(&database.SecurityQuestion{}); err != nil {
		t.Fatalf("drop: %v", err)
	}

	if err := SetSecurityQuestions(db, u.ID, "q1", "a1", "q2", "a2", "q3", "a3"); err == nil {
		t.Fatal("set 应在表缺失时报错")
	} else if errors.Is(err, ErrAnswerTooLong) {
		t.Fatalf("set 错误被误映射为 ErrAnswerTooLong: %v", err)
	}
	if _, err := GetSecurityQuestions(db, u.ID); err == nil {
		t.Fatal("get 应在表缺失时报错")
	}
	if _, err := GetSecurityQuestionsByUsername(db, "alice"); err == nil {
		t.Fatal("get by username 应在表缺失时报错")
	}
	if _, err := GetSecurityQuestionsByUsername(db, "ghost"); err != nil {
		t.Fatalf("用户不存在时不应查安全问题表: %v", err)
	}
}

// TestConcurrentFirstSetKeepsSingleRow 用 goroutine + -race 验证并发首次设置：
// user_id 唯一索引保证不产生重复行、不 panic；输家会收到唯一约束错误（500 级别，
// 由上层重试），这是已记录的设计观察（见报告），本用例只锁“数据不损坏”的下限。
func TestConcurrentFirstSetKeepsSingleRow(t *testing.T) {
	db := newTestDB(t)
	u := seedUser(t, db, "alice")

	const n = 8
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = SetSecurityQuestions(db, u.ID, "q1", "a1", "q2", "a2", "q3", "a3")
		}(i)
	}
	wg.Wait()

	if got := countQuestionRows(t, db, u.ID); got != 1 {
		t.Fatalf("并发首次设置后行数 = %d, want 1", got)
	}
	if err := VerifyAnswers(db, u.Username, "a1", "a2", "a3", "", "", ""); err != nil {
		t.Fatalf("最终答案必须可验证: %v", err)
	}
	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
		}
	}
	if ok == 0 {
		t.Fatal("8 个并发写入不应全部失败")
	}
	t.Logf("并发首次设置：%d/%d 成功，其余收到唯一约束错误（数据完好，行数=1）", ok, n)
}
