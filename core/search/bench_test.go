// bench_test.go：LIKE 后端的量级实测。默认 go test 跳过（跑起来要几秒），
// 要复现数字用：go test -run '^$' -bench BenchmarkLike -benchtime 5x ./core/search/
//
// 这组数据是 doc.go 里「为什么默认 LIKE 够用」的依据，也是「什么时候该换 FTS5」
// 的判断基准；行数与列宽都是按家庭 / 个人系统的真实上限取的。
package search

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/TechFunWay/appforge/core/database"

	"gorm.io/gorm"
)

// benchDB 建一张带 space_id 索引、正文列 ~1KB 的表，塞 n 行；其中 1/10 含检索词。
func benchDB(b testing.TB, n int, bodyLen int) *gorm.DB {
	b.Helper()
	db, err := database.InitDB(b.TempDir() + "/bench.db")
	if err != nil {
		b.Fatalf("open: %v", err)
	}
	if err := db.Exec("CREATE TABLE memo_items (id INTEGER PRIMARY KEY, space_id INTEGER, title TEXT, body TEXT, deleted TEXT)").Error; err != nil {
		b.Fatalf("create: %v", err)
	}
	if err := db.Exec("CREATE INDEX idx_bench_space ON memo_items (space_id, id DESC)").Error; err != nil {
		b.Fatalf("index: %v", err)
	}
	body := strings.Repeat("啊", bodyLen)
	tx := db.Begin()
	for i := 0; i < n; i++ {
		title := fmt.Sprintf("普通条目 %d", i)
		if i%10 == 0 {
			title = fmt.Sprintf("感冒发烧条目 %d", i)
		}
		if err := tx.Exec("INSERT INTO memo_items (space_id,title,body,deleted) VALUES (?,?,?,?)",
			7, title, body, "").Error; err != nil {
			b.Fatalf("insert: %v", err)
		}
	}
	if err := tx.Commit().Error; err != nil {
		b.Fatalf("commit: %v", err)
	}
	return db
}

func BenchmarkLike10k(b *testing.B)      { benchmarkLike(b, 10000, 500) }
func BenchmarkLike50k(b *testing.B)      { benchmarkLike(b, 50000, 500) }
func BenchmarkLike200k(b *testing.B)     { benchmarkLike(b, 200000, 500) }
func BenchmarkLikeWideBody(b *testing.B) { benchmarkLike(b, 20000, 2000) }

func benchmarkLike(b *testing.B, rows, bodyLen int) {
	resetRegistry(b)
	db := benchDB(b, rows, bodyLen)
	b.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	spec := memoSource()
	spec.CandidateLimit = maxCandidateLimit // 测最坏情况：候选闸门放到最大
	RegisterTable(spec)

	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Query(ctx, db, "感冒 发烧", Options{SpaceID: 7, Limit: DefaultLimit}); err != nil {
			b.Fatalf("Query: %v", err)
		}
	}
	b.ReportMetric(float64(rows), "rows")
}
