package update

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/TechFunWay/fungo/core/version"
)

// 发行版资产名来自远端 JSON，下载前必须确认是单段文件名。
func TestSafeAssetName(t *testing.T) {
	ok := []string{"techfunway-demo_v1.2.3_x86.fpk", "app.fpk"}
	for _, name := range ok {
		if err := safeAssetName(name); err != nil {
			t.Fatalf("%q 应判合法: %v", name, err)
		}
	}
	bad := []string{"", ".", "..", "../evil.fpk", "dir/evil.fpk", `dir\evil.fpk`, "a\x00.fpk"}
	for _, name := range bad {
		if err := safeAssetName(name); err == nil {
			t.Fatalf("%q 应判非法", name)
		}
	}
}

func TestStageAndSwapRejectsEmptyAppName(t *testing.T) {
	cases := []struct {
		name        string
		packageName string
		currentName string
	}{
		{name: "package name empty", packageName: "", currentName: "techfunway-testapp"},
		{name: "both names empty", packageName: "", currentName: ""},
		{name: "current name empty", packageName: "techfunway-testapp", currentName: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			origAppName, origExePathFn := version.AppName, exePathFn
			t.Cleanup(func() {
				version.AppName, exePathFn = origAppName, origExePathFn
			})
			version.AppName = tc.currentName

			const exeBase = "smallgo-test"
			appDir := setupFakeApp(t, exeBase)
			exePath := filepath.Join(appDir, exeBase)
			exePathFn = func() (string, error) { return exePath, nil }
			fpkPath := filepath.Join(t.TempDir(), "test.fpk")
			buildTestFPK(t, fpkPath, tc.packageName, "2.0.0", "x86", exeBase, "new-exe",
				map[string]string{"ui/index.html": "new-ui"})

			err := stageAndSwap(fpkPath, t.TempDir(), &UpdateRecord{FromVersion: "1.0.0", ToVersion: "2.0.0"})
			if err == nil {
				t.Fatal("空包名或空应用身份必须拒绝换装")
			}
			if got, readErr := os.ReadFile(exePath); readErr != nil || string(got) != "old-exe-"+exeBase {
				t.Fatalf("校验失败不应替换二进制: %v %q", readErr, got)
			}
			if got, readErr := os.ReadFile(filepath.Join(appDir, "ui", "index.html")); readErr != nil || string(got) != "old-ui" {
				t.Fatalf("校验失败不应替换 ui: %v %q", readErr, got)
			}
			if _, statErr := os.Stat(filepath.Join(appDir, ".update-stage")); !os.IsNotExist(statErr) {
				t.Fatalf("校验失败后应清理暂存目录: %v", statErr)
			}
		})
	}
}

func TestVerifySHA256(t *testing.T) {
	const assetName = "app.fpk"
	payload := []byte("test fpk payload")
	digest := sha256.Sum256(payload)
	goodHash := hex.EncodeToString(digest[:])
	wrongHash := strings.Repeat("0", sha256.Size*2)

	cases := []struct {
		name        string
		sums        string
		includeSums bool
		wantErr     bool
	}{
		{name: "no checksum asset keeps skip policy", includeSums: false},
		{name: "correct text entry", sums: goodHash + "  " + assetName, includeSums: true},
		{name: "correct binary entry", sums: goodHash + " *" + assetName, includeSums: true},
		{name: "correct uppercase hash", sums: strings.ToUpper(goodHash) + " *" + assetName, includeSums: true},
		{name: "wrong hash", sums: wrongHash + "  " + assetName, includeSums: true, wantErr: true},
		{name: "target entry missing", sums: goodHash + "  other.fpk", includeSums: true, wantErr: true},
		{name: "target prefix is not exact entry", sums: goodHash + "  " + assetName + ".extra", includeSums: true, wantErr: true},
		{name: "empty checksum file", sums: "", includeSums: true, wantErr: true},
		{name: "malformed target hash", sums: "not-a-sha256  " + assetName, includeSums: true, wantErr: true},
		{name: "short target hash", sums: strings.Repeat("a", 63) + "  " + assetName, includeSums: true, wantErr: true},
		{name: "non hexadecimal target hash", sums: strings.Repeat("g", 64) + "  " + assetName, includeSums: true, wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fpkPath := filepath.Join(t.TempDir(), assetName)
			if err := os.WriteFile(fpkPath, payload, 0o644); err != nil {
				t.Fatal(err)
			}
			rel := &Release{}
			if tc.includeSums {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_, _ = w.Write([]byte(tc.sums))
				}))
				defer srv.Close()
				rel.Assets = []Asset{{Name: "SHA256SUMS", URL: srv.URL}}
			}

			err := verifySHA256(rel, assetName, fpkPath)
			if (err != nil) != tc.wantErr {
				t.Fatalf("verifySHA256() error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestApplyMissingChecksumEntryDoesNotStage(t *testing.T) {
	origVersion, origAppName := version.Version, version.AppName
	origExePathFn, origRestartFn, origDB := exePathFn, restartFn, dbRef
	t.Cleanup(func() {
		version.Version, version.AppName = origVersion, origAppName
		exePathFn, restartFn, dbRef = origExePathFn, origRestartFn, origDB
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

	stageCalled, restartCalled := false, false
	exePathFn = func() (string, error) {
		stageCalled = true
		return "", errors.New("不应进入换装")
	}
	restartFn = func() error {
		restartCalled = true
		return nil
	}

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/", "/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v2.0.0",
				"assets": []map[string]any{
					{"name": assetName, "browser_download_url": srvURL + "/fpk"},
					{"name": "SHA256SUMS", "browser_download_url": srvURL + "/sums"},
				},
			})
		case "/fpk":
			data, _ := os.ReadFile(fpkPath)
			_, _ = w.Write(data)
		case "/sums":
			_, _ = w.Write([]byte(strings.Repeat("0", 64) + "  other.fpk"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL
	t.Setenv("UPDATE_SOURCES", srv.URL)
	InvalidateFetchCache()

	err := Apply(func(string) (string, error) { return "", os.ErrNotExist }, t.TempDir(), false)
	if err == nil || !strings.Contains(err.Error(), assetName) {
		t.Fatalf("缺少目标校验条目应报出资产名，得到 %v", err)
	}
	if stageCalled {
		t.Fatal("SHA256SUMS 缺少目标条目时不得进入 stageAndSwap")
	}
	if restartCalled {
		t.Fatal("校验失败不得重启")
	}
}
