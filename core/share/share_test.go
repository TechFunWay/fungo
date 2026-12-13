package share

import (
	"errors"
	"sync"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func newShareEnv(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&Token{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

func TestCreateResolveAndRevoke(t *testing.T) {
	db := newShareEnv(t)
	plain, row, err := Create(db, 7, "collect", 42, "view", CreateOptions{MaxUses: 1})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if plain == "" || row.ID == 0 || row.TokenHash == plain {
		t.Fatalf("token = %q row=%+v", plain, row)
	}
	grant, err := Resolve(db, plain)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if grant.ResourceType != "collect" || grant.ResourceID != 42 || grant.Scope != "view" || grant.UserID != 7 {
		t.Fatalf("grant = %+v", grant)
	}
	if _, err := Resolve(db, plain); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("max uses should reject second resolve, got %v", err)
	}
	if _, err := Resolve(db, "not-a-token"); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("unknown token error = %v", err)
	}

	if err := Revoke(db, 8, row.ID); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("other user revoke = %v", err)
	}
	plain2, row2, err := Create(db, 7, "rental", 9, "view", CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := Revoke(db, 7, row2.ID); err != nil {
		t.Fatalf("owner revoke: %v", err)
	}
	if _, err := Resolve(db, plain2); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("revoked token should be invalid, got %v", err)
	}
}

func TestExpiredToken(t *testing.T) {
	db := newShareEnv(t)
	plain, _, err := Create(db, 7, "collect", 1, "view", CreateOptions{ExpiresIn: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	if _, err := Resolve(db, plain); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expired token error = %v", err)
	}
}

func TestConcurrentResolveCounts(t *testing.T) {
	db := newShareEnv(t)
	plain, _, err := Create(db, 7, "collect", 1, "view", CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := Resolve(db, plain)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent resolve: %v", err)
		}
	}
	var got Token
	if err := db.First(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got.UsedCount != 8 {
		t.Fatalf("used_count = %d, want 8", got.UsedCount)
	}
}

func TestListAndCleanup(t *testing.T) {
	db := newShareEnv(t)
	if _, _, err := Create(db, 7, "collect", 1, "view", CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	rows, err := List(db, 7)
	if err != nil || len(rows) != 1 {
		t.Fatalf("List = %v, %v", rows, err)
	}
	if rows, _ := List(db, 8); len(rows) != 0 {
		t.Fatalf("other user should see none: %v", rows)
	}

	old := time.Now().Add(-40 * 24 * time.Hour)
	if err := db.Model(&Token{}).Where("id = ?", rows[0].ID).Update("expires_at", old).Error; err != nil {
		t.Fatal(err)
	}
	if n := Cleanup(db); n != 1 {
		t.Fatalf("cleanup = %d, want 1", n)
	}
	var count int64
	db.Model(&Token{}).Count(&count)
	if count != 0 {
		t.Fatalf("rows after cleanup = %d", count)
	}
}
