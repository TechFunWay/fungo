package security

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/TechFunWay/fungo/core/auth"
)

var vRaw = [3]string{"First Answer", "第二个答案", "3rd-answer!"}

// TestVerifyAnswersThreeStates 锁定答案校验的全部合法存储形态（verifyAnswer 三态）：
//
//	A 原始明文     : 存 bcrypt(raw)，送 raw → 通过且不重写（不触发迁移）。
//	B 历史 MD5     : 存 md5(md5(raw))，送 raw → 通过并迁移为 bcrypt(raw)。
//	C 新哈希       : 存 bcrypt(sha256Hex(raw))，送 sha256Hex(raw)（一致的哈希协议）→ 通过不重写。
//	D 哈希协议混用 : 存 bcrypt(sha256Hex(raw))，送 raw → 通过并触发“归一重写”为 bcrypt(raw)。
//	E 双MD5-of-sha : 存 md5(md5(sha256Hex(raw)))，送 raw → 通过并迁移。
//	F 前端单层 MD5 : 存 md5(md5(md5Hex(raw)))，送 raw + answerN_md5 → 通过并迁移。
//
// 迁移后一律以“送 raw 再验证通过”为收敛标准。
func TestVerifyAnswersThreeStates(t *testing.T) {
	cases := []struct {
		name       string
		store      func(i int) string
		sendHashed bool // 客户端按“哈希协议”发送 sha256Hex(raw) 作为答案参数
		sendMD5    bool // 旧前端附带单层 MD5 参数
		rewrite    bool // 期望本次验证触发重写
	}{
		{name: "A原始明文", store: func(i int) string { return mustBcrypt(t, vRaw[i]) }, rewrite: false},
		{name: "B历史双MD5", store: func(i int) string { return legacyHash(vRaw[i]) }, rewrite: true},
		{name: "C新哈希一致", store: func(i int) string { return mustBcrypt(t, sha256Hex(vRaw[i])) }, sendHashed: true, rewrite: false},
		// D：存储已是 bcrypt(sha256(原文))——已经是强哈希，**不降级重写**（2026-12-11 修复）。
		{name: "D哈希协议混用", store: func(i int) string { return mustBcrypt(t, sha256Hex(vRaw[i])) }, rewrite: false},
		{name: "E双MD5套sha256", store: func(i int) string { return legacyHash(sha256Hex(vRaw[i])) }, rewrite: true},
		{name: "F前端单层MD5", store: func(i int) string { return legacyHash(md5Hex(vRaw[i])) }, sendMD5: true, rewrite: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := newTestDB(t)
			u := seedUser(t, db, "alice")
			stored := [3]string{tc.store(0), tc.store(1), tc.store(2)}
			seedQuestions(t, db, u.ID, "q1", stored[0], "q2", stored[1], "q3", stored[2])

			supplied := vRaw
			if tc.sendHashed {
				for i := range supplied {
					supplied[i] = sha256Hex(vRaw[i])
				}
			}
			md5s := [3]string{"", "", ""}
			if tc.sendMD5 {
				for i := range md5s {
					md5s[i] = md5Hex(vRaw[i])
				}
			}

			if err := VerifyAnswers(db, u.Username, supplied[0], supplied[1], supplied[2], md5s[0], md5s[1], md5s[2]); err != nil {
				t.Fatalf("verify: %v", err)
			}

			sq := loadQuestions(t, db, u.ID)
			got := [3]string{sq.Answer1, sq.Answer2, sq.Answer3}
			if tc.rewrite {
				for i := range got {
					if !isBcryptHash(got[i]) || !auth.VerifyPassword(got[i], vRaw[i]) {
						t.Fatalf("answer%d 迁移后应为可验证的 bcrypt(raw), got %q", i+1, got[i])
					}
				}
			} else {
				for i := range got {
					if got[i] != stored[i] {
						t.Fatalf("非迁移路径不应重写 answer%d", i+1)
					}
				}
			}

			// 收敛：以 raw 作为答案参数再次验证必须通过（除 F 外不依赖 md5 参数）。
			if err := VerifyAnswers(db, u.Username, vRaw[0], vRaw[1], vRaw[2], "", "", ""); err != nil {
				t.Fatalf("二次 raw 验证: %v", err)
			}
		})
	}
}

// TestHashProtocolStorageIsNotDowngraded 锁定修复后的行为：存储已经是
// bcrypt(sha256(答案)) 这种强哈希时，用明文答案验证一次**不会**把它归一成
// bcrypt(明文)。旧实现会重写，结果按哈希协议送答的客户端从此被拒——
// 一次找回把另一条正门堵死（2026-12-11 修复）。
func TestHashProtocolStorageIsNotDowngraded(t *testing.T) {
	db := newTestDB(t)
	u := seedUser(t, db, "alice")
	stored := [3]string{mustBcrypt(t, sha256Hex(vRaw[0])), mustBcrypt(t, sha256Hex(vRaw[1])), mustBcrypt(t, sha256Hex(vRaw[2]))}
	seedQuestions(t, db, u.ID, "q1", stored[0], "q2", stored[1], "q3", stored[2])

	// 明文验证一次：通过，且不重写。
	if err := VerifyAnswers(db, u.Username, vRaw[0], vRaw[1], vRaw[2], "", "", ""); err != nil {
		t.Fatalf("raw verify: %v", err)
	}
	sq := loadQuestions(t, db, u.ID)
	if [3]string{sq.Answer1, sq.Answer2, sq.Answer3} != stored {
		t.Fatal("已是强哈希的存储不应被明文验证重写")
	}
	// 哈希协议客户端继续按原协议送 sha256：仍然通过。
	if err := VerifyAnswers(db, u.Username, sha256Hex(vRaw[0]), sha256Hex(vRaw[1]), sha256Hex(vRaw[2]), "", "", ""); err != nil {
		t.Fatalf("sha256 协议送答不应被拒: %v", err)
	}
}

// TestVerifyAnswersFailurePaths 锁定所有失败路径的错误信息与不泄露性。
func TestVerifyAnswersFailurePaths(t *testing.T) {
	db := newTestDB(t)
	seedUser(t, db, "ghost-less") // 保证表里至少有一行，排除空表干扰
	u := seedUser(t, db, "alice")
	seedUser(t, db, "noquestions")
	seedQuestions(t, db, u.ID,
		"童年城市", mustBcrypt(t, vRaw[0]),
		"母校名称", mustBcrypt(t, vRaw[1]),
		"宠物名字", mustBcrypt(t, vRaw[2]))

	correct := [3]string{vRaw[0], vRaw[1], vRaw[2]}

	cases := []struct {
		name string
		user string
		a    [3]string
		want string // 期望错误信息；notfound 特判
	}{
		{"错第一位", "alice", [3]string{"X", correct[1], correct[2]}, "安全问题验证失败"},
		{"错第二位", "alice", [3]string{correct[0], "X", correct[2]}, "安全问题验证失败"},
		{"错第三位", "alice", [3]string{correct[0], correct[1], "X"}, "安全问题验证失败"},
		{"全错", "alice", [3]string{"X", "Y", "Z"}, "安全问题验证失败"},
		{"空答案全部", "alice", [3]string{"", "", ""}, "请填写所有安全问题答案"},
		{"空答案部分", "alice", [3]string{"", correct[1], correct[2]}, "请填写所有安全问题答案"},
		{"超长垃圾答案", "alice", [3]string{strings.Repeat("x", 500), correct[1], correct[2]}, "安全问题验证失败"},
		{"SQL注入串不是答案", "alice", [3]string{"' OR '1" + "'='1", correct[1], correct[2]}, "安全问题验证失败"},
		{"用户不存在", "ghost", correct, "安全问题验证失败"},
		{"空用户名", "", correct, "安全问题验证失败"},
		{"未设置安全问题", "noquestions", correct, "安全问题验证失败"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := VerifyAnswers(db, tc.user, tc.a[0], tc.a[1], tc.a[2], "", "", "")
			if err == nil {
				t.Fatalf("want error %q, got nil", tc.want)
			}
			if err.Error() != tc.want {
				t.Fatalf("got %q, want %q", err.Error(), tc.want)
			}
			// 失败信息不得泄露期望答案、问题文本或任何哈希片段。
			for _, secret := range []string{vRaw[0], vRaw[1], vRaw[2], "童年城市", "$2a$"} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("错误信息泄露敏感数据 %q: %v", secret, err)
				}
			}
		})
	}
}

// TestVerifyAnswersLegacyStoredEmptyNeverMatches 锁定 fail-closed：
// 历史数据里答案为空串时，空答案与任何猜测都不能通过（不会把“空”当成通配）。
func TestVerifyAnswersLegacyStoredEmptyNeverMatches(t *testing.T) {
	db := newTestDB(t)
	u := seedUser(t, db, "alice")
	seedQuestions(t, db, u.ID, "q1", "", "q2", "", "q3", "")

	for _, guess := range []string{"", " ", "x", sha256Hex(""), md5Hex(""), legacyHash("")} {
		err := VerifyAnswers(db, u.Username, guess, guess, guess, guess, guess, guess)
		if err == nil {
			t.Fatalf("空存储答案被 %q 绕过", guess)
		}
	}
}

// TestVerifyAnswersLengthBoundaryOnMigration 锁定迁移分支的 72 字节行为：
// 历史双 MD5 存储 + 超长明文答案 → **验证照样通过**，只是这一题维持历史存储。
// 旧实现返回 ErrAnswerTooLong，等于把答案本来就很长（合法设置过）的用户
// 永久锁在找回流程外；用户已经答对了，不该因为存不下而被拒（2026-12-11 修复）。
// TestVerifyAnswersLengthBoundaryOnMigration 锁定迁移分支的 72 字节行为：
// 历史双 MD5 存储 + 超长明文答案 → **验证照样通过**，只是这一题维持历史存储，
// 另外两题照常升级为 bcrypt(原文)。旧实现返回 ErrAnswerTooLong，等于把答案本来就
// 很长的用户永久锁在找回流程外——已经答对了就不该因为存不下而被拒（2026-12-11 修复）。
func TestVerifyAnswersLengthBoundaryOnMigration(t *testing.T) {
	long := strings.Repeat("答", 25) // 75 字节，超过 bcrypt 的 72 字节上限
	for pos := 0; pos < 3; pos++ {
		t.Run(fmt.Sprintf("超长在第%d题", pos+1), func(t *testing.T) {
			db := newTestDB(t)
			u := seedUser(t, db, "alice")
			stored := [3]string{legacyHash(vRaw[0]), legacyHash(vRaw[1]), legacyHash(vRaw[2])}
			answer := [3]string{vRaw[0], vRaw[1], vRaw[2]}
			stored[pos] = legacyHash(long)
			answer[pos] = long
			seedQuestions(t, db, u.ID, "q1", stored[0], "q2", stored[1], "q3", stored[2])

			if err := VerifyAnswers(db, u.Username, answer[0], answer[1], answer[2], "", "", ""); err != nil {
				t.Fatalf("答案超长不该让已答对的验证失败: %v", err)
			}

			// 断言只看实际落库的值：超长那一题仍是 32 位历史双 MD5（没被写坏、也没被写空），
			// 另外两题升级成 60 位 bcrypt 且仍能用原文验证。
			sq := loadQuestions(t, db, u.ID)
			got := [3]string{sq.Answer1, sq.Answer2, sq.Answer3}
			if isBcryptHash(got[pos]) || len(got[pos]) != 32 {
				t.Fatalf("第 %d 题超长，应原样保留历史双 MD5 存储，实际长度 %d、是否 bcrypt=%v", pos+1, len(got[pos]), isBcryptHash(got[pos]))
			}
			if !auth.VerifyPassword(got[pos], long) {
				t.Fatalf("第 %d 题的历史存储不该被动过：原文仍应验证通过", pos+1)
			}
			for i := range got {
				if i == pos {
					continue
				}
				if !isBcryptHash(got[i]) || len(got[i]) != 60 || !auth.VerifyPassword(got[i], vRaw[i]) {
					t.Fatalf("第 %d 题应已升级成可验证的 bcrypt，实际长度 %d、是否 bcrypt=%v", i+1, len(got[i]), isBcryptHash(got[i]))
				}
			}
			// 超长那一题之后仍能正常验证（历史存储没被动过）。
			if err := VerifyAnswers(db, u.Username, answer[0], answer[1], answer[2], "", "", ""); err != nil {
				t.Fatalf("重复验证应仍然通过: %v", err)
			}
		})
	}
}

// TestVerifyAnswersConcurrentMigrationRace 并发迁移：历史双 MD5 存储，
// 10 个 goroutine 同时验证同一账号（-race 下必须无数据竞争、全部通过），
// 最终存储归一为 bcrypt 且可继续验证。
func TestVerifyAnswersConcurrentMigrationRace(t *testing.T) {
	db := newTestDB(t)
	u := seedUser(t, db, "alice")
	seedQuestions(t, db, u.ID,
		"q1", legacyHash(vRaw[0]), "q2", legacyHash(vRaw[1]), "q3", legacyHash(vRaw[2]))

	const n = 10
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = VerifyAnswers(db, u.Username, vRaw[0], vRaw[1], vRaw[2], "", "", "")
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("并发验证第 %d 个失败: %v", i, err)
		}
	}
	sq := loadQuestions(t, db, u.ID)
	for i, s := range []string{sq.Answer1, sq.Answer2, sq.Answer3} {
		if !isBcryptHash(s) || !auth.VerifyPassword(s, vRaw[i]) {
			t.Fatalf("并发迁移后 answer%d 异常: %q", i+1, s)
		}
	}
}

// TestSetSecurityQuestionsConcurrentWritesNoRace 并发对同一用户重复 Set
// （行已存在）：不得数据竞争、不得 panic，最终行数仍为 1。
func TestSetSecurityQuestionsConcurrentWritesNoRace(t *testing.T) {
	db := newTestDB(t)
	u := seedUser(t, db, "alice")
	if err := SetSecurityQuestions(db, u.ID, "q1", "a1", "q2", "a2", "q3", "a3"); err != nil {
		t.Fatalf("seed set: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = SetSecurityQuestions(db, u.ID, "Q", "A", "Q", "A", "Q", "A")
		}()
	}
	wg.Wait()
	if n := countQuestionRows(t, db, u.ID); n != 1 {
		t.Fatalf("并发覆盖后行数 = %d, want 1", n)
	}
}

// TestVerifyAnswerCaseAndWhitespaceSensitive 锁定当前“无规范化”的真实行为：
// 大小写、首尾空格、全角/半角差异一律按不同答案处理（bcrypt 逐字节比较）。
// 若产品期望规范化，见 TestSkipExpectedCaseInsensitiveNormalization。
func TestVerifyAnswerCaseAndWhitespaceSensitive(t *testing.T) {
	db := newTestDB(t)
	u := seedUser(t, db, "alice")
	base := "My Dog 42"
	seedQuestions(t, db, u.ID,
		"q1", mustBcrypt(t, base), "q2", mustBcrypt(t, "x"), "q3", mustBcrypt(t, "y"))

	variants := []string{"my dog 42", "MY DOG 42", " My Dog 42", "My Dog 42 ", "My Dog 4　2", "Ｍy Dog 42"}
	for _, v := range variants {
		t.Run(v, func(t *testing.T) {
			err := VerifyAnswers(db, u.Username, v, "x", "y", "", "", "")
			if err == nil || err.Error() != "安全问题验证失败" {
				t.Fatalf("变体 %q 当前应被拒绝, got %v", v, err)
			}
			if err := VerifyAnswers(db, u.Username, base, "x", "y", "", "", ""); err != nil {
				t.Fatalf("原答案必须仍可验证: %v", err)
			}
		})
	}
}

// TestSkipExpectedCaseInsensitiveNormalization 复现“期望的大小写/空白规范化”
// 与实现的差距：如果产品口径认为“答案大小写不敏感、首尾空格自动去除”
// （多数安全问题找回的产品设计如此），当前实现会误拒用户。
// 不修改源码的前提下先跳过，避免把未定义的产品口径当契约锁死。
func TestSkipExpectedCaseInsensitiveNormalization(t *testing.T) {
	t.Skip("已发现缺陷（口径差异）：VerifyAnswers/SetSecurityQuestions 对答案没有任何规范化——" +
		"大小写不同、首尾带空格都会判错，用户按记忆正常输入会被锁在找回流程外；" +
		"若要宽松匹配需在源码里统一 strings.TrimSpace + 大小写折叠后再哈希")
}

// TestMd5OnlyVerifyNeverDestroysAnswers 是 2026-12-11 高危缺陷（迁移分支用空原文覆盖答案）的回归用例。
func TestMd5OnlyVerifyNeverDestroysAnswers(t *testing.T) {
	// 2026-12-11 修复回归：只按兼容协议送 answerN_md5（原文留空）时，
	// 迁移分支**不得**用空原文覆盖三题答案。旧实现会写成 bcrypt("")：
	// 正确答案永久失效、空串反而能通过——找回通道对知情人关闭、对空串打开。
	db := newTestDB(t)
	u := seedUser(t, db, "alice")
	seedQuestions(t, db, u.ID,
		"q1", legacyHash(md5Hex(vRaw[0])),
		"q2", legacyHash(md5Hex(vRaw[1])),
		"q3", legacyHash(md5Hex(vRaw[2])))

	if err := VerifyAnswers(db, u.Username, "", "", "", md5Hex(vRaw[0]), md5Hex(vRaw[1]), md5Hex(vRaw[2])); err != nil {
		t.Fatalf("md5-only 验证应通过: %v", err)
	}
	sq := loadQuestions(t, db, u.ID)
	if [3]string{sq.Answer1, sq.Answer2, sq.Answer3} != [3]string{legacyHash(md5Hex(vRaw[0])), legacyHash(md5Hex(vRaw[1])), legacyHash(md5Hex(vRaw[2]))} {
		t.Fatalf("md5-only 验证不得改动存储：%+v", sq)
	}

	// 空答案任何时候都不许通过（含存储被历史脏数据写成 bcrypt("") 的情形）。
	if err := VerifyAnswers(db, u.Username, "", "", "", "", "", ""); err == nil {
		t.Fatal("空答案不得通过验证")
	}
}
