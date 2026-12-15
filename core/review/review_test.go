package review

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func newReviewEnv(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&Item{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

func TestSubmitAndApprove(t *testing.T) {
	db := newReviewEnv(t)
	item, err := Submit(db, 7, 1, "rental", "contract", 42, "请审核")
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if item.Status != StatusPending || item.SubmittedBy != 7 {
		t.Fatalf("item = %+v", item)
	}
	if _, err := Submit(db, 7, 1, "rental", "contract", 42, "重复"); err == nil {
		t.Fatal("duplicate pending should be rejected")
	}

	approved, err := Decide(db, 9, item.ID, true, "")
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if approved.Status != StatusApproved || approved.ReviewedBy != 9 || approved.DecidedAt == nil {
		t.Fatalf("approved = %+v", approved)
	}
	if _, err := Decide(db, 9, item.ID, true, ""); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("double decide = %v", err)
	}
	if _, err := Decide(db, 9, item.ID, false, "again"); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("decide approved = %v", err)
	}
}

func TestRejectRequiresReason(t *testing.T) {
	db := newReviewEnv(t)
	item, err := Submit(db, 7, 0, "collect", "response", 1, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Decide(db, 9, item.ID, false, ""); err == nil {
		t.Fatal("reject without reason should fail")
	}
	rejected, err := Decide(db, 9, item.ID, false, "资料不全")
	if err != nil {
		t.Fatalf("reject: %v", err)
	}
	if rejected.Status != StatusRejected || rejected.Reason != "资料不全" {
		t.Fatalf("rejected = %+v", rejected)
	}
}

func TestCancelAndList(t *testing.T) {
	db := newReviewEnv(t)
	item, err := Submit(db, 7, 3, "worklog", "entry", 5, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Cancel(db, 8, item.ID); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("other user cancel = %v", err)
	}
	canceled, err := Cancel(db, 7, item.ID)
	if err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if canceled.Status != StatusCanceled {
		t.Fatalf("canceled = %+v", canceled)
	}
	if _, err := Decide(db, 9, item.ID, true, ""); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("decide canceled = %v", err)
	}

	rows, err := List(db, Filter{Module: "worklog", Status: StatusCanceled})
	if err != nil || len(rows) != 1 {
		t.Fatalf("List = %v, %v", rows, err)
	}
	if rows, _ := List(db, Filter{Module: "rental"}); len(rows) != 0 {
		t.Fatalf("filter mismatch: %v", rows)
	}
}

func TestSubmitValidation(t *testing.T) {
	db := newReviewEnv(t)
	if _, err := Submit(db, 0, 0, "m", "r", 1, ""); err == nil {
		t.Fatal("empty submitter should fail")
	}
	if _, err := Submit(db, 7, 0, "", "r", 1, ""); err == nil {
		t.Fatal("empty module should fail")
	}
	if _, err := Submit(db, 7, 0, "m", "", 1, ""); err == nil {
		t.Fatal("empty resource type should fail")
	}
	if _, err := Submit(db, 7, 0, "m", "r", 0, ""); err == nil {
		t.Fatal("empty resource id should fail")
	}
}

func TestConcurrentSubmitSameResourceOnlyOnePending(t *testing.T) {
	db := newReviewEnv(t)
	const workers = 8
	var successes atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, err := Submit(db, uint(7+i), 1, "rental", "contract", 42, "并发提交"); err == nil {
				successes.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if successes.Load() != 1 {
		t.Fatalf("successful submits = %d, want 1", successes.Load())
	}
	var pending int64
	if err := db.Model(&Item{}).Where("status = ?", StatusPending).Count(&pending).Error; err != nil {
		t.Fatal(err)
	}
	if pending != 1 {
		t.Fatalf("pending rows = %d, want 1", pending)
	}
}

func TestResubmitAfterDecideClearsPendingKey(t *testing.T) {
	db := newReviewEnv(t)
	first, err := Submit(db, 7, 1, "rental", "contract", 42, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Decide(db, 9, first.ID, true, ""); err != nil {
		t.Fatal(err)
	}
	second, err := Submit(db, 7, 1, "rental", "contract", 42, "")
	if err != nil {
		t.Fatalf("resubmit after approve: %v", err)
	}
	if second.Status != StatusPending {
		t.Fatalf("second status = %q", second.Status)
	}
}
