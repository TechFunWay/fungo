package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/TechFunWay/appforge/core/model"

	"github.com/gin-gonic/gin"
)

// /api/admin/tables 是排障入口：这张表归谁、缺了拦不拦恢复。
// 断言注册表序列化后的字段齐（Table/Owner/Bundle/Comment），防改字段名悄悄破坏管理端与脚本。
func TestTablesEndpointShape(t *testing.T) {
	snap := model.Snapshot()
	t.Cleanup(func() { model.Restore(snap) })
	model.Register(model.Spec{Table: "probe_items", Owner: "app:probe", Bundle: model.BundleAdvisory, Comment: "探针表"})

	engine := gin.New()
	engine.GET("/api/admin/tables", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"code": 0, "message": "success", "data": model.All()})
	})
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/admin/tables", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	var resp struct {
		Data []struct {
			Table   string `json:"Table"`
			Owner   string `json:"Owner"`
			Bundle  int    `json:"Bundle"`
			Comment string `json:"Comment"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解不出来: %v body=%s", err, w.Body.String())
	}
	found := false
	for _, row := range resp.Data {
		if row.Table == "probe_items" {
			found = true
			if row.Owner != "app:probe" || row.Comment != "探针表" || row.Bundle != int(model.BundleAdvisory) {
				t.Fatalf("探针表字段不齐: %+v", row)
			}
		}
	}
	if !found {
		t.Fatalf("清单里没有探针表：%d 条", len(resp.Data))
	}
	// framework 的必备表声明必须在清单里（core/database init 登记）——恢复校验的地基。
	usersFound := false
	for _, row := range resp.Data {
		if row.Table == "users" && row.Bundle == int(model.BundleRequired) {
			usersFound = true
		}
	}
	if !usersFound {
		t.Fatal("users 必备表声明缺失：core/database 与注册表的接线断了")
	}
}
