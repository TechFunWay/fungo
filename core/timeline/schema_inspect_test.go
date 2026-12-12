package timeline

import (
	"strings"
	"testing"
)

// TestTimelineSchema 校验交付物 1 的口径：索引真的按主查询建出来了
// （space_id + occurred_at DESC 复合索引 + (space_id, dedup_key) 唯一索引）。
// 断言读 sqlite_master 里的原始 DDL，不靠 gorm 自说自话。
func TestTimelineSchema(t *testing.T) {
	db := newTimelineDB(t)
	var ddls []string
	if err := db.Raw("SELECT sql FROM sqlite_master WHERE type='index' AND tbl_name='timeline_events' AND sql IS NOT NULL").Scan(&ddls).Error; err != nil {
		t.Fatal(err)
	}
	if len(ddls) != 2 {
		t.Fatalf("timeline_events 上应恰好 2 条具名索引，实际 %d 条: %v", len(ddls), ddls)
	}
	hasOccurred := false
	hasDedupUnique := false
	for _, ddl := range ddls {
		t.Log(ddl)
		down := strings.ToLower(ddl)
		if strings.Contains(down, "idx_timeline_space_occurred") && strings.Contains(down, "desc") {
			hasOccurred = true
		}
		if strings.Contains(down, "unique") && strings.Contains(down, "idx_timeline_dedup") {
			hasDedupUnique = true
		}
	}
	if !hasOccurred {
		t.Fatal("缺少 (space_id, occurred_at DESC) 主查询索引")
	}
	if !hasDedupUnique {
		t.Fatal("缺少 (space_id, dedup_key) 唯一索引")
	}
}
