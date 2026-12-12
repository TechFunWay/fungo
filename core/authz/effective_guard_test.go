// effective_guard_test.go：补齐既有守卫面 Effective 的回归（纯新增用例，不动被测代码）。
package authz

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestEffectiveInContext(t *testing.T) {
	m := demoMatrix(t)
	gin.SetMode(gin.TestMode)
	cases := []struct {
		role, perms string
		want        []string
	}{
		{"owner", "[]", m.Keys()},
		{"editor", "", []string{"item:view", "item:create", "item:edit", "member:view"}},
		{"editor", `["item:delete"]`, []string{"item:delete"}},
		{"viewer", "坏数据", []string{"item:view", "member:view"}},
		{"ghost", "", []string{}},
	}
	for _, tc := range cases {
		var got []string
		r := gin.New()
		r.GET("/x", func(c *gin.Context) {
			Put(c, tc.role, tc.perms)
			got = m.Effective(c)
			c.Status(http.StatusNoContent)
		})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/x", nil))
		if w.Code != http.StatusNoContent {
			t.Fatalf("%s/%s 状态码 %d", tc.role, tc.perms, w.Code)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%s/%s Effective=%v want %v", tc.role, tc.perms, got, tc.want)
		}
	}
}
