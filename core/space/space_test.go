package space

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TechFunWay/appforge/core/database"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type spaceEnv struct {
	engine *gin.Engine
	db     *gorm.DB
	users  map[string]database.User
}

// newSpaceEnv 搭最小路由环境：假认证（按用户名取人并写入 userID 与全局 role，
// 与底座 RequireAuth 的上下文键一致）、空间路由注册、三账号（全局 admin / 成员 / 成员）。
func newSpaceEnv(t *testing.T) *spaceEnv {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&Space{}, &SpaceMember{}, &database.User{}, &database.SystemConfig{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	users := map[string]database.User{}
	seed := map[string]string{"alice": "admin", "bob": "user", "kid": "user"}
	for name, role := range seed {
		u := database.User{Username: name, Password: "x", Role: role, Status: 1, APIKey: "k", AuthVersion: 1}
		if err := db.Create(&u).Error; err != nil {
			t.Fatalf("seed user %s: %v", name, err)
		}
		users[name] = u
	}

	gin.SetMode(gin.TestMode)
	g := gin.New()
	api := g.Group("/api")
	api.Use(func(c *gin.Context) {
		name := c.GetHeader("X-Test-User")
		u, ok := users[name]
		if !ok {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"message": "who?"})
			return
		}
		c.Set("userID", u.ID)
		c.Set("role", u.Role)
		c.Next()
	})
	RegisterRoutes(api, db)

	return &spaceEnv{engine: g, db: db, users: users}
}

func (e *spaceEnv) do(t *testing.T, user, method, path string, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-Test-User", user)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	e.engine.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func (e *spaceEnv) createSpace(t *testing.T, user, name, typ string) uint {
	t.Helper()
	code, body := e.do(t, user, http.MethodPost, "/api/spaces", `{"name":"`+name+`","type":"`+typ+`"}`)
	if code != http.StatusOK {
		t.Fatalf("create space = %d: %s", code, body)
	}
	var resp struct {
		Data Space `json:"data"`
	}
	_ = json.Unmarshal([]byte(body), &resp)
	return resp.Data.ID
}

func TestCreateSpaceCreatorBecomesAdmin(t *testing.T) {
	env := newSpaceEnv(t)
	id := env.createSpace(t, "alice", "我家", TypeFamily)
	if id == 0 {
		t.Fatal("space id empty")
	}
	code, body := env.do(t, "alice", http.MethodGet, "/api/spaces/"+itoa(id)+"/members", "")
	if code != http.StatusOK {
		t.Fatalf("members = %d: %s", code, body)
	}
	var resp struct {
		Data []MemberView `json:"data"`
	}
	_ = json.Unmarshal([]byte(body), &resp)
	if len(resp.Data) != 1 || resp.Data[0].Role != RoleAdmin || resp.Data[0].Username != "alice" {
		t.Fatalf("creator should be sole admin: %+v", resp.Data)
	}
}

func itoa(v uint) string {
	return json.Number(fmtUint(v)).String()
}

func fmtUint(v uint) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestNonMemberGets404Not403(t *testing.T) {
	env := newSpaceEnv(t)
	// alice 建家庭空间 1；bob 不在其中。
	id := env.createSpace(t, "alice", "我家", TypeFamily)
	code, body := env.do(t, "bob", http.MethodGet, "/api/spaces/"+itoa(id)+"/members", "")
	if code != http.StatusNotFound {
		t.Fatalf("non-member = %d %s, want 404 (never 403)", code, body)
	}
	// 列表接口同样 404；404 不得携带 403/1005 等业务码。
	var resp map[string]interface{}
	_ = json.Unmarshal([]byte(body), &resp)
	if code, ok := resp["code"].(float64); ok && code != 404 {
		t.Fatalf("404 response must not carry another business code, got %v", code)
	}
}

func TestGlobalAdminAutoOwner(t *testing.T) {
	env := newSpaceEnv(t)
	// bob 建空间（他是空间 admin），全局 admin alice 直接访问 → 提升为空间 admin 可管理。
	id := env.createSpace(t, "bob", "bob家", TypeFamily)
	code, body := env.do(t, "alice", http.MethodPost, "/api/spaces/"+itoa(id)+"/members",
		`{"username":"kid","role":"restricted"}`)
	if code != http.StatusOK {
		t.Fatalf("global admin invite = %d: %s", code, body)
	}
	_ = body
}

func TestLastAdminGuard(t *testing.T) {
	env := newSpaceEnv(t)
	id := env.createSpace(t, "alice", "我家", TypeFamily)
	// 邀入 bob，然后试图移除唯一的 admin（alice 自己）。
	code, body := env.do(t, "alice", http.MethodPost, "/api/spaces/"+itoa(id)+"/members", `{"username":"bob","role":"member"}`)
	if code != http.StatusOK {
		t.Fatalf("invite bob = %d: %s", code, body)
	}
	// 找到 alice 的 memberID。
	code, body = env.do(t, "alice", http.MethodGet, "/api/spaces/"+itoa(id)+"/members", "")
	var resp struct {
		Data []MemberView `json:"data"`
	}
	_ = json.Unmarshal([]byte(body), &resp)
	var aliceMemberID uint
	for _, m := range resp.Data {
		if m.Username == "alice" {
			aliceMemberID = m.ID
		}
	}
	if aliceMemberID == 0 {
		t.Fatal("alice member not found")
	}
	code, body = env.do(t, "alice", http.MethodDelete, "/api/spaces/"+itoa(id)+"/members/"+itoa(aliceMemberID), "")
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("remove last admin = %d %s, want 422", code, body)
	}
	var respErr struct {
		Code int `json:"code"`
	}
	_ = json.Unmarshal([]byte(body), &respErr)
	if respErr.Code != CodeLastAdmin {
		t.Fatalf("business code = %d, want %d", respErr.Code, CodeLastAdmin)
	}
	// 降级同样被拦。
	patch := `{"role":"member"}`
	code, _ = env.do(t, "alice", http.MethodPatch, "/api/spaces/"+itoa(id)+"/members/"+itoa(aliceMemberID), patch)
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("demote last admin = %d, want 422", code)
	}
}

func TestRemoveAndReviveMember(t *testing.T) {
	env := newSpaceEnv(t)
	id := env.createSpace(t, "alice", "我家", TypeFamily)
	code, body := env.do(t, "alice", http.MethodPost, "/api/spaces/"+itoa(id)+"/members", `{"username":"kid","role":"restricted"}`)
	if code != http.StatusOK {
		t.Fatalf("invite = %d: %s", code, body)
	}
	var invited struct {
		Data SpaceMember `json:"data"`
	}
	_ = json.Unmarshal([]byte(body), &invited)
	memberID := invited.Data.ID

	code, _ = env.do(t, "alice", http.MethodDelete, "/api/spaces/"+itoa(id)+"/members/"+itoa(memberID), "")
	if code != http.StatusOK {
		t.Fatalf("remove = %d", code)
	}
	// 软删除：行还在、left_at 有值。
	m, err := GetMemberByUser(env.db, id, invited.Data.UserID)
	if err != nil || m.LeftAt == nil {
		t.Fatalf("soft delete broken: %v %+v", err, m)
	}
	// 重新加入：复活同一行（ID 不变），角色更新。
	code, body = env.do(t, "alice", http.MethodPost, "/api/spaces/"+itoa(id)+"/members", `{"username":"kid","role":"member"}`)
	if code != http.StatusOK {
		t.Fatalf("re-invite = %d: %s", code, body)
	}
	var again struct {
		Data SpaceMember `json:"data"`
	}
	_ = json.Unmarshal([]byte(body), &again)
	if again.Data.ID != memberID || again.Data.Role != RoleMember || again.Data.LeftAt != nil {
		t.Fatalf("revive broken: %+v (old id %d)", again.Data, memberID)
	}
}

func TestOnlyOneFamilySpacePerUser(t *testing.T) {
	env := newSpaceEnv(t)
	env.createSpace(t, "alice", "家一", TypeFamily)
	code, body := env.do(t, "alice", http.MethodPost, "/api/spaces", `{"name":"家二","type":"family"}`)
	if code != http.StatusConflict {
		t.Fatalf("second family space = %d %s, want 409", code, body)
	}
	// 个人空间不受限。
	if code, _ := env.do(t, "alice", http.MethodPost, "/api/spaces", `{"name":"私人","type":"personal"}`); code != http.StatusOK {
		t.Fatal("personal space must be allowed")
	}
}

func TestInviteUnknownUsername404(t *testing.T) {
	env := newSpaceEnv(t)
	id := env.createSpace(t, "alice", "我家", TypeFamily)
	code, body := env.do(t, "alice", http.MethodPost, "/api/spaces/"+itoa(id)+"/members", `{"username":"ghost","role":"member"}`)
	if code != http.StatusNotFound {
		t.Fatalf("unknown username = %d %s, want 404 with guidance", code, body)
	}
	if !contains(body, "建号") {
		t.Fatalf("message must guide the admin to create the account first: %s", body)
	}
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }
