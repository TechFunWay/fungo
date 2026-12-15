package scheduler

import (
	"sync/atomic"
	"testing"
	"time"
)

// 同名任务只保留第一次登记：双入口下 Mount 会执行两次，任务不能跟着跑两遍。
func TestRegisterDeduplicatesByName(t *testing.T) {
	mu.Lock()
	registered = nil
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		registered = nil
		mu.Unlock()
	})

	Register(Job{Name: "dup", Interval: time.Hour, Run: func() {}})
	Register(Job{Name: "dup", Interval: time.Hour, Run: func() {}})
	Register(Job{Name: "other", Interval: time.Hour, Run: func() {}})

	if got := len(All()); got != 2 {
		t.Fatalf("同名任务应去重，实际登记 %d 个", got)
	}
}

func TestStopIsIdempotent(t *testing.T) {
	s := &Scheduler{stop: make(chan struct{})}
	s.Stop()
	s.Stop()
}

// Stop 必须等正在执行的 job 结束再返回：服务器关停后续要关库，
// 任务还在写库时提前返回会造成用已关闭的连接/半截写入。
func TestStopWaitsForRunningJob(t *testing.T) {
	mu.Lock()
	saved := registered
	registered = nil
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		registered = saved
		mu.Unlock()
	})

	started := make(chan struct{})
	release := make(chan struct{})
	Register(Job{
		Name: "slow", Interval: time.Hour, RunAtStart: true,
		Run: func() {
			close(started)
			<-release
		},
	})

	s := Start()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("job did not start")
	}
	stopped := make(chan struct{})
	go func() {
		s.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
		t.Fatal("Stop 在任务仍在执行时提前返回了")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("任务结束后 Stop 未返回")
	}
}

func TestRunAtStartAndStop(t *testing.T) {
	registered = nil // isolate from other registrations
	var runs int32
	Register(Job{
		Name:       "test",
		Interval:   10 * time.Millisecond,
		RunAtStart: true,
		Run:        func() { atomic.AddInt32(&runs, 1) },
	})

	s := Start()
	time.Sleep(35 * time.Millisecond)
	s.Stop()

	if atomic.LoadInt32(&runs) < 2 {
		t.Fatalf("expected job to run at least twice (start + ticks), got %d", runs)
	}
}

func TestUntilNextWithinDay(t *testing.T) {
	d := untilNext("23:59")
	if d <= 0 || d > 24*time.Hour {
		t.Fatalf("untilNext returned out-of-range duration: %v", d)
	}
	if d := untilNext("bogus"); d != time.Hour {
		t.Fatalf("invalid time should fall back to 1h, got %v", d)
	}
}
