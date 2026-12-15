package iam

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/TechFunWay/fungo/core/authz"
	"github.com/TechFunWay/fungo/core/database"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type testEnv struct {
	db     *gorm.DB
	member uint
	other  uint
	admin  uint
}

func newTestMatrix(t *testing.T) *authz.Matrix {
	t.Helper()
	m, err := authz.New(authz.Options{
		Modules: []authz.Module{
			{Module: "bill", Label: "账单", Actions: []authz.Action{
				{Key: "bill:view", Act: "view", Label: "查看"},
				{Key: "bill:create", Act: "create", Label: "新建"},
				{Key: "bill:delete", Act: "delete", Label: "删除"},
			}},
			{Module: "report", Label: "报表", Actions: []authz.Action{
				{Key: "report:view", Act: "view", Label: "查看"},
			}},
		},
		RoleDefaults: map[string][]string{"user": {"bill:view"}},
		SuperRoles:   []string{"admin"},
	})
	if err != nil {
		t.Fatalf("build matrix: %v", err)
	}
	return m
}

func newIAMEnv(t *testing.T) testEnv {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&Role{}, &UserRole{}, &UserCaps{}, &database.User{}, &database.AuditLog{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	createUser := func(name, role string) uint {
		user := database.User{Username: name, Password: "x", Role: role, Status: 1, AuthVersion: 1}
		if err := db.Create(&user).Error; err != nil {
			t.Fatalf("create user %s: %v", name, err)
		}
		return user.ID
	}
	env := testEnv{db: db, member: createUser("alice", "user"), other: createUser("bob", "user"), admin: createUser("root", "admin")}
	Configure(newTestMatrix(t))
	return env
}

func TestRoleCRUDAndValidation(t *testing.T) {
	env := newIAMEnv(t)
	row, err := CreateRole(env.db, RoleInput{Code: "cashier", Name: "收银员", Description: "前台收银", Caps: []string{"bill:create", "bill:view"}})
	if err != nil {
		t.Fatalf("CreateRole: %v", err)
	}
	if row.Code != "cashier" || len(row.Caps) != 2 || row.Caps[0] != "bill:view" || row.Caps[1] != "bill:create" {
		t.Fatalf("role = %+v", row)
	}
	if _, err := CreateRole(env.db, RoleInput{Code: "cashier", Name: "重复"}); !errors.Is(err, ErrRoleExists) {
		t.Fatalf("duplicate code = %v", err)
	}
	if _, err := CreateRole(env.db, RoleInput{Code: "Bad Code", Name: "坏编码"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad code = %v", err)
	}
	if _, err := CreateRole(env.db, RoleInput{Code: "auditor", Name: "审计员", Caps: []string{"bill:unknown"}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown cap = %v", err)
	}

	name := "出纳"
	updated, err := UpdateRole(env.db, row.ID, &name, nil)
	if err != nil || updated.Name != "出纳" || updated.Code != "cashier" {
		t.Fatalf("UpdateRole = %+v %v", updated, err)
	}
	updated, err = SetRoleCaps(env.db, row.ID, []string{"report:view"})
	if err != nil || len(updated.Caps) != 1 || updated.Caps[0] != "report:view" {
		t.Fatalf("SetRoleCaps = %+v %v", updated, err)
	}
	if err := DeleteRole(env.db, row.ID); err != nil {
		t.Fatalf("DeleteRole: %v", err)
	}
	if _, err := SetRoleCaps(env.db, row.ID, nil); !errors.Is(err, ErrRoleNotFound) {
		t.Fatalf("update deleted = %v", err)
	}
	if rows, err := ListRoles(env.db); err != nil || len(rows) != 0 {
		t.Fatalf("roles after delete = %+v %v", rows, err)
	}
}

func TestAssignRolesAndResolve(t *testing.T) {
	env := newIAMEnv(t)
	viewer, err := CreateRole(env.db, RoleInput{Code: "viewer", Name: "查看员", Caps: []string{"bill:view", "report:view"}})
	if err != nil {
		t.Fatal(err)
	}
	creator, err := CreateRole(env.db, RoleInput{Code: "creator", Name: "录入员", Caps: []string{"bill:create"}})
	if err != nil {
		t.Fatal(err)
	}

	// 没挂岗位：跟随角色默认（老行为）。
	eff, err := Resolve(env.db, env.member, "user")
	if err != nil || eff.Source != "default" || len(eff.Caps) != 1 || eff.Caps[0] != "bill:view" {
		t.Fatalf("default resolve = %+v %v", eff, err)
	}

	if err := AssignRoles(env.db, env.member, []uint{viewer.ID, creator.ID}); err != nil {
		t.Fatalf("AssignRoles: %v", err)
	}
	eff, err = Resolve(env.db, env.member, "user")
	if err != nil || eff.Source != "roles" {
		t.Fatalf("roles resolve = %+v %v", eff, err)
	}
	want := []string{"bill:view", "bill:create", "report:view"} // 矩阵顺序，不是岗位顺序
	if strings.Join(eff.Caps, ",") != strings.Join(want, ",") {
		t.Fatalf("union caps = %v, want %v", eff.Caps, want)
	}
	if len(eff.Roles) != 2 {
		t.Fatalf("roles = %+v", eff.Roles)
	}

	// 用户级覆盖：显式空 = 零权限，优先于岗位。
	if err := SetUserCaps(env.db, env.member, nil, true); err != nil {
		t.Fatal(err)
	}
	eff, _ = Resolve(env.db, env.member, "user")
	if eff.Source != "override" || len(eff.Caps) != 0 {
		t.Fatalf("override zero = %+v", eff)
	}
	// 清除覆盖：回到岗位并集。
	if err := SetUserCaps(env.db, env.member, nil, false); err != nil {
		t.Fatal(err)
	}
	eff, _ = Resolve(env.db, env.member, "user")
	if eff.Source != "roles" || len(eff.Caps) != 3 {
		t.Fatalf("clear override = %+v", eff)
	}

	// 全局管理员恒为全权限。
	eff, err = Resolve(env.db, env.admin, "admin")
	if err != nil || !eff.Super || eff.Source != "super" || len(eff.Caps) != 4 {
		t.Fatalf("admin resolve = %+v %v", eff, err)
	}

	// 越权输入。
	if err := AssignRoles(env.db, env.member, []uint{9999}); !errors.Is(err, ErrRoleNotFound) {
		t.Fatalf("unknown role = %v", err)
	}
	if err := AssignRoles(env.db, 9999, nil); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("unknown user = %v", err)
	}
	if err := DeleteRole(env.db, viewer.ID); !errors.Is(err, ErrRoleInUse) {
		t.Fatalf("delete assigned role = %v", err)
	}

	rows, err := ListRoles(env.db)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.UserCount != 1 {
			t.Fatalf("role %s user count = %d", row.Code, row.UserCount)
		}
	}
}

func TestMiddlewareAndGuards(t *testing.T) {
	env := newIAMEnv(t)
	role, err := CreateRole(env.db, RoleInput{Code: "creator", Name: "录入员", Caps: []string{"bill:create"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := AssignRoles(env.db, env.member, []uint{role.ID}); err != nil {
		t.Fatal(err)
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	api := r.Group("/api")
	api.Use(func(c *gin.Context) {
		if raw := c.GetHeader("X-User-ID"); raw != "" {
			id, _ := strconv.ParseUint(raw, 10, 32)
			c.Set("userID", uint(id))
		}
		if global := c.GetHeader("X-Role"); global != "" {
			c.Set("role", global)
		}
		c.Next()
	})
	api.Use(Middleware(env.db))
	api.POST("/bills", newTestMatrix(t).Require("bill:create"), func(c *gin.Context) { c.String(http.StatusOK, "ok") })
	api.GET("/me", func(c *gin.Context) {
		response, _ := json.Marshal(gin.H{"roles": RolesFromContext(c), "caps": CapsFromContext(c)})
		c.Data(http.StatusOK, "application/json", response)
	})

	cases := []struct {
		name string
		user uint
		role string
		code int
	}{
		{"岗位有权限", env.member, "user", http.StatusOK},
		{"没岗位走默认", env.other, "user", http.StatusForbidden},
		{"管理员全权限", env.admin, "admin", http.StatusOK},
	}
	for _, tc := range cases {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/bills", strings.NewReader(""))
		req.Header.Set("X-User-ID", strconv.FormatUint(uint64(tc.user), 10))
		req.Header.Set("X-Role", tc.role)
		r.ServeHTTP(w, req)
		if w.Code != tc.code {
			t.Fatalf("%s = %d, want %d (%s)", tc.name, w.Code, tc.code, w.Body.String())
		}
	}

	// 用户级覆盖压过岗位。
	if err := SetUserCaps(env.db, env.member, nil, true); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/bills", strings.NewReader(""))
	req.Header.Set("X-User-ID", strconv.FormatUint(uint64(env.member), 10))
	req.Header.Set("X-Role", "user")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("override zero = %d, want 403", w.Code)
	}

	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/me", nil)
	req.Header.Set("X-User-ID", strconv.FormatUint(uint64(env.admin), 10))
	req.Header.Set("X-Role", "admin")
	r.ServeHTTP(w, req)
	if !strings.Contains(w.Body.String(), "bill:create") {
		t.Fatalf("me = %s", w.Body.String())
	}
}

func TestHTTPRoutes(t *testing.T) {
	env := newIAMEnv(t)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	api := r.Group("/api")
	RegisterRoutes(api, api, env.db)

	roleBody := doJSON(t, r, http.MethodPost, "/api/iam/roles", `{"code":"cashier","name":"收银员","caps":["bill:view"]}`)
	roleID := jsonNumber(t, roleBody, "id")

	roles := doJSON(t, r, http.MethodGet, "/api/iam/roles", "")
	if !strings.Contains(roles, "收银员") || !strings.Contains(roles, `"user_count"`) {
		t.Fatalf("roles = %s", roles)
	}
	if w := doReq(r, http.MethodPost, "/api/iam/roles", `{"code":"cashier","name":"重复"}`); w.Code != http.StatusConflict {
		t.Fatalf("duplicate role = %d", w.Code)
	}
	if w := doReq(r, http.MethodPost, "/api/iam/roles", `{"code":"x","name":"坏"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("bad role = %d", w.Code)
	}
	if w := doReq(r, http.MethodPut, "/api/iam/roles/"+itoa(roleID)+"/caps", `{"caps":["bill:unknown"]}`); w.Code != http.StatusBadRequest {
		t.Fatalf("bad caps = %d", w.Code)
	}
	if w := doReq(r, http.MethodPut, "/api/iam/roles/"+itoa(roleID)+"/caps", `{"caps":null}`); w.Code != http.StatusBadRequest {
		t.Fatalf("caps null should be rejected with 400, got %d %s", w.Code, w.Body.String())
	}
	rolesAfterNull, err := ListRoles(env.db)
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range rolesAfterNull {
		if role.ID == roleID {
			if len(role.Caps) != 1 || role.Caps[0] != "bill:view" {
				t.Fatalf("caps null must not wipe role caps, got %v", role.Caps)
			}
		}
	}
	doJSON(t, r, http.MethodPut, "/api/iam/roles/"+itoa(roleID)+"/caps", `{"caps":["bill:view","bill:create"]}`)
	doJSON(t, r, http.MethodPut, "/api/iam/roles/"+itoa(roleID), `{"name":"出纳","description":"收银与记账"}`)

	assign := doJSON(t, r, http.MethodPut, "/api/iam/users/"+itoa(env.member)+"/roles", `{"role_ids":[`+itoa(roleID)+`]}`)
	if !strings.Contains(assign, "cashier") {
		t.Fatalf("assign = %s", assign)
	}
	users := doJSON(t, r, http.MethodGet, "/api/iam/users", "")
	if !strings.Contains(users, "alice") || !strings.Contains(users, "cashier") || strings.Contains(users, "password") {
		t.Fatalf("users = %s", users)
	}
	detail := doJSON(t, r, http.MethodGet, "/api/iam/users/"+itoa(env.member), "")
	if !strings.Contains(detail, `"source":"roles"`) || !strings.Contains(detail, "bill:create") {
		t.Fatalf("detail = %s", detail)
	}
	override := doJSON(t, r, http.MethodPut, "/api/iam/users/"+itoa(env.member)+"/caps", `{"caps":["report:view"]}`)
	if !strings.Contains(override, "report:view") {
		t.Fatalf("override = %s", override)
	}
	detail = doJSON(t, r, http.MethodGet, "/api/iam/users/"+itoa(env.member), "")
	if !strings.Contains(detail, `"source":"override"`) || !strings.Contains(detail, "report:view") {
		t.Fatalf("detail after override = %s", detail)
	}
	doJSON(t, r, http.MethodPut, "/api/iam/users/"+itoa(env.member)+"/caps", `{"caps":null}`)
	detail = doJSON(t, r, http.MethodGet, "/api/iam/users/"+itoa(env.member), "")
	if !strings.Contains(detail, `"source":"roles"`) {
		t.Fatalf("detail after clear = %s", detail)
	}

	if w := doReq(r, http.MethodDelete, "/api/iam/roles/"+itoa(roleID), ""); w.Code != http.StatusConflict {
		t.Fatalf("delete role in use = %d", w.Code)
	}
	if w := doReq(r, http.MethodGet, "/api/iam/users/9999", ""); w.Code != http.StatusNotFound {
		t.Fatalf("unknown user = %d", w.Code)
	}
	perms := doJSON(t, r, http.MethodGet, "/api/iam/permissions", "")
	if !strings.Contains(perms, "bill:create") || !strings.Contains(perms, "账单") {
		t.Fatalf("permissions = %s", perms)
	}
}

func TestUserDeleteCleanup(t *testing.T) {
	env := newIAMEnv(t)
	role, err := CreateRole(env.db, RoleInput{Code: "creator", Name: "录入员", Caps: []string{"bill:create"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := AssignRoles(env.db, env.member, []uint{role.ID}); err != nil {
		t.Fatal(err)
	}
	if err := SetUserCaps(env.db, env.member, []string{"bill:view"}, true); err != nil {
		t.Fatal(err)
	}
	if err := database.CleanupUserAppData(env.db, env.member); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	var links, caps int64
	env.db.Model(&UserRole{}).Where("user_id = ?", env.member).Count(&links)
	env.db.Model(&UserCaps{}).Where("user_id = ?", env.member).Count(&caps)
	if links != 0 || caps != 0 {
		t.Fatalf("cleanup left links=%d caps=%d", links, caps)
	}
}

func TestUnconfiguredMatrix(t *testing.T) {
	env := newIAMEnv(t)
	Configure(nil)
	defer Configure(newTestMatrix(t))
	if _, err := CreateRole(env.db, RoleInput{Code: "x_role", Name: "角色"}); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("create role without matrix = %v", err)
	}
	if _, err := Resolve(env.db, env.member, "user"); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("resolve without matrix = %v", err)
	}
	// 未配置时中间件原样放行，保持老应用行为。
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(Middleware(env.db))
	r.GET("/ping", func(c *gin.Context) { c.String(http.StatusOK, "pong") })
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ping", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("unconfigured middleware = %d", w.Code)
	}
}

func doReq(r *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func doJSON(t *testing.T, r *gin.Engine, method, path, body string) string {
	t.Helper()
	w := doReq(r, method, path, body)
	if w.Code != http.StatusOK {
		t.Fatalf("%s %s = %d %s", method, path, w.Code, w.Body.String())
	}
	var out struct {
		Code int             `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s: %v", w.Body.String(), err)
	}
	return string(out.Data)
}

// jsonNumber 从 data 对象里取一个数字字段（够测试断言用）。
func jsonNumber(t *testing.T, raw, field string) uint {
	t.Helper()
	var obj map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	value, ok := obj[field].(float64)
	if !ok {
		t.Fatalf("field %s missing in %s", field, raw)
	}
	return uint(value)
}

func itoa(id uint) string {
	return strconv.FormatUint(uint64(id), 10)
}
