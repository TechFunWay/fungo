// Package scheduler is a tiny registry for background jobs, mirroring the apps
// registry. An app registers a periodic job once and the framework runs it for
// the process lifetime, recovering from panics so one bad job can't crash the
// server.
//
//	func init() {
//	    scheduler.Register(scheduler.Job{
//	        Name:     "cleanup",
//	        Interval: time.Hour,
//	        Run:      func() { /* ... */ },
//	    })
//	    // or a fixed daily time:
//	    scheduler.Register(scheduler.Job{Name: "digest", Daily: "08:00", Run: sendDigest})
//	}
package scheduler

import (
	"sync"
	"time"

	"github.com/TechFunWay/fungo/core/logger"
)

type Job struct {
	Name string
	// Interval runs Run every Interval. Takes precedence over Daily.
	Interval time.Duration
	// Daily runs Run once per day at this local "15:04" time (used when
	// Interval is 0).
	Daily string
	// RunAtStart runs Run once immediately when the scheduler starts.
	RunAtStart bool
	Run        func()
}

var (
	mu         sync.Mutex
	registered []Job
)

// Register adds a job. Call from init() before the server starts.
//
// 同名任务只保留第一次登记：双入口会建两套路由、可插拔件的 Mount 会执行
// 两次，若任务按次追加，清理/重试任务就会在进程里跑两遍。
func Register(j Job) {
	mu.Lock()
	defer mu.Unlock()
	if j.Name != "" {
		for i := range registered {
			if registered[i].Name == j.Name {
				logger.Warn("scheduler: job %q 重复登记，保留首次登记", j.Name)
				return
			}
		}
	}
	registered = append(registered, j)
}

// All returns the registered jobs (useful for tests/introspection).
func All() []Job {
	mu.Lock()
	defer mu.Unlock()
	return append([]Job(nil), registered...)
}

type Scheduler struct {
	stop     chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
}

// Start launches every registered job in its own goroutine.
func Start() *Scheduler {
	s := &Scheduler{stop: make(chan struct{})}
	jobs := All()
	for _, j := range jobs {
		s.wg.Add(1)
		go func(j Job) {
			defer s.wg.Done()
			s.run(j)
		}(j)
	}
	if len(jobs) > 0 {
		logger.Info("scheduler: started %d job(s)", len(jobs))
	}
	return s
}

// Stop signals all jobs to exit and waits for running jobs to finish their
// current iteration (including RunAtStart), so callers can safely shut down
// dependent resources such as the database afterwards. Repeated Stop calls are
// safe, including deferred cleanup plus an explicit call. Do not call Stop from
// inside a job's Run function: it would wait on itself.
func (s *Scheduler) Stop() {
	s.stopOnce.Do(func() {
		close(s.stop)
		s.wg.Wait()
	})
}

func (s *Scheduler) run(j Job) {
	safeRun := func() {
		defer func() {
			if r := recover(); r != nil {
				logger.Error("scheduler: job %q panicked: %v", j.Name, r)
			}
		}()
		j.Run()
	}

	if j.RunAtStart {
		safeRun()
	}

	switch {
	case j.Interval > 0:
		t := time.NewTicker(j.Interval)
		defer t.Stop()
		for {
			select {
			case <-s.stop:
				return
			case <-t.C:
				safeRun()
			}
		}
	case j.Daily != "":
		for {
			timer := time.NewTimer(untilNext(j.Daily))
			select {
			case <-s.stop:
				timer.Stop()
				return
			case <-timer.C:
				safeRun()
			}
		}
	default:
		logger.Warn("scheduler: job %q has no Interval or Daily; not scheduled", j.Name)
	}
}

// untilNext returns the duration from now until the next occurrence of the
// "15:04" local time hhmm. Falls back to one hour on a parse error.
func untilNext(hhmm string) time.Duration {
	now := time.Now()
	t, err := time.ParseInLocation("15:04", hhmm, now.Location())
	if err != nil {
		logger.Warn("scheduler: invalid Daily time %q, retrying in 1h", hhmm)
		return time.Hour
	}
	next := time.Date(now.Year(), now.Month(), now.Day(), t.Hour(), t.Minute(), 0, 0, now.Location())
	if !next.After(now) {
		next = next.Add(24 * time.Hour)
	}
	return next.Sub(now)
}
