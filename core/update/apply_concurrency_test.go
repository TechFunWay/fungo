package update

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TechFunWay/appforge/core/version"
)

func TestApplyConcurrentCallReturnsWithoutQueuing(t *testing.T) {
	origVersion, origAppName := version.Version, version.AppName
	origExePathFn, origDB := exePathFn, dbRef
	t.Cleanup(func() {
		version.Version, version.AppName = origVersion, origAppName
		exePathFn, dbRef = origExePathFn, origDB
		InvalidateFetchCache()
	})
	version.Version, version.AppName = "1.0.0", "techfunway-testapp"
	dbRef = nil
	resetProgress()

	archToken := "x86"
	if runtime.GOARCH == "arm64" {
		archToken = "arm64"
	}
	assetName := "techfunway-testapp_v2.0.0_" + archToken + ".fpk"
	fpkPath := filepath.Join(t.TempDir(), assetName)
	buildTestFPK(t, fpkPath, "techfunway-testapp", "2.0.0", archToken, "smallgo-test", "new-exe",
		map[string]string{"ui/index.html": "new-ui"})

	var releaseCalls, downloadCalls, stageCalls atomic.Int32
	downloadStarted := make(chan struct{})
	releaseDownload := make(chan struct{})
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/", "/latest":
			releaseCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v2.0.0",
				"assets": []map[string]any{
					{"name": assetName, "browser_download_url": srvURL + "/fpk"},
				},
			})
		case "/fpk":
			if downloadCalls.Add(1) == 1 {
				close(downloadStarted)
				<-releaseDownload
			}
			data, _ := os.ReadFile(fpkPath)
			_, _ = w.Write(data)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL
	t.Setenv("UPDATE_SOURCES", srv.URL)
	InvalidateFetchCache()

	exePathFn = func() (string, error) {
		stageCalls.Add(1)
		return "", errors.New("stop at stage")
	}
	lookup := func(string) (string, error) { return "", os.ErrNotExist }
	firstResult := make(chan error, 1)
	go func() { firstResult <- Apply(lookup, t.TempDir(), false) }()

	select {
	case <-downloadStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("首个 Apply 未进入下载")
	}
	secondResult := make(chan error, 1)
	go func() { secondResult <- Apply(lookup, t.TempDir(), false) }()

	var secondErr error
	secondReturnedEarly := false
	select {
	case secondErr = <-secondResult:
		secondReturnedEarly = true
	case <-time.After(200 * time.Millisecond):
	}

	// 无论断言结果如何都先解除下载并收齐 goroutine，避免旧实现阻塞后泄漏。
	close(releaseDownload)
	select {
	case err := <-firstResult:
		if err == nil {
			t.Error("首个 Apply 应在测试设置的换装边界停止")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("首个 Apply 未结束")
	}
	if !secondReturnedEarly {
		select {
		case secondErr = <-secondResult:
		case <-time.After(5 * time.Second):
			t.Fatal("第二个 Apply 未结束")
		}
	}

	if !secondReturnedEarly {
		t.Error("下载期间第二个 Apply 阻塞，而不是立即返回")
	}
	if !errors.Is(secondErr, ErrInProgress) {
		t.Errorf("第二个 Apply error = %v, want ErrInProgress", secondErr)
	}
	if got := releaseCalls.Load(); got != 1 {
		t.Errorf("发行版查询次数 = %d, want 1（第二调用不得排队重跑）", got)
	}
	if got := downloadCalls.Load(); got != 1 {
		t.Errorf("下载次数 = %d, want 1（第二调用不得排队重跑）", got)
	}
	if got := stageCalls.Load(); got != 1 {
		t.Errorf("换装入口次数 = %d, want 1", got)
	}
}
