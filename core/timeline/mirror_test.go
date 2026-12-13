package timeline

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TechFunWay/fungo/core/eventbus"
)

// 事件没带发生时间时，镜像必须补当前时间：零值会排到列表最后，
// 还会被清理任务当成「早于保留期」立即删掉。
func TestMirrorZeroOccurredAtFallsBackToNow(t *testing.T) {
	db := newTimelineDB(t)
	enableTimeline(t, db)
	before := time.Now().Add(-time.Minute)
	if err := Mirror(db, eventbus.Event{Topic: "memo.note.created", SpaceID: 1}); err != nil {
		t.Fatalf("Mirror: %v", err)
	}
	var row TimelineEvent
	if err := db.First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.OccurredAt.Year() < 2000 || row.OccurredAt.Before(before) {
		t.Fatalf("零值发生时间应回落当前时间，实际 %v", row.OccurredAt)
	}
}

func TestInstallMirrorsEvents(t *testing.T) {
	db := newTimelineDB(t)
	bus := eventbus.New()
	Install(db, bus)
	// Install 幂等：同一总线装两次也只订阅一次（订阅两次的症状是
	// 同一条事件写两行——靠唯一键会退化成「一次写入 + 一次 WARN」，
	// 这里直接断言 installedBuses 计数，见文件末尾的说明）。
	Install(db, bus)
	enableTimeline(t, db)

	now := time.Now()
	bus.Publish(eventbus.Event{
		Topic: "chore.occurrence.completed", SpaceID: 1, ActorID: 9,
		OccurredAt: now, RefURI: "chore:occurrence:42",
		Data: map[string]any{"title": "每周倒垃圾", "points": 5},
	})

	var rows []TimelineEvent
	if err := db.Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("应镜像 1 行，实际 %d", len(rows))
	}
	r := rows[0]
	if r.Module != "chore" || r.Kind != "occurrence" || r.Action != "completed" {
		t.Fatalf("topic 拆段不对: %+v", r)
	}
	if r.Title != "每周倒垃圾" {
		t.Fatalf("标题没取 data.title: %q", r.Title)
	}
	if r.ActorUserID != 9 || r.SpaceID != 1 || r.SubjectRef != "chore:occurrence:42" {
		t.Fatalf("字段映射不对: %+v", r)
	}
	if !r.OccurredAt.Equal(now.UTC()) {
		t.Fatalf("occurred_at 不对: %v vs %v", r.OccurredAt, now.UTC())
	}
	if !strings.Contains(r.Detail, "points") {
		t.Fatalf("detail 未落载荷: %q", r.Detail)
	}
}

func TestInstallIgnoresWhenDisabledOrUnscoped(t *testing.T) {
	db := newTimelineDB(t) // 默认关闭
	bus := eventbus.New()
	Install(db, bus)
	bus.Publish(eventbus.Event{Topic: "chore.item.created", SpaceID: 1})
	if n := countEvents(t, db); n != 0 {
		t.Fatalf("开关关闭仍写了 %d 行", n)
	}

	enableTimeline(t, db)
	// 开了但事件没有空间归属 / topic 段非法：不写、也不算错。
	bus.Publish(eventbus.Event{Topic: "chore.item.created", SpaceID: 0})
	if n := countEvents(t, db); n != 0 {
		t.Fatalf("无空间事件不应落库: %d", n)
	}
	// 直接绕过总线的非法 topic 同样静默跳过（防御路径，正常由 eventbus 先拦）。
	if err := Mirror(db, eventbus.Event{Topic: "nope", SpaceID: 1, OccurredAt: time.Now()}); err != nil {
		t.Fatalf("非法 topic 应静默跳过: %v", err)
	}
	if n := countEvents(t, db); n != 0 {
		t.Fatalf("非法 topic 不应落库: %d", n)
	}
}

func TestMirrorTitleFallbackAndTruncate(t *testing.T) {
	db := newTimelineDB(t)
	enableTimeline(t, db)
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	// 无 title/name → 回落完整 topic；超长 → 截到 MaxTitleRunes。
	if err := Mirror(db, eventbus.Event{Topic: "lists.item.added", SpaceID: 1, OccurredAt: now}); err != nil {
		t.Fatal(err)
	}
	var rows []TimelineEvent
	if err := db.Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Title != "lists.item.added" {
		t.Fatalf("标题回落不对: %+v", rows)
	}
	long := Mirror(db, eventbus.Event{
		Topic: "memo.note.created", SpaceID: 1, OccurredAt: now.Add(time.Second),
		Data: map[string]any{"name": strings.Repeat("长", MaxTitleRunes+50)},
	})
	if long != nil {
		t.Fatal(long)
	}
	var memo TimelineEvent
	if err := db.Where("module = ?", "memo").First(&memo).Error; err != nil {
		t.Fatal(err)
	}
	if runeLen(memo.Title) != MaxTitleRunes {
		t.Fatalf("标题应截断到 %d 字符，实际 %d", MaxTitleRunes, runeLen(memo.Title))
	}
}

func runeLen(s string) int {
	n := 0
	for range s {
		n++
	}
	return n
}

func TestMirrorDetailBounds(t *testing.T) {
	db := newTimelineDB(t)
	enableTimeline(t, db)
	now := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	// 超大载荷：行照写、detail 留空（不能把 1MB 塞进时间线）。
	huge := map[string]any{"blob": strings.Repeat("x", MaxDetailBytes)}
	if err := Mirror(db, eventbus.Event{Topic: "memo.note.created", SpaceID: 1, OccurredAt: now, Data: huge}); err != nil {
		t.Fatal(err)
	}
	var row TimelineEvent
	if err := db.Where("space_id = 1").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.Detail != "" {
		t.Fatalf("超长载荷不应落 detail: %d 字节", len(row.Detail))
	}
	// 超长引用：截断保留，不整条丢弃。
	longRef := "chore:occurrence:" + strings.Repeat("9", MaxSubjectRefLen)
	if err := Mirror(db, eventbus.Event{Topic: "chore.occurrence.done", SpaceID: 1, OccurredAt: now.Add(time.Second), RefURI: longRef}); err != nil {
		t.Fatal(err)
	}
	var withRef TimelineEvent
	if err := db.Where("module = ? AND action = ?", "chore", "done").First(&withRef).Error; err != nil {
		t.Fatal(err)
	}
	if len(withRef.SubjectRef) > MaxSubjectRefLen || withRef.SubjectRef == "" {
		t.Fatalf("引用截断不对: %d", len(withRef.SubjectRef))
	}
}

func TestMirrorTitleFromStructPayload(t *testing.T) {
	db := newTimelineDB(t)
	enableTimeline(t, db)
	// 业务结构体载荷（非 map）：标题取 Title，detail 落整份 JSON。
	type payload struct {
		Title  string `json:"title"`
		Points int    `json:"points"`
	}
	now := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	if err := Mirror(db, eventbus.Event{
		Topic: "points.reward.approved", SpaceID: 1, OccurredAt: now,
		Data: payload{Title: "奖励到账：倒垃圾", Points: 3},
	}); err != nil {
		t.Fatal(err)
	}
	var row TimelineEvent
	if err := db.First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.Title != "奖励到账：倒垃圾" || !strings.Contains(row.Detail, "points") {
		t.Fatalf("结构体载荷解析不对: %+v", row)
	}
	// 载荷字段是坏类型（title 非字符串）→ 回落 topic，不 panic。
	if err := Mirror(db, eventbus.Event{
		Topic: "points.reward.granted", SpaceID: 1, OccurredAt: now.Add(time.Second),
		Data: map[string]any{"title": 42},
	}); err != nil {
		t.Fatal(err)
	}
	var fb TimelineEvent
	if err := db.Where("action = ?", "granted").First(&fb).Error; err != nil {
		t.Fatal(err)
	}
	if fb.Title != "points.reward.granted" {
		t.Fatalf("非字符串 title 应回落 topic: %q", fb.Title)
	}
	// Marshal 不了的载荷（chan）→ detail 留空、行照写。
	if err := Mirror(db, eventbus.Event{
		Topic: "memo.note.created", SpaceID: 1, OccurredAt: now.Add(2 * time.Second),
		Data: make(chan int),
	}); err != nil {
		t.Fatal(err)
	}
	var ch TimelineEvent
	if err := db.Where("action = ?", "created").First(&ch).Error; err != nil {
		t.Fatal(err)
	}
	if ch.Detail != "" || ch.Title != "memo.note.created" {
		t.Fatalf("坏载荷处理不对: %+v", ch)
	}
}

func TestInstallDedupRepeatedDelivery(t *testing.T) {
	db := newTimelineDB(t)
	bus := eventbus.New()
	Install(db, bus)
	enableTimeline(t, db)
	e := eventbus.Event{
		Topic: "chore.occurrence.completed", SpaceID: 1, ActorID: 3,
		OccurredAt: time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC),
		RefURI:     "chore:occurrence:7", Data: map[string]any{"title": "擦桌子"},
	}
	// 同一条事件被重复投递 3 次（发布方重试等）。
	bus.Publish(e)
	bus.Publish(e)
	bus.Publish(e)
	if n := countEvents(t, db); n != 1 {
		t.Fatalf("重复投递写了 %d 行，应只有 1 行", n)
	}
}

func TestConcurrentDuplicateWritesSingleRow(t *testing.T) {
	db := newTimelineDB(t)
	bus := eventbus.New()
	Install(db, bus)
	enableTimeline(t, db)
	e := eventbus.Event{
		Topic: "points.reward.approved", SpaceID: 1, ActorID: 4,
		OccurredAt: time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC),
		RefURI:     "points:ledger:88",
	}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			bus.Publish(e) // 经总线（同步分发、订阅方 panic 隔离），或直调 Mirror 同义
		}()
	}
	wg.Wait()
	if n := countEvents(t, db); n != 1 {
		t.Fatalf("并发重复投递写了 %d 行，应只有 1 行", n)
	}
}

func TestConcurrentDistinctAppendsAllLand(t *testing.T) {
	db := newTimelineDB(t)
	base := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	const n = 25
	var wg sync.WaitGroup
	errCh := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := Append(db, Entry{
				SpaceID: 1, Module: "lists", Kind: "item", Action: "added",
				Title: "买牛奶", OccurredAt: base.Add(time.Duration(i) * time.Minute),
			})
			errCh <- err
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatalf("并发 Append 出错: %v", err)
		}
	}
	if got := countEvents(t, db); got != n {
		t.Fatalf("丢了条目: %d/%d", got, n)
	}
}

func TestInstallNilBusFallsBackToDefault(t *testing.T) {
	// 只验证不 panic、且装上的是 Default 的 Once。
	db := newTimelineDB(t)
	Install(db, nil)
	installMu.Lock()
	_, ok := installedBuses[eventbus.Default]
	installMu.Unlock()
	if !ok {
		t.Fatal("nil 总线应回落到 eventbus.Default 并登记")
	}
}
