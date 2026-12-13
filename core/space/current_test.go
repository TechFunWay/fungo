package space

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TechFunWay/fungo/core/authz"
	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/sysconfig"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// currentEnv 是「当前空间」专用的最小环境：假认证 + 当前空间端点 +
// 一条挂在 CurrentSpaceScope 下的探测路由，直接断言中间件写进上下文的值。
type currentEnv struct {
	engine *gin.Engine
	db     *gorm.DB
	users  map[string]uint
}

func newCurrentEnv(t *testing.T) *currentEnv {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	// :memory: 每条连接是一个独立的空库，必须锁成单连接，否则并发用例
	// 会看到「no such table」（与 core/security 的测试同款处理）。
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&Space{}, &SpaceMember{}, &database.User{}, &database.SystemConfig{}); err != nil {
		t.Fatal(err)
	}
	users := map[string]uint{}
	for _, name := range []string{"alice", "bob", "kid", "ghost"} {
		u := database.User{Username: name, Password: "x", Role: "user", Status: 1, AuthVersion: 1}
		if err := db.Create(&u).Error; err != nil {
			t.Fatal(err)
		}
		users[name] = u.ID
	}

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	api := engine.Group("/api")
	api.Use(func(c *gin.Context) {
		id, ok := users[c.GetHeader("X-Test-User")]
		if !ok {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"message": "who?"})
			return
		}
		c.Set("userID", id)
		role := "user"
		if c.GetHeader("X-Test-Super") == "1" {
			role = "admin"
		}
		c.Set("role", role)
		c.Next()
	})
	RegisterCurrentSpaceRoutes(api, db)
	api.GET("/whoami", CurrentSpaceScope(db), func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"space": SpaceID(c), "role": c.GetString(authz.CtxRole), "src": CurrentSource(c)})
	})
	return &currentEnv{engine: engine, db: db, users: users}
}

func (e *currentEnv) do(user, method, path, body, spaceHeader string) (int, string) {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-Test-User", user)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if spaceHeader != "" {
		req.Header.Set(HeaderSpaceID, spaceHeader)
	}
	w := httptest.NewRecorder()
	e.engine.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func (e *currentEnv) join(t *testing.T, spaceID uint, username, role string) {
	t.Helper()
	if err := e.db.Create(&SpaceMember{SpaceID: spaceID, UserID: e.users[username], Role: role, JoinedAt: time.Now()}).Error; err != nil {
		t.Fatal(err)
	}
}

func (e *currentEnv) makeSpace(t *testing.T, owner, name string) uint {
	t.Helper()
	row := Space{Name: name, Type: TypeFamily, CreatedBy: e.users[owner]}
	if err := e.db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	e.join(t, row.ID, owner, RoleAdmin)
	return row.ID
}

func (e *currentEnv) leave(t *testing.T, spaceID uint, username string) {
	t.Helper()
	left := time.Now()
	if err := e.db.Model(&SpaceMember{}).Where("space_id = ? AND user_id = ?", spaceID, e.users[username]).Update("left_at", &left).Error; err != nil {
		t.Fatal(err)
	}
}

func idStr(v uint) string { return strconv.FormatUint(uint64(v), 10) }

// 切换当前空间必须先是成员；被拒时不能在库里留下任何痕迹。
func TestSetCurrentSpaceRequiresMembership(t *testing.T) {
	env := newCurrentEnv(t)
	spaceA := env.makeSpace(t, "alice", "A 家")

	if err := SetCurrentSpace(env.db, env.users["bob"], spaceA); !errors.Is(err, ErrNotMember) {
		t.Fatalf("非成员切换应报 ErrNotMember，实际 %v", err)
	}
	if got, err := sysconfig.GetConfig(env.db, currentSpaceKey, env.users["bob"]); err == nil && strings.TrimSpace(got) != "" {
		t.Fatalf("被拒的切换不得留下写入，实际 %q", got)
	}

	env.join(t, spaceA, "bob", RoleMember)
	if err := SetCurrentSpace(env.db, env.users["bob"], spaceA); err != nil {
		t.Fatalf("成员切换应成功: %v", err)
	}
	if id, source, err := CurrentSpaceID(env.db, env.users["bob"]); err != nil || id != spaceA || source != SourceStored {
		t.Fatalf("切换后解析 = %d/%s/%v", id, source, err)
	}

	if err := SetCurrentSpace(env.db, 0, spaceA); err == nil {
		t.Fatal("缺身份必须拒绝")
	}
	if _, _, err := CurrentSpaceID(env.db, env.users["kid"]); !errors.Is(err, ErrNoSpace) {
		t.Fatalf("不属于任何空间应报 ErrNoSpace，实际 %v", err)
	}

	if err := SetCurrentSpace(env.db, env.users["bob"], 0); err != nil {
		t.Fatalf("清除记住的选择: %v", err)
	}
	if id, source, err := CurrentSpaceID(env.db, env.users["bob"]); err != nil || source != SourceFallback || id != spaceA {
		t.Fatalf("清除后应回落到所属空间，实际 %d/%s/%v", id, source, err)
	}
}

// 记住的值可能因退出空间、空间被删、用户自己写过配置而失效：一律静默回落。
func TestCurrentSpaceFallbackIsStable(t *testing.T) {
	env := newCurrentEnv(t)
	first := env.makeSpace(t, "alice", "第一个")
	second := env.makeSpace(t, "alice", "第二个")

	if id, source, err := CurrentSpaceID(env.db, env.users["alice"]); err != nil || id != first || source != SourceFallback {
		t.Fatalf("默认应回落到最小 ID 的空间，实际 %d/%s/%v", id, source, err)
	}

	for _, bad := range []string{"0", "-1", "abc", "", "   ", "999999", "1e9", "1.5"} {
		if err := sysconfig.UpdateConfig(env.db, currentSpaceKey, bad, env.users["alice"]); err != nil {
			t.Fatal(err)
		}
		id, source, err := CurrentSpaceID(env.db, env.users["alice"])
		if err != nil || id != first || source != SourceFallback {
			t.Fatalf("非法值 %q 应静默回落到 %d/fallback，实际 %d/%s/%v", bad, first, id, source, err)
		}
	}

	if err := sysconfig.UpdateConfig(env.db, currentSpaceKey, idStr(second), env.users["alice"]); err != nil {
		t.Fatal(err)
	}
	if id, source, err := CurrentSpaceID(env.db, env.users["alice"]); err != nil || id != second || source != SourceStored {
		t.Fatalf("记住合法空间后应为 stored，实际 %d/%s/%v", id, source, err)
	}

	env.leave(t, second, "alice")
	if id, source, err := CurrentSpaceID(env.db, env.users["alice"]); err != nil || id != first || source != SourceFallback {
		t.Fatalf("退出记住的空间后应回落，实际 %d/%s/%v", id, source, err)
	}

	for i := 0; i < 20; i++ {
		if id, _, err := CurrentSpaceID(env.db, env.users["alice"]); err != nil || id != first {
			t.Fatalf("读路径不得有副作用：第 %d 次 %d/%v", i, id, err)
		}
	}
}

// 接口面：GET 的空状态是正常业务态；PUT 越权与非法体一律拒绝且不改动既有选择。
func TestCurrentSpaceHTTPEndpoints(t *testing.T) {
	env := newCurrentEnv(t)
	spaceA := env.makeSpace(t, "alice", "A")
	spaceB := env.makeSpace(t, "alice", "B")
	env.join(t, spaceB, "bob", RoleRestricted)

	if code, body := env.do("kid", http.MethodGet, "/api/spaces/current", "", ""); code != http.StatusOK || !strings.Contains(body, SourceNone) {
		t.Fatalf("无空间应 200 + source=none，实际 %d %s", code, body)
	}

	switchBody := `{"space_id":` + idStr(spaceB) + `}`
	if code, body := env.do("bob", http.MethodPut, "/api/spaces/current", switchBody, ""); code != http.StatusOK {
		t.Fatalf("成员切换应 200，实际 %d %s", code, body)
	}
	if code, body := env.do("bob", http.MethodGet, "/api/spaces/current", "", ""); code != http.StatusOK || !strings.Contains(body, idStr(spaceB)) || !strings.Contains(body, SourceStored) {
		t.Fatalf("GET 应读到刚切的空间，实际 %d %s", code, body)
	}

	forbidden := `{"space_id":` + idStr(spaceA) + `}`
	if code, body := env.do("bob", http.MethodPut, "/api/spaces/current", forbidden, ""); code != http.StatusNotFound || strings.Contains(body, `"name":"A"`) {
		t.Fatalf("越权切换应 404 且不泄露名称，实际 %d %s", code, body)
	}
	if _, body := env.do("bob", http.MethodGet, "/api/spaces/current", "", ""); !strings.Contains(body, idStr(spaceB)) {
		t.Fatalf("失败的切换不得改变当前空间：%s", body)
	}

	for _, bad := range []string{`{"space_id":0}`, `{"space_id":-3}`, `{"space_id":"x"}`, `{"spaceId":1}`, `notjson`} {
		if code, body := env.do("bob", http.MethodPut, "/api/spaces/current", bad, ""); code == http.StatusOK {
			t.Fatalf("非法请求体 %q 竟被接受：%s", bad, body)
		}
	}

	w := httptest.NewRecorder()
	env.engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/spaces/current", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("缺身份应 401，实际 %d", w.Code)
	}
}

// X-Space-Id 只对本次请求有效：不落库、也不是越权通行证。
func TestHeaderTemporarySwitch(t *testing.T) {
	env := newCurrentEnv(t)
	spaceA := env.makeSpace(t, "alice", "A")
	spaceB := env.makeSpace(t, "alice", "B")
	env.join(t, spaceA, "kid", RoleRestricted)
	if err := SetCurrentSpace(env.db, env.users["kid"], spaceA); err != nil {
		t.Fatal(err)
	}

	if code, body := env.do("kid", http.MethodGet, "/api/whoami", "", idStr(spaceA)); code != http.StatusOK || !strings.Contains(body, SourceHeader) {
		t.Fatalf("临时切换来源应为 header，实际 %d %s", code, body)
	}
	if code, _ := env.do("kid", http.MethodGet, "/api/whoami", "", idStr(spaceB)); code != http.StatusNotFound {
		t.Fatalf("header 不能拿去访问没权限的空间，实际 %d", code)
	}
	for _, bad := range []string{"abc", "-1", "0", "99999", "1.5"} {
		if code, _ := env.do("kid", http.MethodGet, "/api/whoami", "", bad); code != http.StatusNotFound {
			t.Fatalf("非法 X-Space-Id %q 应 404，实际 %d", bad, code)
		}
	}
	if got, _ := sysconfig.GetConfig(env.db, currentSpaceKey, env.users["kid"]); got != idStr(spaceA) {
		t.Fatalf("临时切换不得改记住的空间，实际 %q", got)
	}
}

// 退出的成员不能拿 X-Space-Id 续用退出前的角色（可能是 admin），
// 也不能再把这个空间设成「当前空间」。
func TestLeftMemberCannotReuseHeader(t *testing.T) {
	env := newCurrentEnv(t)
	spaceA := env.makeSpace(t, "alice", "A")
	env.join(t, spaceA, "kid", RoleAdmin)
	env.leave(t, spaceA, "kid")

	if code, body := env.do("kid", http.MethodGet, "/api/whoami", "", idStr(spaceA)); code != http.StatusNotFound {
		t.Fatalf("退出成员带 X-Space-Id 应 404，实际 %d %s", code, body)
	}
	if err := SetCurrentSpace(env.db, env.users["kid"], spaceA); !errors.Is(err, ErrNotMember) {
		t.Fatalf("退出成员不能被设为当前空间，得到 %v", err)
	}
}

// 无空间时业务路由必须 404，不能带着 space_id=0 往下跑（那会写出脏数据）。
func TestCurrentScopeGuardsContext(t *testing.T) {
	env := newCurrentEnv(t)
	spaceA := env.makeSpace(t, "alice", "A")
	env.join(t, spaceA, "kid", RoleMember)

	if code, body := env.do("ghost", http.MethodGet, "/api/whoami", "", ""); code != http.StatusNotFound || strings.Contains(body, `"space":0`) {
		t.Fatalf("无空间应 404 且不得下传 space=0，实际 %d %s", code, body)
	}
	if code, body := env.do("kid", http.MethodGet, "/api/whoami", "", ""); code != http.StatusOK || !strings.Contains(body, `"role":"`+RoleMember+`"`) {
		t.Fatalf("成员应拿到自己的空间角色，实际 %d %s", code, body)
	}

	// 全局 admin 不在成员表里，也要被提升为空间 admin（与 SpaceScope 同口径）。
	req := httptest.NewRequest(http.MethodGet, "/api/whoami", nil)
	req.Header.Set("X-Test-User", "ghost")
	req.Header.Set("X-Test-Super", "1")
	req.Header.Set(HeaderSpaceID, idStr(spaceA))
	w := httptest.NewRecorder()
	env.engine.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"role":"`+RoleAdmin+`"`) {
		t.Fatalf("全局 admin 应被提升为空间 admin，实际 %d %s", w.Code, w.Body.String())
	}
}

// 并发切换 + 读取：不得串号、不得 panic（-race 下跑）。
func TestConcurrentCurrentSpace(t *testing.T) {
	env := newCurrentEnv(t)
	spaceA := env.makeSpace(t, "alice", "A")
	spaceB := env.makeSpace(t, "alice", "B")
	env.join(t, spaceA, "bob", RoleMember)
	env.join(t, spaceB, "bob", RoleMember)

	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			target := spaceA
			if i%2 == 0 {
				target = spaceB
			}
			if err := SetCurrentSpace(env.db, env.users["bob"], target); err != nil {
				t.Errorf("并发切换: %v", err)
			}
			id, _, err := CurrentSpaceID(env.db, env.users["bob"])
			if err != nil || (id != spaceA && id != spaceB) {
				t.Errorf("并发读取拿到异常值 %d: %v", id, err)
			}
			if _, err := CurrentSpaceOf(env.db, env.users["bob"]); err != nil {
				t.Errorf("并发视图: %v", err)
			}
		}(i)
	}
	wg.Wait()
}

// 切换与清除是两个动作：PUT 传 0 必须被拒，清除走 DELETE。
func TestClearCurrentSpaceUsesDelete(t *testing.T) {
	env := newCurrentEnv(t)
	spaceA := env.makeSpace(t, "alice", "A")
	env.join(t, spaceA, "bob", RoleMember)

	if code, body := env.do("bob", http.MethodPut, "/api/spaces/current", `{"space_id":0}`, ""); code == http.StatusOK {
		t.Fatalf("PUT 传 0 不该被当成清除：%s", body)
	}
	if err := SetCurrentSpace(env.db, env.users["bob"], spaceA); err != nil {
		t.Fatal(err)
	}
	if code, body := env.do("bob", http.MethodDelete, "/api/spaces/current", "", ""); code != http.StatusOK {
		t.Fatalf("清除应 200，实际 %d %s", code, body)
	}
	if got, _ := sysconfig.GetConfig(env.db, currentSpaceKey, env.users["bob"]); strings.TrimSpace(got) != "" {
		t.Fatalf("清除后应留空串，实际 %q", got)
	}
	if id, source, err := CurrentSpaceID(env.db, env.users["bob"]); err != nil || id != spaceA || source != SourceFallback {
		t.Fatalf("清除后应回落到所属空间，实际 %d/%s/%v", id, source, err)
	}
}

// CurrentSpaceOptional 的边界：解得出就写上下文，解不出一律放行且不写脏值。
// 这是给全局搜索那类「既想按当前空间过滤、又必须对不用空间的应用可用」的入口用的。
func TestCurrentSpaceOptionalNeverBlocks(t *testing.T) {
	env := newCurrentEnv(t)
	spaceA := env.makeSpace(t, "alice", "A")
	env.join(t, spaceA, "kid", RoleMember)

	engine := gin.New()
	api := engine.Group("/api")
	api.Use(func(c *gin.Context) {
		if id, ok := env.users[c.GetHeader("X-Test-User")]; ok {
			c.Set("userID", id)
		}
		c.Set("role", "user")
		c.Next()
	})
	api.GET("/probe", CurrentSpaceOptional(env.db), func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"space": SpaceID(c), "src": CurrentSource(c)})
	})

	probe := func(user, header string) (int, string) {
		req := httptest.NewRequest(http.MethodGet, "/api/probe", nil)
		if user != "" {
			req.Header.Set("X-Test-User", user)
		}
		if header != "" {
			req.Header.Set(HeaderSpaceID, header)
		}
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}

	if code, body := probe("kid", ""); code != http.StatusOK || !strings.Contains(body, strconv.FormatUint(uint64(spaceA), 10)) {
		t.Fatalf("有当前空间时应写入上下文，实际 %d %s", code, body)
	}
	for _, user := range []string{"ghost", ""} {
		code, body := probe(user, "")
		if code != http.StatusOK || !strings.Contains(body, `"space":0`) {
			t.Fatalf("无空间/无身份必须放行且 space=0，实际 %d %s", code, body)
		}
	}
	if code, body := probe("kid", "99999"); code != http.StatusOK || !strings.Contains(body, `"space":0`) {
		t.Fatalf("越权或非法的 X-Space-Id 必须安静忽略，实际 %d %s", code, body)
	}
}
