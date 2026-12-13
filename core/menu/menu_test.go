package menu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/TechFunWay/fungo/core/authz"
	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/sysconfig"
)

func newMatrix(t *testing.T) *authz.Matrix {
	t.Helper()
	matrix, err := authz.New(authz.Options{
		Modules: []authz.Module{
			{Module: "order", Label: "工单", Actions: []authz.Action{
				{Key: "order:view", Act: "view", Label: "查看"},
				{Key: "order:manage", Act: "manage", Label: "管理"},
			}},
			{Module: "report", Label: "报表", Actions: []authz.Action{
				{Key: "report:view", Act: "view", Label: "查看"},
			}},
		},
		RoleDefaults: map[string][]string{},
		SuperRoles:   []string{"admin"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return matrix
}

func seedMenus() {
	Register(
		Node{ID: "order", Label: "工单", Icon: "clipboard", Sort: 20, Cap: "order:view", Module: "order"},
		Node{ID: "order.settings", Parent: "order", Label: "工单设置", Route: "/orders/settings", Sort: 10, Cap: "order:manage"},
		Node{ID: "order.list", Parent: "order", Label: "工单列表", Route: "/orders", Sort: 20},
		Node{ID: "report", Label: "报表", Route: "/reports", Sort: 10, Cap: "report:view"},
	)
}

func ids(nodes []View) []string {
	out := make([]string, 0, len(nodes))
	for _, node := range nodes {
		out = append(out, node.ID)
	}
	return out
}

// 菜单树按 Sort 排序、子节点挂在正确父级下。
func TestBuildTreeOrdersAndNests(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	seedMenus()

	tree := Build(BuildOptions{Caps: []string{"order:view", "order:manage", "report:view"}, FilterByCaps: true})
	if got := strings.Join(ids(tree), ","); got != "report,order" {
		t.Fatalf("根节点顺序 = %s, want report,order", got)
	}
	if got := strings.Join(ids(tree[1].Children), ","); got != "order.settings,order.list" {
		t.Fatalf("子节点顺序 = %s, want order.settings,order.list", got)
	}
}

// 能力未命中的菜单连同子树一起消失；父级没了子级不能单独冒出来。
func TestBuildFiltersByCapability(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	seedMenus()

	tree := Build(BuildOptions{Caps: []string{"order:view"}, FilterByCaps: true})
	if len(tree) != 1 || tree[0].ID != "order" {
		t.Fatalf("只应有工单根节点，得到 %v", ids(tree))
	}
	if len(tree[0].Children) != 1 || tree[0].Children[0].ID != "order.list" {
		t.Fatalf("工单设置不该出现，子节点 = %v", ids(tree[0].Children))
	}

	empty := Build(BuildOptions{Caps: nil, FilterByCaps: true})
	if len(empty) != 0 {
		t.Fatalf("没有任何能力时不该有菜单，得到 %v", ids(empty))
	}
}

// 管理员隐藏与模块停用都按「子树一起消失」处理。
func TestBuildHiddenAndModuleUnavailable(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	seedMenus()

	tree := Build(BuildOptions{
		Caps:         []string{"order:view", "order:manage", "report:view"},
		FilterByCaps: true,
		Hidden:       map[string]bool{"order.list": true},
	})
	if len(tree[1].Children) != 1 || tree[1].Children[0].ID != "order.settings" {
		t.Fatalf("隐藏 order.list 后子节点 = %v", ids(tree[1].Children))
	}

	tree = Build(BuildOptions{
		Caps:            []string{"order:view", "order:manage", "report:view"},
		FilterByCaps:    true,
		ModuleAvailable: func(module string) bool { return module != "order" },
	})
	if len(tree) != 1 || tree[0].ID != "report" {
		t.Fatalf("模块停用后整棵工单树都应消失，得到 %v", ids(tree))
	}
}

// 启动校验：父级不存在、能力键未登记、父级链成环都要报出来。
func TestValidateReportsRegistrationProblems(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	Register(
		Node{ID: "orphan", Parent: "missing", Label: "孤儿"},
		Node{ID: "typo", Label: "错键", Cap: "order:unknown"},
		Node{ID: "a", Label: "甲", Parent: "b"},
		Node{ID: "b", Label: "乙", Parent: "a"},
	)
	err := Validate(newMatrix(t))
	if err == nil {
		t.Fatal("应报告注册问题")
	}
	message := err.Error()
	for _, want := range []string{"父级 \"missing\" 不存在", "order:unknown", "成环"} {
		if !strings.Contains(message, want) {
			t.Fatalf("错误信息缺少 %q：%s", want, message)
		}
	}
}

// 没有配置矩阵的老应用不按能力过滤，只受隐藏与模块开关影响。
func TestValidateSkipsCapsWithoutMatrix(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	Register(Node{ID: "legacy", Label: "旧菜单", Cap: "whatever"})
	if err := Validate(nil); err != nil {
		t.Fatalf("未配置矩阵时不该校验能力键: %v", err)
	}
	if tree := Build(BuildOptions{FilterByCaps: false}); len(tree) != 1 {
		t.Fatalf("老应用应看到全部菜单，得到 %v", ids(tree))
	}
}

// 接口端到端：按上下文能力过滤，并应用 menu_hidden 配置。
func TestHandleListFiltersAndReadsHiddenConfig(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	seedMenus()
	authz.SetDefault(newMatrix(t))
	t.Cleanup(func() { authz.SetDefault(nil) })
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&database.SystemConfig{}); err != nil {
		t.Fatal(err)
	}
	if err := sysconfig.UpdateConfig(db, HiddenKey, "report", 0); err != nil {
		t.Fatal(err)
	}

	gin.SetMode(gin.TestMode)
	router := gin.New()
	api := router.Group("/api")
	api.Use(func(c *gin.Context) {
		authz.PutCaps(c, []string{"order:view"})
		c.Next()
	})
	RegisterRoutes(api, db)

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/menus", nil)
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", recorder.Code, recorder.Body.String())
	}
	var payload struct {
		Data struct {
			Items []View `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("解析响应: %v body=%s", err, recorder.Body.String())
	}
	// report 被隐藏；order 下只有“列表”（settings 需要 order:manage）。
	if len(payload.Data.Items) != 1 || payload.Data.Items[0].ID != "order" {
		t.Fatalf("items = %+v", payload.Data.Items)
	}
	children := payload.Data.Items[0].Children
	if len(children) != 1 || children[0].ID != "order.list" {
		t.Fatalf("子节点 = %+v", children)
	}
}
