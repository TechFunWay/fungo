package space

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TechFunWay/fungo/core/authz"
	"github.com/TechFunWay/fungo/core/database"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type orgEnv struct {
	db    *gorm.DB
	users map[string]uint
	space *Space
}

func newOrgEnv(t *testing.T) *orgEnv {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&Space{}, &SpaceMember{}, &Department{}, &Position{}, &database.User{}, &database.SystemConfig{}); err != nil {
		t.Fatal(err)
	}
	users := map[string]uint{}
	for _, name := range []string{"alice", "bob", "carol", "dave", "erin"} {
		u := database.User{Username: name, Password: "x", Role: "user", Status: 1, AuthVersion: 1}
		if err := db.Create(&u).Error; err != nil {
			t.Fatal(err)
		}
		users[name] = u.ID
	}
	// alice 是超级管理员，便于验证跨组织访问与单组织创建。
	if err := db.Model(&database.User{}).Where("id = ?", users["alice"]).Update("role", "admin").Error; err != nil {
		t.Fatal(err)
	}
	m, err := authz.New(authz.Options{
		Modules: []authz.Module{{
			Module: "chore", Label: "家务",
			Actions: []authz.Action{
				{Key: "chore:view", Act: "view", Label: "查看"},
				{Key: "chore:create", Act: "create", Label: "新建"},
				{Key: "chore:delete", Act: "delete", Label: "删除"},
			},
		}},
		RoleDefaults: map[string][]string{},
		SuperRoles:   []string{"admin"},
	})
	if err != nil {
		t.Fatal(err)
	}
	Configure(m)
	t.Cleanup(func() { Configure(nil) })

	sp, err := CreateSpace(db, users["alice"], "示范组织", TypeOrganization)
	if err != nil {
		t.Fatal(err)
	}
	return &orgEnv{db: db, users: users, space: sp}
}

func (e *orgEnv) add(t *testing.T, username, role string) *SpaceMember {
	t.Helper()
	member, err := AddMember(e.db, e.space.ID, e.users[username], role)
	if err != nil {
		t.Fatalf("add %s: %v", username, err)
	}
	return member
}

func (e *orgEnv) resolve(t *testing.T, username string) OrgEffective {
	t.Helper()
	role := ""
	if username == "alice" {
		role = "admin"
	}
	eff, err := ResolveOrgCaps(e.db, e.space.ID, e.users[username], role, role == "admin")
	if err != nil {
		t.Fatalf("resolve %s: %v", username, err)
	}
	return eff
}

func hasCap(caps []string, key string) bool {
	for _, k := range caps {
		if k == key {
			return true
		}
	}
	return false
}

// 每组织只能有一个管理员；变更只能走移交。
func TestOrganizationSingleAdminAndTransfer(t *testing.T) {
	env := newOrgEnv(t)
	bob := env.add(t, "bob", RoleMember)

	if _, err := AddMember(env.db, env.space.ID, env.users["carol"], RoleAdmin); err != ErrOrgAdminExists {
		t.Fatalf("第二个组织管理员应被拒绝，得到 %v", err)
	}
	if err := RemoveMember(env.db, env.space.ID, env.adminMemberID(t)); err != ErrLastAdmin {
		t.Fatalf("唯一管理员不能直接移除，得到 %v", err)
	}
	if err := TransferOrgAdmin(env.db, env.space.ID, bob.ID); err != nil {
		t.Fatalf("移交管理员: %v", err)
	}
	admin, err := ActiveOrgAdmin(env.db, env.space.ID)
	if err != nil || admin == nil || admin.UserID != env.users["bob"] {
		t.Fatalf("移交后管理员应是 bob: %+v %v", admin, err)
	}
	var alice SpaceMember
	if err := env.db.Where("space_id = ? AND user_id = ?", env.space.ID, env.users["alice"]).First(&alice).Error; err != nil {
		t.Fatal(err)
	}
	if alice.Role != RoleManager {
		t.Fatalf("原管理员应降为管理者，实际 %s", alice.Role)
	}
}

func (e *orgEnv) adminMemberID(t *testing.T) uint {
	t.Helper()
	admin, err := ActiveOrgAdmin(e.db, e.space.ID)
	if err != nil || admin == nil {
		t.Fatalf("找不到管理员: %+v %v", admin, err)
	}
	return admin.ID
}

// 权限解析：部门继承 → 岗位覆盖 → 用户覆盖 → 组织上限。
func TestOrgCapsResolutionHierarchy(t *testing.T) {
	env := newOrgEnv(t)
	bob := env.add(t, "bob", RoleMember)

	root, err := CreateDepartment(env.db, env.space.ID, 0, "总部", []string{"chore:view"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	child, err := CreateDepartment(env.db, env.space.ID, root.ID, "车间", []string{"chore:create"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := UpdateMember(env.db, env.space.ID, bob.ID, MemberPatch{DepartmentID: &child.ID}); err != nil {
		t.Fatal(err)
	}
	eff := env.resolve(t, "bob")
	if eff.Source != SourceDepartment || !hasCap(eff.Caps, "chore:view") || !hasCap(eff.Caps, "chore:create") {
		t.Fatalf("子部门应继承父部门并带自己的权限: %+v", eff)
	}

	position, err := CreatePosition(env.db, env.space.ID, child.ID, "leader", "组长", []string{"chore:delete"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := UpdateMember(env.db, env.space.ID, bob.ID, MemberPatch{PositionID: &position.ID}); err != nil {
		t.Fatal(err)
	}
	eff = env.resolve(t, "bob")
	if eff.Source != SourcePosition || len(eff.Caps) != 1 || !hasCap(eff.Caps, "chore:delete") {
		t.Fatalf("岗位应覆盖部门权限: %+v", eff)
	}

	override := `["chore:view","chore:delete"]`
	if _, err := UpdateMember(env.db, env.space.ID, bob.ID, MemberPatch{Permissions: &override}); err != nil {
		t.Fatal(err)
	}
	eff = env.resolve(t, "bob")
	if eff.Source != SourceUser || len(eff.Caps) != 2 {
		t.Fatalf("用户覆盖应优先于岗位: %+v", eff)
	}

	// 组织上限：组织只留 chore:view，用户/岗位里多出来的全部被裁掉。
	if err := SetOrgCaps(env.db, env.space.ID, []string{"chore:view"}); err != nil {
		t.Fatal(err)
	}
	eff = env.resolve(t, "bob")
	if len(eff.Caps) != 1 || eff.Caps[0] != "chore:view" {
		t.Fatalf("组织上限未生效: %+v", eff)
	}

	// 组织管理员拿到组织上限，不受成员覆盖影响。用另一个非超级管理员账号验证，
	// 否则会被「超级管理员跨组织」分支接管。
	erin := env.add(t, "erin", RoleMember)
	if err := TransferOrgAdmin(env.db, env.space.ID, erin.ID); err != nil {
		t.Fatal(err)
	}
	eff = env.resolve(t, "erin")
	if eff.Role != RoleAdmin || eff.Source != SourceOrgAdmin || len(eff.Caps) != 1 || eff.Caps[0] != "chore:view" {
		t.Fatalf("组织管理员权限应等于组织上限: %+v", eff)
	}

	// 显式零权限。
	empty := `[]`
	if _, err := UpdateMember(env.db, env.space.ID, bob.ID, MemberPatch{Permissions: &empty}); err != nil {
		t.Fatal(err)
	}
	if eff = env.resolve(t, "bob"); len(eff.Caps) != 0 {
		t.Fatalf("显式零权限应清空: %+v", eff)
	}
}

// 作用域中间件：成员按解析结果放行，非成员 404，超级管理员可跨组织。
func TestOrgScopeWritesEffectiveCaps(t *testing.T) {
	env := newOrgEnv(t)
	bob := env.add(t, "bob", RoleMember)
	if err := SetOrgCaps(env.db, env.space.ID, []string{"chore:view", "chore:create"}); err != nil {
		t.Fatal(err)
	}
	if _, err := UpdateMember(env.db, env.space.ID, bob.ID, MemberPatch{Permissions: ptrString(`["chore:create"]`)}); err != nil {
		t.Fatal(err)
	}

	matrix := Matrix()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	api := r.Group("/api")
	api.Use(func(c *gin.Context) {
		name := c.GetHeader("X-Test-User")
		if name == "" {
			c.AbortWithStatus(http.StatusUnauthorized)
			return
		}
		c.Set("userID", env.users[name])
		role := "user"
		if name == "alice" {
			role = "admin"
		}
		c.Set("role", role)
		c.Next()
	})
	api.GET("/orgs/:spaceId/probe", OrgScope(env.db), matrix.Require("chore:create"), func(c *gin.Context) {
		c.Status(http.StatusOK)
	})
	api.GET("/orgs/:spaceId/view", OrgScope(env.db), matrix.Require("chore:view"), func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	call := func(user, path string) int {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Test-User", user)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code
	}
	base := "/api/orgs/" + strconv.FormatUint(uint64(env.space.ID), 10)
	if code := call("bob", base+"/probe"); code != http.StatusOK {
		t.Fatalf("成员按用户覆盖应有 chore:create，实际 %d", code)
	}
	if code := call("bob", base+"/view"); code != http.StatusForbidden {
		t.Fatalf("用户覆盖里没有 chore:view，应 403，实际 %d", code)
	}
	if code := call("dave", base+"/probe"); code != http.StatusNotFound {
		t.Fatalf("非成员应 404，实际 %d", code)
	}
	if code := call("alice", base+"/view"); code != http.StatusOK {
		t.Fatalf("超级管理员应可跨组织，实际 %d", code)
	}
}

// 多组织开关：默认开启；关掉后只能有一个组织，且只有超级管理员能建。
func TestMultiOrgToggle(t *testing.T) {
	env := newOrgEnv(t)
	if multi, err := MultiOrgEnabled(env.db); err != nil || !multi {
		t.Fatalf("默认应开启多组织: %v %v", multi, err)
	}
	if _, err := CreateSpace(env.db, env.users["bob"], "第二个组织", TypeOrganization); err != nil {
		t.Fatalf("多组织开启时应允许再建: %v", err)
	}
	if err := SetMultiOrg(env.db, false); err != ErrMultiOrgInUse {
		t.Fatalf("还有两个组织时不能关闭，得到 %v", err)
	}
	if err := env.db.Where("name = ?", "第二个组织").Delete(&Space{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := SetMultiOrg(env.db, false); err != nil {
		t.Fatalf("只剩一个组织应能关闭: %v", err)
	}
	if _, err := CreateSpace(env.db, env.users["bob"], "第三个组织", TypeOrganization); err != ErrMultiOrgDisabled {
		t.Fatalf("单组织模式下普通用户不能建组织，得到 %v", err)
	}
	if err := env.db.Where("id = ?", env.space.ID).Delete(&Space{}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := CreateSpace(env.db, env.users["alice"], "唯一组织", TypeOrganization); err != nil {
		t.Fatalf("单组织模式下超级管理员应能建第一个组织: %v", err)
	}
}

// 部门校验：重名、成环、在用不可删。
func TestDepartmentValidation(t *testing.T) {
	env := newOrgEnv(t)
	root, err := CreateDepartment(env.db, env.space.ID, 0, "总部", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CreateDepartment(env.db, env.space.ID, 0, "总部", nil, 0); err == nil {
		t.Fatal("同一父级下重名应被拒绝")
	}
	child, err := CreateDepartment(env.db, env.space.ID, root.ID, "车间", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := UpdateDepartment(env.db, env.space.ID, root.ID, nil, &child.ID, nil, nil); err != ErrDepartmentCycle {
		t.Fatalf("父级挂到自己的子部门应报成环，得到 %v", err)
	}
	if err := DeleteDepartment(env.db, env.space.ID, root.ID); err != ErrDepartmentInUse {
		t.Fatalf("有子部门时不能删，得到 %v", err)
	}
}

// 两个入口的默认类型不同：旧 /spaces 保持家庭语义，新 /orgs 才是组织。
func TestCreateDefaultsPerEntry(t *testing.T) {
	env := newOrgEnv(t)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	api := r.Group("/api")
	api.Use(func(c *gin.Context) {
		c.Set("userID", env.users["alice"])
		c.Set("role", "admin")
		c.Next()
	})
	api.POST("/spaces", handleCreate(env.db, TypeFamily))
	api.POST("/orgs", handleCreate(env.db, TypeOrganization))

	post := func(path, name string) Space {
		body := bytes.NewBufferString(`{"name":"` + name + `"}`)
		req := httptest.NewRequest(http.MethodPost, path, body)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s = %d %s", path, w.Code, w.Body.String())
		}
		var out struct {
			Data Space `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Data
	}
	if got := post("/api/spaces", "家庭空间"); got.Type != TypeFamily {
		t.Fatalf("旧 /spaces 应默认家庭类型，实际 %s", got.Type)
	}
	if got := post("/api/orgs", "组织二号"); got.Type != TypeOrganization {
		t.Fatalf("新 /orgs 应默认组织类型，实际 %s", got.Type)
	}
}

// 创建组织的边界：空/空白/超长名称、0 创建人、类型大小写；
// 单组织模式只数组织，不被家庭/个人空间误伤。
func TestCreateSpaceBoundaries(t *testing.T) {
	env := newOrgEnv(t)
	for _, name := range []string{"", "   ", strings.Repeat("组", 101)} {
		if _, err := CreateSpace(env.db, env.users["alice"], name, TypeOrganization); err == nil {
			t.Fatalf("名称 %q 应被拒绝", name)
		}
	}
	if _, err := CreateSpace(env.db, 0, "无主组织", TypeOrganization); err == nil {
		t.Fatal("创建人 0 应被拒绝")
	}
	sp, err := CreateSpace(env.db, env.users["alice"], "  带空格的组织  ", " ORGANIZATION ")
	if err != nil {
		t.Fatalf("类型应忽略大小写与空格: %v", err)
	}
	if sp.Name != "带空格的组织" || sp.Type != TypeOrganization {
		t.Fatalf("名称/类型未归一: %+v", sp)
	}

	if _, err := CreateSpace(env.db, env.users["alice"], "家庭", TypeFamily); err != nil {
		t.Fatalf("家庭空间: %v", err)
	}
	// 删掉刚才为验证类型归一而建的第二组织，只留一个新组织 + 一个家庭空间。
	if err := env.db.Delete(&Space{}, sp.ID).Error; err != nil {
		t.Fatal(err)
	}
	// 此时有一个组织 + 一个家庭空间：关闭多组织只应数组织，不应被家庭空间拦住。
	if err := SetMultiOrg(env.db, false); err != nil {
		t.Fatalf("家庭空间不应阻止关闭多组织: %v", err)
	}
}

// 部门深度：创建与移动都不能超过 10 层，移动时要算上整棵子树的高度。
func TestDepartmentDepthLimit(t *testing.T) {
	env := newOrgEnv(t)
	parent := uint(0)
	for i := 0; i < maxDepartmentDepth; i++ {
		row, err := CreateDepartment(env.db, env.space.ID, parent, fmt.Sprintf("第%d层", i+1), nil, 0)
		if err != nil {
			t.Fatalf("创建第 %d 层: %v", i+1, err)
		}
		parent = row.ID
	}
	if _, err := CreateDepartment(env.db, env.space.ID, parent, "第11层", nil, 0); !errors.Is(err, ErrDepartmentTooDeep) {
		t.Fatalf("超过 %d 层应拒绝，得到 %v", maxDepartmentDepth, err)
	}

	// 另一棵两层子树，挂到第 10 层下面应因总深度 12 被拒。
	root, err := CreateDepartment(env.db, env.space.ID, 0, "子树根", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CreateDepartment(env.db, env.space.ID, root.ID, "子树子", nil, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := UpdateDepartment(env.db, env.space.ID, root.ID, nil, &parent, nil, nil); !errors.Is(err, ErrDepartmentTooDeep) {
		t.Fatalf("移动整棵子树超过深度上限应拒绝，得到 %v", err)
	}
}

// 退出再重新加入按新成员处理：部门、岗位、单独权限不自动继承。
func TestRejoinResetsOrgFields(t *testing.T) {
	env := newOrgEnv(t)
	bob := env.add(t, "bob", RoleMember)
	dept, err := CreateDepartment(env.db, env.space.ID, 0, "车间", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	pos, err := CreatePosition(env.db, env.space.ID, dept.ID, "worker", "工人", []string{"chore:view"})
	if err != nil {
		t.Fatal(err)
	}
	override := `["chore:create"]`
	if _, err := UpdateMember(env.db, env.space.ID, bob.ID, MemberPatch{
		DepartmentID: &dept.ID, PositionID: &pos.ID, Permissions: &override,
	}); err != nil {
		t.Fatal(err)
	}
	if err := RemoveMember(env.db, env.space.ID, bob.ID); err != nil {
		t.Fatal(err)
	}
	back, err := AddMember(env.db, env.space.ID, env.users["bob"], RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	if back.DepartmentID != 0 || back.PositionID != 0 || back.Permissions != "" {
		t.Fatalf("重新加入应清空旧部门/岗位/权限: %+v", back)
	}
}

// 成员资料按库列宽校验，超长在入口拒绝而不是等换库时报错。
func TestMemberProfileLengthBoundaries(t *testing.T) {
	env := newOrgEnv(t)
	bob := env.add(t, "bob", RoleMember)
	tooLongName := strings.Repeat("名", 51)
	if _, err := UpdateMember(env.db, env.space.ID, bob.ID, MemberPatch{Nickname: &tooLongName}); err == nil {
		t.Fatal("超长昵称应被拒绝")
	}
	tooLongPhone := strings.Repeat("1", 31)
	if _, err := UpdateMember(env.db, env.space.ID, bob.ID, MemberPatch{Phone: &tooLongPhone}); err == nil {
		t.Fatal("超长电话应被拒绝")
	}
	okName := strings.Repeat("名", 50)
	if _, err := UpdateMember(env.db, env.space.ID, bob.ID, MemberPatch{Nickname: &okName}); err != nil {
		t.Fatalf("50 字昵称应接受: %v", err)
	}
}

// 岗位被直接删掉（绕过业务校验）时，解析要降级为空权限，而不是让成员整页 500。
func TestMissingPositionDegradesGracefully(t *testing.T) {
	env := newOrgEnv(t)
	bob := env.add(t, "bob", RoleMember)
	pos, err := CreatePosition(env.db, env.space.ID, 0, "leader", "组长", []string{"chore:view"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := UpdateMember(env.db, env.space.ID, bob.ID, MemberPatch{PositionID: &pos.ID}); err != nil {
		t.Fatal(err)
	}
	if err := env.db.Delete(&Position{}, pos.ID).Error; err != nil {
		t.Fatal(err)
	}
	eff := env.resolve(t, "bob")
	if eff.Source != SourcePositionMissing || len(eff.Caps) != 0 {
		t.Fatalf("悬空岗位应降级为空权限: %+v", eff)
	}
}

// 输入错误必须能被 HTTP 层识别成 400，不能和数据库故障一起变成 500。
func TestValidationErrorsAreClassified(t *testing.T) {
	env := newOrgEnv(t)
	if _, err := CreateSpace(env.db, env.users["alice"], " ", TypeOrganization); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("空名称应是输入错误，得到 %v", err)
	}
	if _, err := CreateDepartment(env.db, env.space.ID, 0, "", nil, 0); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("空部门名应是输入错误，得到 %v", err)
	}
	if _, err := CreateDepartment(env.db, env.space.ID, 0, "车间", []string{"bad:key"}, 0); !errors.Is(err, ErrInvalidCaps) {
		t.Fatalf("未知能力键应是权限配置错误，得到 %v", err)
	}
	if _, err := CreatePosition(env.db, env.space.ID, 0, "BAD", "组长", nil); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("非法岗位编码应是输入错误，得到 %v", err)
	}
	bob := env.add(t, "bob", RoleMember)
	nick := strings.Repeat("名", 51)
	if _, err := UpdateMember(env.db, env.space.ID, bob.ID, MemberPatch{Nickname: &nick}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("超长昵称应是输入错误，得到 %v", err)
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	api := r.Group("/x")
	api.Use(func(c *gin.Context) { c.Set("userID", env.users["alice"]); c.Set("role", "admin"); c.Next() })
	api.POST("/create", handleCreate(env.db, TypeOrganization))
	req := httptest.NewRequest(http.MethodPost, "/x/create", bytes.NewBufferString(`{"name":" "}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("输入错误应回 400，实际 %d %s", w.Code, w.Body.String())
	}
}

// 组织权限写入必须确认组织存在；成员权限必须是合法能力数组。
func TestOrgCapsAndMemberCapsValidation(t *testing.T) {
	env := newOrgEnv(t)
	bob := env.add(t, "bob", RoleMember)
	if err := SetOrgCaps(env.db, 99999, []string{"chore:view"}); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("不存在的组织应返回 ErrSpaceNotFound，得到 %v", err)
	}
	bad := "not-json"
	if _, err := UpdateMember(env.db, env.space.ID, bob.ID, MemberPatch{Permissions: &bad}); err == nil {
		t.Fatal("非法成员权限应被拒绝")
	}
	good := `["chore:view"]`
	if _, err := UpdateMember(env.db, env.space.ID, bob.ID, MemberPatch{Permissions: &good}); err != nil {
		t.Fatalf("合法成员权限应接受: %v", err)
	}
}

// 数据库唯一槽位必须真正拦住第二个组织管理员；归一要把旧数据修成恰好一个。
func TestOrgAdminSlotConstraint(t *testing.T) {
	env := newOrgEnv(t)
	first := SpaceMember{SpaceID: env.space.ID, UserID: env.users["bob"], Role: RoleAdmin, OrgAdminSlot: orgAdminSlot()}
	if err := env.db.Create(&first).Error; err == nil {
		// env 创建时已有管理员槽位 1，这里应直接撞唯一索引。
		t.Fatal("同一组织插入第二个管理员槽位应失败")
	}
	if err := env.db.Model(&SpaceMember{}).Where("space_id = ?", env.space.ID).
		Update("org_admin_slot", nil).Error; err != nil {
		t.Fatal(err)
	}
	// 旧数据：两个 role=admin、槽位都为空，归一后应只剩一个槽位 1。
	if _, err := AddMember(env.db, env.space.ID, env.users["bob"], RoleAdmin); !errors.Is(err, ErrOrgAdminExists) {
		// 槽位清空后业务层仍会看 role 计数，这里预期被业务层拒绝。
		t.Fatalf("已有管理员时再加管理员应被拒绝，得到 %v", err)
	}
}

func TestNormalizeOrgAdminsRepairsSlots(t *testing.T) {
	env := newOrgEnv(t)
	// 造两个 role=admin、槽位为空的旧行。
	for _, name := range []string{"bob", "carol"} {
		row := SpaceMember{SpaceID: env.space.ID, UserID: env.users[name], Role: RoleAdmin, JoinedAt: time.Now()}
		if err := env.db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := env.db.Model(&SpaceMember{}).Where("space_id = ?", env.space.ID).
		Update("org_admin_slot", nil).Error; err != nil {
		t.Fatal(err)
	}
	if err := NormalizeOrgAdmins(env.db); err != nil {
		t.Fatal(err)
	}
	var adminCount int64
	if err := env.db.Model(&SpaceMember{}).
		Where("space_id = ? AND role = ?", env.space.ID, RoleAdmin).
		Count(&adminCount).Error; err != nil {
		t.Fatal(err)
	}
	var slotCount int64
	if err := env.db.Model(&SpaceMember{}).
		Where("space_id = ? AND org_admin_slot = ?", env.space.ID, 1).
		Count(&slotCount).Error; err != nil {
		t.Fatal(err)
	}
	if adminCount != 1 || slotCount != 1 {
		t.Fatalf("归一后应恰好一个管理员与一个槽位，实际 admin=%d slot=%d", adminCount, slotCount)
	}
}

func ptrString(value string) *string { return &value }

// 组织列表的可见范围：只列组织（不混家庭空间），?all=1 只对超级管理员生效。
func TestListOrgsVisibility(t *testing.T) {
	env := newOrgEnv(t)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	api := r.Group("/api")
	who := ""
	api.Use(func(c *gin.Context) {
		c.Set("userID", env.users[who])
		if who == "alice" {
			c.Set("role", "admin")
		} else {
			c.Set("role", "user")
		}
		c.Next()
	})
	api.GET("/orgs", handleListOrgs(env.db))

	env.add(t, "bob", RoleMember)
	if _, err := CreateSpace(env.db, env.users["alice"], "第二组织", TypeOrganization); err != nil {
		t.Fatal(err)
	}
	// bob 还是家庭空间的创建者：家庭空间不能出现在组织列表里。
	if _, err := CreateSpace(env.db, env.users["bob"], "鲍勃的家", TypeFamily); err != nil {
		t.Fatal(err)
	}

	list := func(username, query string) []SpaceView {
		t.Helper()
		who = username
		req := httptest.NewRequest(http.MethodGet, "/api/orgs"+query, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s %s = %d %s", username, query, w.Code, w.Body.String())
		}
		var out struct {
			Data []SpaceView `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Data
	}

	got := list("bob", "")
	if len(got) != 1 || got[0].ID != env.space.ID || got[0].Role != RoleMember {
		t.Fatalf("bob 只应看到自己加入的组织（且带角色），得到 %+v", got)
	}
	if got := list("bob", "?all=1"); len(got) != 1 {
		t.Fatalf("非超级管理员的 all=1 不应扩大可见范围，得到 %d 个", len(got))
	}
	if got := list("alice", "?all=1"); len(got) != 2 {
		t.Fatalf("超级管理员应看到全部组织，得到 %d 个", len(got))
	}
	if got := list("dave", "?all=1"); len(got) != 0 {
		t.Fatalf("不是成员的组织不应出现在普通用户列表，得到 %d 个", len(got))
	}
}

// 管理者只能操作普通成员且不能操作自己：改其他管理者/自己部门岗位/角色/权限都 403。
func TestManagerCannotModifyPeersOrSelf(t *testing.T) {
	env := newOrgEnv(t)
	bob := env.add(t, "bob", RoleManager)
	dave := env.add(t, "dave", RoleManager)
	carol := env.add(t, "carol", RoleMember)
	dept, err := CreateDepartment(env.db, env.space.ID, 0, "车间", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	pos, err := CreatePosition(env.db, env.space.ID, 0, "leader", "组长", []string{"chore:delete"})
	if err != nil {
		t.Fatal(err)
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	api := r.Group("/api")
	api.Use(func(c *gin.Context) {
		name := c.GetHeader("X-Test-User")
		id, ok := env.users[name]
		if !ok {
			c.AbortWithStatus(http.StatusUnauthorized)
			return
		}
		c.Set("userID", id)
		role := "user"
		if name == "alice" {
			role = "admin"
		}
		c.Set("role", role)
		c.Next()
	})
	RegisterOrgRoutes(api, api, env.db)
	base := "/api/orgs/" + strconv.FormatUint(uint64(env.space.ID), 10)
	call := func(user, method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-Test-User", user)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	memberPath := func(m *SpaceMember) string {
		return base + "/members/" + strconv.FormatUint(uint64(m.ID), 10)
	}

	// 改同级管理者为普通成员：403
	if w := call("bob", http.MethodPatch, memberPath(dave), `{"role":"member"}`); w.Code != http.StatusForbidden {
		t.Fatalf("manager demote peer manager = %d %s, want 403", w.Code, w.Body.String())
	}
	// 改自己岗位以提权：403，且岗位不变
	if w := call("bob", http.MethodPatch, memberPath(bob), fmt.Sprintf(`{"position_id":%d}`, pos.ID)); w.Code != http.StatusForbidden {
		t.Fatalf("manager self position = %d %s, want 403", w.Code, w.Body.String())
	}
	// 改自己部门：403
	if w := call("bob", http.MethodPatch, memberPath(bob), fmt.Sprintf(`{"department_id":%d}`, dept.ID)); w.Code != http.StatusForbidden {
		t.Fatalf("manager self department = %d %s, want 403", w.Code, w.Body.String())
	}
	// 改自己角色/权限/资料：403
	if w := call("bob", http.MethodPatch, memberPath(bob), `{"role":"member"}`); w.Code != http.StatusForbidden {
		t.Fatalf("manager self role = %d, want 403", w.Code)
	}
	if w := call("bob", http.MethodPatch, memberPath(bob), `{"permissions":"[\"chore:view\"]"}`); w.Code != http.StatusForbidden {
		t.Fatalf("manager self permissions = %d, want 403", w.Code)
	}
	if w := call("bob", http.MethodPatch, memberPath(bob), `{"nickname":"me"}`); w.Code != http.StatusForbidden {
		t.Fatalf("manager self profile = %d, want 403", w.Code)
	}
	// 移出同级管理者/自己：403
	if w := call("bob", http.MethodDelete, memberPath(dave), ""); w.Code != http.StatusForbidden {
		t.Fatalf("manager remove peer manager = %d, want 403", w.Code)
	}
	if w := call("bob", http.MethodDelete, memberPath(bob), ""); w.Code != http.StatusForbidden {
		t.Fatalf("manager remove self = %d, want 403", w.Code)
	}
	// 管理普通成员仍应成功（改资料 + 分配部门岗位）
	okBody := fmt.Sprintf(`{"nickname":"carol2","department_id":%d,"position_id":%d}`, dept.ID, pos.ID)
	if w := call("bob", http.MethodPatch, memberPath(carol), okBody); w.Code != http.StatusOK {
		t.Fatalf("manager update ordinary member = %d %s, want 200", w.Code, w.Body.String())
	}
	// 验证越权请求没有落库
	var bobRow, daveRow SpaceMember
	if err := env.db.First(&bobRow, bob.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := env.db.First(&daveRow, dave.ID).Error; err != nil {
		t.Fatal(err)
	}
	if bobRow.PositionID != 0 || bobRow.DepartmentID != 0 || bobRow.Role != RoleManager || bobRow.Nickname != "" {
		t.Fatalf("manager self fields changed after denied requests: %+v", bobRow)
	}
	if daveRow.Role != RoleManager {
		t.Fatalf("peer manager role changed: %s", daveRow.Role)
	}
}

// 全局超管以普通成员身份加入组织时，解析结果仍应是组织管理员，能过 RequireOrgAdmin。
func TestGlobalSuperMemberStillOrgAdmin(t *testing.T) {
	env := newOrgEnv(t)
	sp, err := CreateSpace(env.db, env.users["erin"], "乙组织", TypeOrganization)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AddMember(env.db, sp.ID, env.users["alice"], RoleMember); err != nil {
		t.Fatal(err)
	}
	eff, err := ResolveOrgCaps(env.db, sp.ID, env.users["alice"], "admin", true)
	if err != nil {
		t.Fatal(err)
	}
	if eff.Role != RoleAdmin || eff.Source != SourceSuper {
		t.Fatalf("global super as member should resolve to org admin: %+v", eff)
	}
	if len(eff.Caps) != len(Matrix().Keys()) {
		t.Fatalf("global super should have all caps: %+v", eff.Caps)
	}
	// 真实作用域守卫链路：OrgScope + RequireOrgAdmin
	gin.SetMode(gin.TestMode)
	r := gin.New()
	api := r.Group("/api")
	api.Use(func(c *gin.Context) {
		c.Set("userID", env.users["alice"])
		c.Set("role", "admin")
		c.Next()
	})
	api.GET("/orgs/:spaceId/admin", OrgScope(env.db), RequireOrgAdmin(), func(c *gin.Context) {
		c.Status(http.StatusOK)
	})
	req := httptest.NewRequest(http.MethodGet, "/api/orgs/"+strconv.FormatUint(uint64(sp.ID), 10)+"/admin", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("global super member should pass RequireOrgAdmin, got %d %s", w.Code, w.Body.String())
	}
}

// orgMatrix 的并发 Configure/Matrix 在 -race 下必须干净。
func TestConfigureConcurrentMatrixRead(t *testing.T) {
	env := newOrgEnv(t)
	m := Matrix()
	if m == nil {
		t.Fatal("matrix should be configured")
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				Configure(m)
				if Matrix() == nil {
					t.Error("Matrix returned nil")
				}
			}
		}()
	}
	wg.Wait()
	_ = env
}
