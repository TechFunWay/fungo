package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/TechFunWay/appforge/core/feature"

	"github.com/gin-gonic/gin"
)

// TestFeaturesEndpointListsRegistry 锁住 /api/features：装了哪些件、没装的为什么，
// 必须能从接口里看到，否则「按需装配」出了问题是不可排查的。
func TestFeaturesEndpointListsRegistry(t *testing.T) {
	engine := gin.New()
	engine.GET("/api/features", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"code": 0, "message": "success", "data": feature.Statuses()})
	})
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/features", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	var resp struct {
		Data []feature.View `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解不出来: %v body=%s", err, w.Body.String())
	}
	// server 的测试二进制不一定 import 可插拔件，所以这里只验形状：
	// 有件时字段齐、没件时是空数组而不是 null。
	if resp.Data == nil {
		t.Fatal("data 不能是 null")
	}
	for _, v := range resp.Data {
		if v.ID == "" || v.Name == "" {
			t.Fatalf("件清单缺 ID 或名字: %+v", v)
		}
	}
}
