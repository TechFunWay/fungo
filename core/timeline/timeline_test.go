package timeline

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestEnabledFallsBackToClosed(t *testing.T) {
	// nil 库与「配置没落库」都关（默认值 false），且不许 panic。
	if Enabled(nil) {
		t.Fatal("nil 库应当视为关闭")
	}
	db := newTimelineDBWithoutConfigs(t)
	if Enabled(db) {
		t.Fatal("配置未落库时应当回落注册默认值 false")
	}
	enableTimeline(t, db)
	if !Enabled(db) {
		t.Fatal("配置开启后应当是 true")
	}
}

func TestAppendWritesNormalizedRow(t *testing.T) {
	db := newTimelineDB(t)
	// 东八区入参，落库必须收敛成 UTC。
	occurred := time.Date(2026, 12, 11, 15, 30, 0, 123456789, time.FixedZone("CST", 8*3600))
	row, err := Append(db, Entry{
		SpaceID: 1, Module: "chore", Kind: "occurrence", Action: "completed",
		ActorUserID: 7, SubjectRef: "chore:occurrence:42",
		Title: "  倒垃圾完成  ", Detail: `{"points":2}`,
		OccurredAt: occurred,
	})
	if err != nil {
		t.Fatalf("Append: %v", err)
	}
	if row.ID == 0 || row.DedupKey == "" || len(row.DedupKey) != 64 {
		t.Fatalf("行未规范化: id=%d dedup=%q", row.ID, row.DedupKey)
	}
	if row.Title != "倒垃圾完成" {
		t.Fatalf("标题未去首尾空白: %q", row.Title)
	}
	if want := occurred.UTC(); !row.OccurredAt.Equal(want) {
		t.Fatalf("发生时间应收敛为 UTC: got %v want %v", row.OccurredAt, want)
	}
	if row.CreatedAt.IsZero() {
		t.Fatal("created_at 未回填")
	}
	var back TimelineEvent
	if err := db.First(&back, row.ID).Error; err != nil {
		t.Fatalf("回读: %v", err)
	}
	if !back.OccurredAt.UTC().Equal(occurred.UTC()) {
		t.Fatalf("库内时间漂移: %v", back.OccurredAt)
	}
	if back.Detail != `{"points":2}` {
		t.Fatalf("detail 原样存储失败: %q", back.Detail)
	}
}

func TestAppendDefaultsOccurredAndOptionalFields(t *testing.T) {
	db := newTimelineDB(t)
	before := time.Now().Add(-time.Second)
	row, err := Append(db, Entry{SpaceID: 1, Module: "memo", Title: "留一条备忘"})
	if err != nil {
		t.Fatalf("Append: %v", err)
	}
	if row.OccurredAt.Before(before) || row.OccurredAt.After(time.Now().UTC().Add(time.Minute)) {
		t.Fatalf("零值 occurred_at 没落到当前时间: %v", row.OccurredAt)
	}
	if row.Kind != "" || row.Action != "" || row.SubjectRef != "" || row.Detail != "" {
		t.Fatalf("可选字段应为空: %+v", row)
	}
}

func TestAppendValidation(t *testing.T) {
	db := newTimelineDB(t)
	base := func() Entry {
		return Entry{SpaceID: 1, Module: "chore", Kind: "occurrence", Action: "completed", Title: "ok"}
	}
	cases := []struct {
		name  string
		mut   func(*Entry)
		wantS string
	}{
		{"缺空间", func(e *Entry) { e.SpaceID = 0 }, "space_id"},
		{"模块非法", func(e *Entry) { e.Module = "Chore" }, "module"},
		{"模块空", func(e *Entry) { e.Module = "" }, "module"},
		{"kind非法", func(e *Entry) { e.Kind = "bad-kind" }, "kind"},
		{"action非法", func(e *Entry) { e.Action = "a.b" }, "action"},
		{"标题空", func(e *Entry) { e.Title = "   " }, "标题"},
		{"标题超长", func(e *Entry) { e.Title = strings.Repeat("字", MaxTitleRunes+1) }, "超过"},
		{"subject_ref两段", func(e *Entry) { e.SubjectRef = "chore:occurrence" }, "模块:实体:ID"},
		{"subject_ref空段", func(e *Entry) { e.SubjectRef = "chore::42" }, "段不能为空"},
		{"subject_ref超长", func(e *Entry) { e.SubjectRef = "chore:occurrence:" + strings.Repeat("9", MaxSubjectRefLen) }, "超过"},
		{"detail非JSON", func(e *Entry) { e.Detail = "{not json" }, "合法 JSON"},
		{"detail超长", func(e *Entry) { e.Detail = "\"" + strings.Repeat("x", MaxDetailBytes+1) + "\"" }, "超过"},
		{"去重键超长", func(e *Entry) { e.DedupKey = strings.Repeat("k", MaxDedupKeyLen+1) }, "去重键"},
	}
	for _, tc := range cases {
		e := base()
		tc.mut(&e)
		row, err := Append(db, e)
		if !errors.Is(err, ErrEntryInvalid) {
			t.Fatalf("%s: 应返回 ErrEntryInvalid，实际 %v", tc.name, err)
		}
		if !strings.Contains(err.Error(), tc.wantS) {
			t.Fatalf("%s: 报错文案应含 %q，实际 %v", tc.name, tc.wantS, err)
		}
		if row != nil {
			t.Fatalf("%s: 校验失败不应返回行", tc.name)
		}
	}
	if countEvents(t, db) != 0 {
		t.Fatal("校验失败不该碰数据库")
	}
	// db 为 nil 也是输入不合法。
	if _, err := Append(nil, base()); !errors.Is(err, ErrEntryInvalid) {
		t.Fatalf("nil db 应报 ErrEntryInvalid: %v", err)
	}
}

func TestAppendTitleAtLimitOK(t *testing.T) {
	db := newTimelineDB(t)
	if _, err := Append(db, Entry{SpaceID: 1, Module: "memo", Title: strings.Repeat("字", MaxTitleRunes)}); err != nil {
		t.Fatalf("恰好 %d 字符应通过: %v", MaxTitleRunes, err)
	}
}

func TestAppendIdempotentOnDedupKey(t *testing.T) {
	db := newTimelineDB(t)
	occurred := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	e := Entry{
		SpaceID: 1, Module: "points", Action: "approved", Title: "积分到账",
		DedupKey: "outbox-42", OccurredAt: occurred,
	}
	first, err := Append(db, e)
	if err != nil {
		t.Fatalf("首次写入: %v", err)
	}
	second, err := Append(db, e)
	if err != nil {
		t.Fatalf("重复写入不应报错: %v", err)
	}
	if second.ID != first.ID {
		t.Fatalf("重复投递应返回已有行: %d vs %d", second.ID, first.ID)
	}
	if n := countEvents(t, db); n != 1 {
		t.Fatalf("同 (space_id, dedup_key) 写了 %d 行", n)
	}
	// 别的空间同键不算重复。
	cross := e
	cross.SpaceID = 2
	if _, err := Append(db, cross); err != nil {
		t.Fatalf("跨空间同键应可写: %v", err)
	}
	if n := countEvents(t, db); n != 2 {
		t.Fatalf("跨空间写入结果不对: %d", n)
	}
}

func TestAppendAutoDedupIdenticalRow(t *testing.T) {
	db := newTimelineDB(t)
	occurred := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)
	e := Entry{SpaceID: 1, Module: "chore", Kind: "occurrence", Action: "done", Title: "拖地", OccurredAt: occurred}
	if _, err := Append(db, e); err != nil {
		t.Fatal(err)
	}
	if _, err := Append(db, e); err != nil {
		t.Fatal(err)
	}
	// 时间挪一纳秒就是另一件事，自动键必须区分开。
	shifted := e
	shifted.OccurredAt = occurred.Add(time.Nanosecond)
	if _, err := Append(db, shifted); err != nil {
		t.Fatal(err)
	}
	if n := countEvents(t, db); n != 2 {
		t.Fatalf("同内容同刻应合成 1 行 + 挪 1ns 的另 1 行 = 2 行，实际 %d", n)
	}
}

func TestCheckSubjectRefBoundary(t *testing.T) {
	if err := checkSubjectRef(""); err != nil {
		t.Fatalf("空串应合法: %v", err)
	}
	if err := checkSubjectRef("chore:occurrence:42"); err != nil {
		t.Fatalf("标准形态应合法: %v", err)
	}
}
