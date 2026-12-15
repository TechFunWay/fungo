package qrcode

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// decodeData 把标准响应信封解出来，断言只看字段值：
// 纯文本断言一旦字段顺序变了就假失败，结构断言才稳。
func decodeData(t *testing.T, body string) map[string]interface{} {
	t.Helper()
	var top map[string]interface{}
	if err := json.Unmarshal([]byte(body), &top); err != nil {
		t.Fatalf("解析响应失败: %v body=%s", err, body)
	}
	data, ok := top["data"].(map[string]interface{})
	if !ok {
		t.Fatalf("响应没有 data 字段: %s", body)
	}
	return data
}

// TestStatsEndpointsNeverReturnPlaintext 要求 4 / 要求 5：开了原文留存之后，
// 统计与导出接口仍然一个字都不许吐出原文——只给指纹与数字。
func TestStatsEndpointsNeverReturnPlaintext(t *testing.T) {
	db := newQRDB(t)
	mustSetConfig(t, db, ConfigRetainContent, "true")

	// 两行都带原文：一行模拟升级前逐请求写入的遗留行（还没有指纹），
	// 一行是开关打开后走正常路径写的。
	if err := db.Exec("INSERT INTO qr_code_stats (content, size, created_at) VALUES (?, 256, ?)",
		"legacy-"+secret, time.Now()).Error; err != nil {
		t.Fatal(err)
	}
	if w := doQR(t, newPublicRouter(db), "/api/qrcode?content="+urlQuery(secret)); w.Code != http.StatusOK {
		t.Fatalf("出图失败: %d %s", w.Code, w.Body.String())
	}

	router := newAdminRouter(db)
	w := doQR(t, router, "/api/qrcode/admin/stats")
	if w.Code != http.StatusOK {
		t.Fatalf("stats status = %d body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	for _, leak := range []string{secret, "token=", "legacy-https", "not-leak", "example.com"} {
		if strings.Contains(strings.ToLower(body), strings.ToLower(leak)) {
			t.Fatalf("统计接口吐出了原文片段 %q: %s", leak, body)
		}
	}

	data := decodeData(t, body)
	if data["total"] != float64(2) {
		t.Fatalf("total = %v, want 2", data["total"])
	}
	items, ok := data["items"].([]interface{})
	if !ok || len(items) != 2 {
		t.Fatalf("items 不对: %v", data["items"])
	}
	newest := items[0].(map[string]interface{})
	if newest["fingerprint"] != fpSecret {
		t.Fatalf("最新一行的指纹 = %v, want %s", newest["fingerprint"], fpSecret)
	}
	if newest["content_bytes"] != float64(len(secret)) {
		t.Fatalf("content_bytes = %v", newest["content_bytes"])
	}
	if newest["has_content"] != true {
		t.Fatalf("has_content = %v, want true（开了留存就该如实报）", newest["has_content"])
	}
	if _, leaked := newest["content"]; leaked {
		t.Fatalf("统计项里出现了 content 键: %v", newest)
	}
	if data["rows_with_content"] != float64(2) {
		t.Fatalf("rows_with_content = %v, want 2", data["rows_with_content"])
	}

	// 导出接口同样只给指纹与数字。
	e := doQR(t, router, "/api/qrcode/admin/stats/export")
	if e.Code != http.StatusOK {
		t.Fatalf("export status = %d body=%s", e.Code, e.Body.String())
	}
	if strings.Contains(e.Body.String(), secret) {
		t.Fatalf("导出接口吐出了原文: %s", e.Body.String())
	}
	records, err := csv.NewReader(bytes.NewReader(e.Body.Bytes())).ReadAll()
	if err != nil {
		t.Fatalf("解析导出 CSV: %v", err)
	}
	if len(records) != 3 {
		t.Fatalf("导出行数 = %d, want 表头 + 2 行: %#v", len(records), records)
	}
	for _, col := range records[0] {
		if strings.EqualFold(col, "content") {
			t.Fatalf("导出里出现了原文列: %#v", records[0])
		}
	}
	for _, want := range []string{"fingerprint", "content_bytes", "has_content"} {
		if !contains(records[0], want) {
			t.Fatalf("导出缺列 %s: %#v", want, records[0])
		}
	}
}

// TestStatsReportsPolicy 统计接口要让管理员看得见当前口径：
// 开关状态、两个保留期、库里还有多少行留着原文。
func TestStatsReportsPolicy(t *testing.T) {
	db := newQRDB(t)
	mustSetConfig(t, db, ConfigStatRetentionDays, "30")
	if w := doQR(t, newPublicRouter(db), "/api/qrcode?content="+urlQuery(secret)); w.Code != http.StatusOK {
		t.Fatalf("出图失败: %d", w.Code)
	}

	data := decodeData(t, doQR(t, newAdminRouter(db), "/api/qrcode/admin/stats").Body.String())
	if data["retain_content"] != false {
		t.Fatalf("retain_content = %v, want false", data["retain_content"])
	}
	if data["stat_retention_days"] != float64(30) {
		t.Fatalf("stat_retention_days = %v, want 30", data["stat_retention_days"])
	}
	if data["content_retention_days"] != float64(DefaultContentRetentionDays) {
		t.Fatalf("content_retention_days = %v", data["content_retention_days"])
	}
	if data["rows_with_content"] != float64(0) {
		t.Fatalf("默认口径下 rows_with_content 应为 0，实际 %v", data["rows_with_content"])
	}
	if data["distinct_contents"] != float64(1) {
		t.Fatalf("distinct_contents = %v, want 1", data["distinct_contents"])
	}

	// 开了留存之后这两个数要如实反映出来。
	mustSetConfig(t, db, ConfigRetainContent, "true")
	if w := doQR(t, newPublicRouter(db), "/api/qrcode?content="+urlQuery(secret)); w.Code != http.StatusOK {
		t.Fatalf("出图失败: %d", w.Code)
	}
	data = decodeData(t, doQR(t, newAdminRouter(db), "/api/qrcode/admin/stats").Body.String())
	if data["retain_content"] != true || data["rows_with_content"] != float64(1) {
		t.Fatalf("统计没反映开启的留存开关: %v", data)
	}
}

// TestStatsNilDBDoesNotPanic 没挂库时统计接口要 5xx 而不是 panic。
func TestStatsNilDBDoesNotPanic(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("nil db 时统计接口 panic: %v", r)
		}
	}()
	for _, path := range []string{"/api/qrcode/admin/stats", "/api/qrcode/admin/stats/export"} {
		w := doQR(t, newAdminRouter(nil), path)
		if w.Code < http.StatusBadRequest {
			t.Fatalf("%s status = %d, want 4xx/5xx", path, w.Code)
		}
		if strings.Contains(w.Body.String(), secret) {
			t.Fatalf("%s 错误响应带了内容: %s", path, w.Body.String())
		}
	}
}

// TestStatsPaginationClamped 非法分页参数要回落默认、要压到上限，不许把整张表拖出来。
func TestStatsPaginationClamped(t *testing.T) {
	db := newQRDB(t)
	for i := 0; i < 3; i++ {
		insertStat(t, db, "content", "", i)
	}
	router := newAdminRouter(db)

	w := doQR(t, router, "/api/qrcode/admin/stats?pageSize=abc&page=0")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200（非法参数要回落默认而不是报错）", w.Code)
	}
	data := decodeData(t, w.Body.String())
	if data["page"] != float64(1) || data["page_size"] != float64(20) {
		t.Fatalf("分页默认值不对: page=%v page_size=%v", data["page"], data["page_size"])
	}
	if items, ok := data["items"].([]interface{}); !ok || len(items) != 3 {
		t.Fatalf("items 不对: %v", data["items"])
	}

	w = doQR(t, router, "/api/qrcode/admin/stats?pageSize=999999&page=-5")
	data = decodeData(t, w.Body.String())
	if got := data["page_size"].(float64); got > 100 {
		t.Fatalf("pageSize = %v 没被压到 100 以内", got)
	}
}

func contains(haystack []string, needle string) bool {
	for _, s := range haystack {
		if s == needle {
			return true
		}
	}
	return false
}

// MySQL 8 的 CAST 不支持 INTEGER 目标类型，平均值取整表达式必须按方言切换。
func TestAvgContentBytesExprPerDialect(t *testing.T) {
	mysqlExpr := avgContentBytesExpr("mysql")
	if !strings.Contains(mysqlExpr, "as signed") || strings.Contains(strings.ToLower(mysqlExpr), "as integer") {
		t.Fatalf("mysql 表达式非法: %s", mysqlExpr)
	}
	for _, driver := range []string{"sqlite", "postgres", ""} {
		expr := avgContentBytesExpr(driver)
		if !strings.Contains(expr, "as integer") || strings.Contains(strings.ToLower(expr), "as signed") {
			t.Fatalf("%s 表达式不符合预期: %s", driver, expr)
		}
	}
	// 聚合查询在 SQLite 上仍需可执行（既有接口测试也覆盖实际返回）。
	db := newQRDB(t)
	insertStat(t, db, "abc", "", 0)
	agg, err := loadStatsAggregate(db)
	if err != nil || agg.Total != 1 || agg.AvgContentBytes != 3 {
		t.Fatalf("aggregate = %+v, err=%v", agg, err)
	}
}
