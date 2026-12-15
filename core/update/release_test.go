package update

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TechFunWay/fungo/core/version"
)

func TestPickFPKAsset(t *testing.T) {
	assets := []Asset{
		{Name: "techfunway-testapp_v2.0.0_linux_amd64.tar.gz", URL: "http://x/1", Size: 1},
		{Name: "techfunway-testapp-v2.0.0-fnos-amd64.fpk", URL: "http://x/2", Size: 2},
		{Name: "techfunway-testapp_v2.0.0_x86.fpk", URL: "http://x/3", Size: 3},
		{Name: "techfunway-testapp_v2.0.0_arm64.fpk", URL: "http://x/4", Size: 4},
		{Name: "techfunway-testapp-v2.0.0-multiarch.oci.tar", URL: "http://x/5", Size: 5},
	}
	switch runtime.GOARCH {
	case "amd64":
		a, err := PickFPKAsset(assets)
		if err != nil {
			t.Fatal(err)
		}
		// x86 命名优先于旧式 amd64 命名
		if a.Name != "techfunway-testapp_v2.0.0_x86.fpk" {
			t.Fatalf("amd64 应选 x86 命名的 fpk，选了 %s", a.Name)
		}
	case "arm64":
		a, err := PickFPKAsset(assets)
		if err != nil {
			t.Fatal(err)
		}
		if a.Name != "techfunway-testapp_v2.0.0_arm64.fpk" {
			t.Fatalf("arm64 应选 arm64 fpk，选了 %s", a.Name)
		}
	}
	if _, err := PickFPKAsset([]Asset{{Name: "only.tar.gz", URL: "http://x", Size: 1}}); err == nil {
		t.Fatal("没有 fpk 附件应报错")
	}
}

func TestRepoName(t *testing.T) {
	orig := version.AppName
	defer func() { version.AppName = orig }()

	t.Setenv("UPDATE_REPO", "")
	version.AppName = "techfunway-smallgo"
	if RepoName() != "smallgo" {
		t.Fatalf("RepoName() = %q", RepoName())
	}
	version.AppName = "techfunway.bookmarks"
	if RepoName() != "bookmarks" {
		t.Fatalf("点号包名应剥成 bookmarks，得到 %q", RepoName())
	}
	t.Setenv("UPDATE_REPO", "custom-repo")
	if RepoName() != "custom-repo" {
		t.Fatalf("UPDATE_REPO 应生效，得到 %q", RepoName())
	}
}

func TestChannelOrder(t *testing.T) {
	if got := channelOrder(nil); len(got) != 2 || got[0] != "gitee" || got[1] != "github" {
		t.Fatalf("默认渠道顺序 = %v", got)
	}
	lookup := func(string) (string, error) { return "github", nil }
	if got := channelOrder(lookup); len(got) != 1 || got[0] != "github" {
		t.Fatalf("github 单选 = %v", got)
	}
}

func TestFetchLatestCustomSourceAndCache(t *testing.T) {
	InvalidateFetchCache()
	var calls int
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tag_name": "v2.0.0",
			"name":     "测试 v2.0.0",
			"body":     "更新说明",
			"assets": []map[string]any{
				{"name": "app_v2.0.0_x86.fpk", "size": 10, "browser_download_url": srvURL + "/app.fpk"},
			},
		})
	}))
	defer srv.Close()
	srvURL = srv.URL
	t.Setenv("UPDATE_SOURCES", srv.URL+", ,http://invalid.invalid")

	rel, err := FetchLatest(func(string) (string, error) { return "", os.ErrNotExist }, true)
	if err != nil {
		t.Fatal(err)
	}
	if rel.Tag != "v2.0.0" || rel.Source != "custom" || len(rel.Assets) != 1 {
		t.Fatalf("release = %+v", rel)
	}
	// 缓存生效：第二次不再外呼
	if _, err = FetchLatest(nil, false); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("缓存未生效，上游被调了 %d 次", calls)
	}
}

func TestReleasePageURL(t *testing.T) {
	orig := version.AppName
	defer func() { version.AppName = orig }()
	t.Setenv("UPDATE_REPO", "")
	version.AppName = "techfunway-smallgo"

	cases := []struct {
		source string
		tag    string
		want   string
	}{
		{"gitee", "v1.2.3", "https://gitee.com/TechFunWay/smallgo/releases/tag/v1.2.3"},
		{"github", "v1.2.3", "https://github.com/TechFunWay/smallgo/releases/tag/v1.2.3"},
	}
	for _, c := range cases {
		rel := &Release{Tag: c.tag, Source: c.source}
		if got := rel.PageURL(); got != c.want {
			t.Fatalf("PageURL(%s) = %q, want %q", c.source, got, c.want)
		}
	}

	// 自定义渠道没有固定发行版页面，退化到第一个附件地址；无附件时返回空串
	custom := &Release{Tag: "v1.0.0", Source: "custom", Assets: []Asset{{Name: "a.fpk", URL: "https://example.com/a.fpk"}}}
	if got := custom.PageURL(); got != "https://example.com/a.fpk" {
		t.Fatalf("自定义渠道 PageURL() = %q", got)
	}
	if got := (&Release{Source: "custom"}).PageURL(); got != "" {
		t.Fatalf("无附件 PageURL() = %q, want 空串", got)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestBuiltInChannelsUseConfiguredReleaseRepo(t *testing.T) {
	origIdent, origAppName, origClient := version.Ident, version.AppName, checkClient
	t.Cleanup(func() {
		version.Ident, version.AppName, checkClient = origIdent, origAppName, origClient
	})
	t.Setenv("UPDATE_REPO", "")
	version.Ident = version.Identity{Name: "techfunway-widgets", UpdateRepo: "acme/widgets"}
	version.AppName = "techfunway-widgets"

	cases := []struct {
		source   string
		wantAPI  string
		wantPage string
	}{
		{
			source:   "gitee",
			wantAPI:  "https://gitee.com/api/v5/repos/acme/widgets/releases/latest",
			wantPage: "https://gitee.com/acme/widgets/releases/tag/v1.2.3",
		},
		{
			source:   "github",
			wantAPI:  "https://api.github.com/repos/acme/widgets/releases/latest",
			wantPage: "https://github.com/acme/widgets/releases/tag/v1.2.3",
		},
	}
	for _, tc := range cases {
		t.Run(tc.source, func(t *testing.T) {
			var gotAPI string
			checkClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				gotAPI = req.URL.String()
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(`{"tag_name":"v1.2.3"}`)),
				}, nil
			})}

			rel, err := fetchChannelByName(tc.source)
			if err != nil {
				t.Fatal(err)
			}
			if gotAPI != tc.wantAPI {
				t.Fatalf("发行版 API = %q, want %q", gotAPI, tc.wantAPI)
			}
			if got := rel.PageURL(); got != tc.wantPage {
				t.Fatalf("发行版页面 = %q, want %q", got, tc.wantPage)
			}
		})
	}
}

func TestBuiltInChannelsRejectPlaceholderIdentity(t *testing.T) {
	origIdent, origAppName, origClient := version.Ident, version.AppName, checkClient
	t.Cleanup(func() {
		version.Ident, version.AppName, checkClient = origIdent, origAppName, origClient
	})
	t.Setenv("UPDATE_REPO", "")
	version.Ident = version.Identity{Name: "fungo-app", DisplayName: "示例"}
	version.AppName = "fungo-app"
	var calls atomic.Int32
	checkClient = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return nil, errors.New("不应外呼")
	})}
	if _, err := fetchChannelByName("github"); err == nil {
		t.Fatal("占位身份不应请求内置发行版渠道")
	}
	if calls.Load() != 0 {
		t.Fatalf("占位身份外呼次数 = %d, want 0", calls.Load())
	}
	if got := (&Release{Source: "github", Tag: "v1.0.0"}).PageURL(); got != "" {
		t.Fatalf("占位身份发行版页面 = %q, want 空串", got)
	}

	// 旧应用可只用 ldflags 覆盖 AppName，不必补 Configure 也能保持原仓库推导。
	version.AppName = "techfunway-legacy"
	if got := releaseRepo(); got != "TechFunWay/legacy" {
		t.Fatalf("ldflags 旧身份发版仓库 = %q", got)
	}
}

func TestFetchLatestAllChannelsFail(t *testing.T) {
	InvalidateFetchCache()
	t.Setenv("UPDATE_SOURCES", "http://invalid.invalid")
	lookup := func(string) (string, error) { return "github", nil }
	if _, err := FetchLatest(lookup, true); err == nil {
		t.Fatal("全部渠道失败应返回错误")
	}
}

// 失败结果要有短时缓存，且渠道请求期间不能持有 fetchMu（否则并发请求与缓存操作都会被
// 最长 8 秒×渠道数的网络等待串行阻塞）。
func TestFetchLatestCachesFailureAndDoesNotHoldLockDuringNetwork(t *testing.T) {
	origIdent, origApp := version.Ident, version.AppName
	t.Cleanup(func() { version.Ident, version.AppName = origIdent, origApp })
	version.Ident = version.Identity{}
	version.AppName = "fungo-app"
	t.Setenv("UPDATE_REPO", "")
	t.Setenv("UPDATE_CHECK_URL", "")
	t.Setenv("UPDATE_SOURCES", "")
	InvalidateFetchCache()
	t.Cleanup(InvalidateFetchCache)

	started := make(chan struct{}, 1)
	release := make(chan struct{})
	calls := atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	t.Setenv("UPDATE_SOURCES", srv.URL)
	lookup := func(string) (string, error) { return "gitee", nil }

	result := make(chan error, 1)
	go func() {
		_, err := FetchLatest(lookup, true)
		result <- err
	}()
	<-started
	// 网络请求进行中时获取缓存锁必须立即返回；旧实现会在 fetchMu 上阻塞。
	lockReleased := make(chan struct{})
	go func() {
		InvalidateFetchCache()
		close(lockReleased)
	}()
	select {
	case <-lockReleased:
	case <-time.After(2 * time.Second):
		t.Fatal("FetchLatest 在等待网络时仍持有 fetchMu")
	}
	close(release)
	if err := <-result; err == nil {
		t.Fatal("渠道失败应返回错误")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("上游调用次数 = %d, want 1", got)
	}

	// 失败结果已缓存：紧接着的非 force 调用不再外呼。
	if _, err := FetchLatest(lookup, false); err == nil {
		t.Fatal("缓存失败结果应继续返回错误")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("失败缓存未生效：上游调用次数 = %d, want 1", got)
	}
	// force 绕过失败缓存重新外呼；此时服务器立刻返回 500。
	if _, err := FetchLatest(lookup, true); err == nil {
		t.Fatal("force 重试应返回错误")
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("force 应重新外呼：上游调用次数 = %d, want 2", got)
	}
}

// /api/version/check 使用的 Check 逻辑必须尊重 update_channel 固定单一渠道。
func TestCheckWithLookupHonorsUpdateChannel(t *testing.T) {
	origIdent, origApp, origClient := version.Ident, version.AppName, checkClient
	t.Cleanup(func() { version.Ident, version.AppName, checkClient = origIdent, origApp, origClient })
	t.Setenv("UPDATE_REPO", "")
	t.Setenv("UPDATE_CHECK_URL", "")
	t.Setenv("UPDATE_SOURCES", "")
	version.Ident = version.Identity{Name: "techfunway-widgets", UpdateRepo: "acme/widgets"}
	version.AppName = "techfunway-widgets"

	var gotURL string
	checkClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		gotURL = req.URL.String()
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{"tag_name":"v2.0.0"}`)),
		}, nil
	})}
	InvalidateFetchCache()
	t.Cleanup(InvalidateFetchCache)
	lookup := func(key string) (string, error) {
		if key == "update_channel" {
			return "github", nil
		}
		return "", os.ErrNotExist
	}
	info := CheckWithLookup("v1.0.0", lookup)
	if !info.HasUpdate || info.Latest != "v2.0.0" {
		t.Fatalf("CheckWithLookup = %+v", info)
	}
	if !strings.HasPrefix(gotURL, "https://api.github.com/repos/acme/widgets/releases/latest") {
		t.Fatalf("update_channel=github 应只请求 github，实际 %q", gotURL)
	}
	if strings.Contains(gotURL, "gitee.com") {
		t.Fatalf("update_channel=github 不应请求 gitee: %q", gotURL)
	}
}
