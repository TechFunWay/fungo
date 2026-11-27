package logger

import (
	"testing"
	"time"
)

func TestCurrentRetentionCallbackCanReplaceItself(t *testing.T) {
	SetRetentionFunc(nil)
	result := make(chan int, 1)
	SetRetentionFunc(func() int {
		SetRetentionFunc(func() int { return 45 })
		return 30
	})
	go func() {
		result <- currentRetention(7)
	}()

	var got int
	select {
	case got = <-result:
	case <-time.After(2 * time.Second):
		t.Fatal("currentRetention deadlocked when its callback replaced itself")
	}
	defer SetRetentionFunc(nil)
	if got != 30 {
		t.Errorf("currentRetention = %d, want original callback result 30", got)
	}
	if got := currentRetention(0); got != 45 {
		t.Errorf("replacement retention = %d, want 45", got)
	}
}

func TestClosedLoggerDoesNotReopenFiles(t *testing.T) {
	SetRetentionFunc(nil)
	if err := Init(t.TempDir(), 30, false); err != nil {
		t.Fatalf("init logger: %v", err)
	}
	Info("before close")
	loggerMu.RLock()
	state := l
	loggerMu.RUnlock()
	if state == nil {
		t.Fatal("logger state is nil after Init")
	}
	Close()

	state.mu.Lock()
	defer state.mu.Unlock()
	if !state.closed {
		t.Fatal("logger state is not marked closed")
	}
	if f := state.getFile("INFO"); f != nil {
		_ = f.Close()
		t.Fatal("closed logger reopened a log file")
	}
	if len(state.files) != 0 {
		t.Fatalf("closed logger files = %d, want zero", len(state.files))
	}
}
