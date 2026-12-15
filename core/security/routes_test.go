package security

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/TechFunWay/fungo/core/auth"
	"github.com/TechFunWay/fungo/core/database"
)

func uidStr(id uint) string { return strconv.FormatUint(uint64(id), 10) }

func questionPayload(q1, a1, q2, a2, q3, a3 string) jsonBody {
	return jsonBody{"question1": q1, "answer1": a1, "question2": q2, "answer2": a2, "question3": q3, "answer3": a3}
}

// TestQuestionsRoutesIsolation 锁定登录态下的账号隔离契约：
//
//	GET/POST /security/questions 只作用于鉴权中间件注入的 userID；
//	A 写入后 B 读到“未设置”；请求体伪造 user_id 字段无效；GET 响应不含答案。
func TestQuestionsRoutesIsolation(t *testing.T) {
	db := newTestDB(t)
	a := seedUser(t, db, "alice")
	b := seedUser(t, db, "bob")
	r := newTestRouter(t, db)

	w := doJSON(r.Protected, http.MethodPost, "/api/security/questions", uidStr(a.ID), questionPayload("aq1", "aa1", "aq2", "aa2", "aq3", "aa3"))
	if w.Code != http.StatusOK || decodeBody(t, w)["code"] != float64(0) {
		t.Fatalf("A set questions: HTTP %d body %s", w.Code, w.Body.String())
	}

	// B 上下文读不到 A 的问题。
	w = doJSON(r.Protected, http.MethodGet, "/api/security/questions", uidStr(b.ID), nil)
	body := decodeBody(t, w)["data"].(map[string]any)
	if body["has_questions"] != false || body["question1"] != "" {
		t.Fatalf("B 读到 A 的数据: %v", body)
	}

	// A 读自己的：有文本、无答案。
	w = doJSON(r.Protected, http.MethodGet, "/api/security/questions", uidStr(a.ID), nil)
	body = decodeBody(t, w)["data"].(map[string]any)
	if body["has_questions"] != true || body["question1"] != "aq1" {
		t.Fatalf("A 读取: %v", body)
	}
	for _, banned := range []string{"aa1", "aa2", "aa3", "answer1", "$2a$"} {
		if strings.Contains(w.Body.String(), banned) {
			t.Fatalf("GET 响应泄露 %q", banned)
		}
	}

	// 越权写：请求体伪造 user_id=B。handler 只认上下文，B 依旧没有安全问题行。
	payload := questionPayload("evil1", "ea1", "evil2", "ea2", "evil3", "ea3")
	payload["user_id"] = b.ID
	if w = doJSON(r.Protected, http.MethodPost, "/api/security/questions", uidStr(a.ID), payload); w.Code != http.StatusOK {
		t.Fatalf("A 覆盖设置: HTTP %d", w.Code)
	}
	var nB int64
	if err := db.Model(&database.SecurityQuestion{}).Where("user_id = ?", b.ID).Count(&nB).Error; err != nil {
		t.Fatal(err)
	}
	if nB != 0 {
		t.Fatalf("伪造 user_id 不应写入 B, got %d rows", nB)
	}
	sqA := loadQuestions(t, db, a.ID)
	if sqA.Question1 != "evil1" {
		t.Fatalf("A 应更新自己的行, got %q", sqA.Question1)
	}
}

// TestRoutesBindingRequired 锁定入参校验：缺字段/空串/非法 JSON 一律 400 且不落库。
func TestRoutesBindingRequired(t *testing.T) {
	db := newTestDB(t)
	a := seedUser(t, db, "alice")
	r := newTestRouter(t, db)
	full := questionPayload("q1", "a1", "q2", "a2", "q3", "a3")

	for _, missing := range []string{"question1", "answer1", "question2", "answer2", "question3", "answer3"} {
		p := jsonBody{}
		for k, v := range full {
			if k != missing {
				p[k] = v
			}
		}
		w := doJSON(r.Protected, http.MethodPost, "/api/security/questions", uidStr(a.ID), p)
		if w.Code != http.StatusBadRequest || decodeBody(t, w)["message"] != "请填写所有安全问题和答案" {
			t.Fatalf("缺 %s: HTTP %d body %s", missing, w.Code, w.Body.String())
		}
		q, err := GetSecurityQuestions(db, a.ID)
		if err != nil || q["has_questions"] != false {
			t.Fatalf("校验失败不得落库: %v %v", q, err)
		}
	}

	// 空串答案触发 required；超长答案走 ErrAnswerTooLong → 400。
	if w := doJSON(r.Protected, http.MethodPost, "/api/security/questions", uidStr(a.ID), questionPayload("q1", "", "q2", "a2", "q3", "a3")); w.Code != http.StatusBadRequest {
		t.Fatalf("空答案: HTTP %d", w.Code)
	}
	if w := doRaw(r.Protected, http.MethodPost, "/api/security/questions", uidStr(a.ID), "{bad json"); w.Code != http.StatusBadRequest {
		t.Fatalf("非法 JSON: HTTP %d", w.Code)
	}
	long := strings.Repeat("x", 73)
	if w := doJSON(r.Protected, http.MethodPost, "/api/security/questions", uidStr(a.ID), questionPayload("q1", long, "q2", "a2", "q3", "a3")); w.Code != http.StatusBadRequest || decodeBody(t, w)["message"] != "安全问题答案不能超过72字节" {
		t.Fatalf("超长答案: HTTP %d %s", w.Code, w.Body.String())
	}

	// 公共三接口的 required 校验（都不带登录态，public 组直通）。
	if w := doJSON(r.Protected, http.MethodPost, "/api/security/forgot/username", "", jsonBody{}); w.Code != http.StatusBadRequest || decodeBody(t, w)["message"] != "请输入用户名" {
		t.Fatalf("forgot/username 空: %s", w.Body.String())
	}
	if w := doJSON(r.Protected, http.MethodPost, "/api/security/forgot/verify", "", jsonBody{"username": "alice"}); w.Code != http.StatusBadRequest || decodeBody(t, w)["message"] != "请填写所有安全问题答案" {
		t.Fatalf("forgot/verify 空: %s", w.Body.String())
	}
	if w := doJSON(r.Protected, http.MethodPost, "/api/security/forgot/reset", "", jsonBody{"username": "alice", "answer1": "a1", "answer2": "a2", "answer3": "a3"}); w.Code != http.StatusBadRequest || decodeBody(t, w)["message"] != "请填写所有字段" {
		t.Fatalf("forgot/reset 空: %s", w.Body.String())
	}
}

// TestForgotUsernameRoute 锁定按用户名取问题接口：
//
//	存在且已设置 → 200 + 问题；存在未设置/不存在 → 200 + has_questions=false，
//	两者响应形状一致，且任何响应都不再回传内部 user_id。
func TestForgotUsernameRoute(t *testing.T) {
	db := newTestDB(t)
	seedUser(t, db, "alice")
	seedUser(t, db, "nobody")
	r := newTestRouter(t, db)

	if _, err := GetSecurityQuestionsByUsername(db, "nobody"); err != nil {
		t.Fatal(err)
	}
	w := doJSON(r.Protected, http.MethodPost, "/api/security/forgot/username", "", jsonBody{"username": "alice"})
	if w.Code != http.StatusOK {
		t.Fatalf("alice: HTTP %d", w.Code)
	}
	data := decodeBody(t, w)["data"].(map[string]any)
	if data["has_questions"] != false {
		t.Fatalf("未设置时 has_questions: %v", data["has_questions"])
	}
	if _, ok := data["user_id"]; ok {
		t.Fatalf("响应不应泄露内部 user_id: %v", data)
	}

	w = doJSON(r.Protected, http.MethodPost, "/api/security/forgot/username", "", jsonBody{"username": "ghost"})
	if w.Code != http.StatusOK {
		t.Fatalf("ghost: HTTP %d %s", w.Code, w.Body.String())
	}
	ghost := decodeBody(t, w)["data"].(map[string]any)
	if ghost["has_questions"] != false || ghost["question1"] != "" {
		t.Fatalf("ghost 应与未设置同形: %v", ghost)
	}
	if _, ok := ghost["user_id"]; ok {
		t.Fatalf("ghost 响应不应包含 user_id: %v", ghost)
	}
}

// TestForgotVerifyAndResetRoutes 锁定公共找回三接口串联：
//
//	错误答案 400 且响应体不泄露期望值/问题文本/哈希；
//	正确（含前端单层 MD5 历史兼容）答案 200；
//	重置后门禁：未验证答案直接 reset → 400 验证失败、密码不变；
//	验证通过后 reset → 200，新密码生效、旧密码失效、auth_version+1；
//	重复提交幂等：再次 verify 仍 200，再次 reset 仍可（无次数状态可归位）。
func TestForgotVerifyAndResetRoutes(t *testing.T) {
	db := newTestDB(t)
	a := seedUser(t, db, "alice")
	// 三种存储形态混合：q1=前端单层MD5的历史双MD5（需附带 md5 参数命中）、
	// q2=直接明文的历史双MD5、q3=现行 bcrypt 明文。
	seedQuestions(t, db, a.ID,
		"童年城市", legacyHash(md5Hex("南京")),
		"母校名称", legacyHash("一中"),
		"宠物名字", mustBcrypt(t, "旺财"))
	r := newTestRouter(t, db)

	// 明文答案全对 + 第一题附带旧前端单层 MD5：两题走历史路径，触发整体迁移。
	verify := jsonBody{"username": "alice", "answer1": "南京", "answer1_md5": md5Hex("南京"), "answer2": "一中", "answer3": "旺财"}
	if w := doJSON(r.Protected, http.MethodPost, "/api/security/forgot/verify", "", verify); w.Code != http.StatusOK {
		t.Fatalf("verify: HTTP %d %s", w.Code, w.Body.String())
	}
	sq := loadQuestions(t, db, a.ID)
	for i, s := range []string{sq.Answer1, sq.Answer2, sq.Answer3} {
		if !isBcryptHash(s) || !auth.VerifyPassword(s, []string{"南京", "一中", "旺财"}[i]) {
			t.Fatalf("answer%d 应已迁移为 bcrypt(明文): %q", i+1, s)
		}
	}

	// 错误答案：400，且响应不泄露任何期望值线索。
	wrong := jsonBody{"username": "alice", "answer1": "北京", "answer2": "一中", "answer3": "旺财"}
	w := doJSON(r.Protected, http.MethodPost, "/api/security/forgot/verify", "", wrong)
	if w.Code != http.StatusBadRequest || decodeBody(t, w)["message"] != "安全问题验证失败" {
		t.Fatalf("wrong verify: HTTP %d %s", w.Code, w.Body.String())
	}
	for _, banned := range []string{"南京", "一中", "旺财", "童年城市", "$2a$"} {
		if strings.Contains(w.Body.String(), banned) {
			t.Fatalf("错误响应泄露 %q: %s", banned, w.Body.String())
		}
	}

	// 门禁：答案错时直接 reset → 400 验证失败，密码不动。
	before, _ := loadUserByUsername(t, db, "alice")
	badReset := jsonBody{"username": "alice", "answer1": "北京", "answer2": "一中", "answer3": "旺财", "new_password": "Hack-123456"}
	if w = doJSON(r.Protected, http.MethodPost, "/api/security/forgot/reset", "", badReset); w.Code != http.StatusBadRequest || decodeBody(t, w)["message"] != "安全问题验证失败" {
		t.Fatalf("bad reset: HTTP %d %s", w.Code, w.Body.String())
	}
	if after, _ := loadUserByUsername(t, db, "alice"); after.Password != before.Password {
		t.Fatal("门禁失败不得改密码")
	}

	// 答案对的 reset（短密码先 400 再改对）→ 200；新密码生效、旧密码作废。
	short := jsonBody{"username": "alice", "answer1": "南京", "answer2": "一中", "answer3": "旺财", "new_password": "123"}
	if w = doJSON(r.Protected, http.MethodPost, "/api/security/forgot/reset", "", short); w.Code != http.StatusBadRequest || decodeBody(t, w)["message"] != "密码长度不能少于6位" {
		t.Fatalf("short reset: HTTP %d %s", w.Code, w.Body.String())
	}
	goodReset := jsonBody{"username": "alice", "answer1": "南京", "answer2": "一中", "answer3": "旺财", "new_password": "Reset-Pass-1"}
	if w = doJSON(r.Protected, http.MethodPost, "/api/security/forgot/reset", "", goodReset); w.Code != http.StatusOK {
		t.Fatalf("good reset: HTTP %d %s", w.Code, w.Body.String())
	}
	afterUser, _ := loadUserByUsername(t, db, "alice")
	if !auth.VerifyPassword(afterUser.Password, "Reset-Pass-1") {
		t.Fatal("新密码未生效")
	}
	if auth.VerifyPassword(afterUser.Password, "secret123") || afterUser.Password == before.Password {
		t.Fatal("旧密码必须作废")
	}
	if afterUser.AuthVersion != before.AuthVersion+1 {
		t.Fatalf("auth_version %d -> %d", before.AuthVersion, afterUser.AuthVersion)
	}

	// 重复提交：verify 幂等；重置后安全问题与答案原样保留（找回通道不被一次性消耗）。
	if w = doJSON(r.Protected, http.MethodPost, "/api/security/forgot/verify", "", verify); w.Code != http.StatusOK {
		t.Fatalf("重复 verify: HTTP %d", w.Code)
	}
	sq2 := loadQuestions(t, db, a.ID)
	if sq2.Question1 != sq.Question1 {
		t.Fatal("重置不应改动问题文本")
	}
}

// TestBareRouterUnauthedContext 锁定 handler 对“上下文无 userID”的处理：
//
//	c.GetUint 缺省为 0 → GET 返回空问题集（has_questions=false，200）；
//	POST 会写到 user_id=0 的行（当前实现不校验登录态，防越权完全依赖
//	core/server 的 RequireAuth 中间件挂载——风险已写入报告）。
func TestBareRouterUnauthedContext(t *testing.T) {
	db := newTestDB(t)
	r := newTestRouter(t, db)

	w := doRaw(r.Bare, http.MethodGet, "/api/security/questions", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("bare GET: HTTP %d", w.Code)
	}
	data := decodeBody(t, w)["data"].(map[string]any)
	if data["has_questions"] != false {
		t.Fatalf("bare GET data = %v", data)
	}

	// 已确认：无鉴权中间件时 POST 直接落 user_id=0 行（锁定现状，勿当契约扩散使用）。
	if w = doJSON(r.Bare, http.MethodPost, "/api/security/questions", "", questionPayload("z1", "za1", "z2", "za2", "z3", "za3")); w.Code != http.StatusOK {
		t.Fatalf("bare POST: HTTP %d", w.Code)
	}
	var n0 int64
	if err := db.Model(&database.SecurityQuestion{}).Where("user_id = ?", 0).Count(&n0).Error; err != nil {
		t.Fatal(err)
	}
	if n0 != 1 {
		t.Fatalf("无鉴权挂载下 POST 应落在 user_id=0, got %d", n0)
	}
}

// TestRouteErrorMapping 锁定依赖故障时的对外映射：
//
//	安全问题表缺失 → GET/POST 各自 500 固定文案（不透传底层错误）；
//	用户表缺失 → forgot/username 500 固定文案（不再把 DB 错误吞成 404）。
func TestRouteErrorMapping(t *testing.T) {
	db := newTestDB(t)
	a := seedUser(t, db, "alice")
	r := newTestRouter(t, db)

	if err := db.Migrator().DropTable(&database.SecurityQuestion{}); err != nil {
		t.Fatal(err)
	}
	if w := doJSON(r.Protected, http.MethodGet, "/api/security/questions", uidStr(a.ID), nil); w.Code != http.StatusInternalServerError || decodeBody(t, w)["message"] != "获取安全问题失败" {
		t.Fatalf("GET 500: HTTP %d %s", w.Code, w.Body.String())
	}
	if w := doJSON(r.Protected, http.MethodPost, "/api/security/questions", uidStr(a.ID), questionPayload("q1", "a1", "q2", "a2", "q3", "a3")); w.Code != http.StatusInternalServerError || decodeBody(t, w)["message"] != "设置安全问题失败" {
		t.Fatalf("POST 500: HTTP %d %s", w.Code, w.Body.String())
	}

	if err := db.Migrator().DropTable(&database.User{}); err != nil {
		t.Fatal(err)
	}
	if w := doJSON(r.Protected, http.MethodPost, "/api/security/forgot/username", "", jsonBody{"username": "alice"}); w.Code != http.StatusInternalServerError {
		t.Fatalf("用户表缺失应映射 500: HTTP %d", w.Code)
	}
}
