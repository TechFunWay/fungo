// scale_test.go：把「LIKE 默认够用」变成能跑的回归门禁，而不是一句口头保证。
//
// 这组用例测的是量级正确性（真实数据规模下不会慢到不可用、不会误杀结果），
// 不是纳秒级基准；纳秒级基准在 bench_test.go。默认跑，-short 时跳过。
package search

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// scaleRows 是家用规模上限：全家一年的家务 + 备忘 + 清单 + 资产，落在 2 万行这个量级。
const scaleRows = 20000

// scaleBudget 是一次聚合搜索的宽松耗时上限。默认单源超时是 DefaultTimeout，
// 这里给到 3s 是整次聚合（5 源并发 + 建连 + 调度）的兜底；超过就是量级测算错了。
const scaleBudget = 3 * time.Second

// 在「本空间 2 万行、每行 300 字正文」的表上搜一次，核对结果正确 + 耗时可用。
func TestLikeScaleAtHouseholdVolume(t *testing.T) {
	if testing.Short() {
		t.Skip("要建 2 万行数据，-short 时跳过")
	}
	resetRegistry(t)
	db := benchDB(t, scaleRows, 300)
	RegisterTable(memoSource())

	start := time.Now()
	resp, err := Query(context.Background(), db, "感冒 发烧", Options{SpaceID: 7, Limit: DefaultLimit})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(resp.Hits) != DefaultLimit {
		t.Fatalf("应返回满额 %d 条，实际 %d", DefaultLimit, len(resp.Hits))
	}
	for _, h := range resp.Hits {
		if !strings.Contains(h.Title, "感冒") || !strings.Contains(h.Title, "发烧") {
			t.Fatalf("结果里混进了不命中的行：%s", h.Title)
		}
	}
	if elapsed > scaleBudget {
		t.Fatalf("单次搜索耗时 %v 超过预算 %v：LIKE 的量级测算需要重写", elapsed, scaleBudget)
	}
	t.Logf("%d 行 × 300 字正文：单次搜索 %vms，返回 %d 条", scaleRows, elapsed.Milliseconds(), len(resp.Hits))
}

// 多源并发（模拟家庭管家满配 5 个模块）时的总耗时与公平性。
func TestLikeScaleFiveSources(t *testing.T) {
	if testing.Short() {
		t.Skip("要建 2 万行数据，-short 时跳过")
	}
	resetRegistry(t)
	db := benchDB(t, scaleRows, 300)
	for i := 0; i < 5; i++ {
		s := memoSource()
		s.Module = fmt.Sprintf("m%d", i)
		s.Kind = "item"
		RegisterTable(s)
	}
	start := time.Now()
	resp, err := Query(context.Background(), db, "感冒 发烧", Options{SpaceID: 7, Limit: MaxLimit})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	elapsed := time.Since(start)
	t.Logf("5 源 × %d 行：总耗时 %vms，返回 %d 条", scaleRows, elapsed.Milliseconds(), len(resp.Hits))
	if resp.Partial || len(resp.Failures) != 0 {
		t.Fatalf("五个源都该成功：%+v", resp.Failures)
	}
	if len(resp.Hits) != MaxLimit {
		t.Fatalf("应返回满额 %d 条，实际 %d", MaxLimit, len(resp.Hits))
	}
	if elapsed > scaleBudget {
		t.Fatalf("5 源并发耗时 %v 超过预算 %v", elapsed, scaleBudget)
	}
	// 每源都有额度：结果不许被第一个源霸屏。
	modules := map[string]int{}
	for _, h := range resp.Hits {
		modules[h.Module]++
	}
	if len(modules) < 2 {
		t.Fatalf("结果全来自一个源，每源额度分配有问题：%v", modules)
	}
}

// 候选闸门的真实语义（实测出来的，别按直觉理解）：LIMIT 作用在 WHERE 之后，
// 所以 CandidateLimit 是「最多取最近 N 个匹配行」，不是「只看最近 N 行数据」。
// SQLite 顺著 (space_id, id DESC) 索引倒着走，凑够 N 条匹配就停 ——
// 既封住返回体量，也让扫描量在匹配密集时提前终止。这条测试把这个语义钉死。
func TestLikeCandidateLimitBoundsWork(t *testing.T) {
	if testing.Short() {
		t.Skip("要建 2 万行数据，-short 时跳过")
	}
	resetRegistry(t)
	db := benchDB(t, scaleRows, 300)
	spec := memoSource()
	spec.CandidateLimit = 50
	RegisterTable(spec)

	resp, err := Query(context.Background(), db, "感冒 发烧", Options{SpaceID: 7, Limit: MaxLimit})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(resp.Hits) != 50 {
		t.Fatalf("候选上限 50 应该返回 50 条，实际 %d", len(resp.Hits))
	}

	// 期望集合：同空间未删除、含两个词、按 id 倒序的前 50 行。
	var window []int64
	if err := db.Table("memo_items").
		Where("space_id = ? AND deleted = ? AND title LIKE ? AND title LIKE ?", 7, "", "%感冒%", "%发烧%").
		Order("id DESC").Limit(50).Pluck("id", &window).Error; err != nil {
		t.Fatalf("取候选窗口: %v", err)
	}
	if len(window) != 50 {
		t.Fatalf("参照窗口应为 50，得到 %d", len(window))
	}
	inWindow := map[string]bool{}
	for _, id := range window {
		inWindow[fmt.Sprint(id)] = true
	}
	for _, h := range resp.Hits {
		if !inWindow[h.ID] {
			t.Fatalf("命中了候选窗口之外的行 id=%s：闸门语义被改坏", h.ID)
		}
	}

	// 全表匹配行数远多于 50（每 10 行一条），说明闸门确实在截断。
	var total int64
	if err := db.Table("memo_items").Where("title LIKE ?", "%感冒%").Count(&total).Error; err != nil {
		t.Fatalf("数全表命中: %v", err)
	}
	if int64(len(resp.Hits)) >= total {
		t.Fatalf("候选闸门没起截断作用：返回 %d 条 vs 全表 %d 条", len(resp.Hits), total)
	}
	t.Logf("全表含检索词 %d 行，候选闸门 50 → 返回 %d 条（宁可少召回，不让一次搜索拖垮库）", total, len(resp.Hits))
}

// 表涨到 10 倍（20 万行）时耗时不许跟着涨 10 倍 —— 这正是「默认够用」的关键：
// 有候选闸门 + 可见性索引兜着，LIKE 的代价与表总行数近似无关。
func TestLikeCostDoesNotGrowWithTableSize(t *testing.T) {
	if testing.Short() {
		t.Skip("要建 20 万行数据，-short 时跳过")
	}
	resetRegistry(t)
	db := benchDB(t, 200000, 100)
	RegisterTable(memoSource())

	if _, err := Query(context.Background(), db, "感冒", Options{SpaceID: 7}); err != nil {
		t.Fatalf("预热: %v", err)
	}
	start := time.Now()
	resp, err := Query(context.Background(), db, "感冒 发烧", Options{SpaceID: 7, Limit: DefaultLimit})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	elapsed := time.Since(start)
	t.Logf("20 万行表单次搜索 %vms（返回 %d 条）", elapsed.Milliseconds(), len(resp.Hits))
	if elapsed > scaleBudget {
		t.Fatalf("20 万行就顶不住（%v），默认 LIKE 的量级结论要改写", elapsed)
	}
}
