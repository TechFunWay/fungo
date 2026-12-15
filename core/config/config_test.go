package config

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFileWithIndex(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html>x</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// 双入口只在「网关形态 + 两套不同前端目录」同时成立时启用，
// 保证存量应用（只有一版前端）继续走旧的单路由行为。
func TestDualEntry(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
		want bool
	}{
		{name: "非飞牛形态", cfg: Config{WebDir: "www", GatewayWebDir: "ui"}, want: false},
		{name: "未给网关前端", cfg: Config{FnOSApp: true, WebDir: "www"}, want: false},
		{name: "两套前端同目录", cfg: Config{FnOSApp: true, WebDir: "ui", GatewayWebDir: "ui"}, want: false},
		{name: "路径写法不同但同义", cfg: Config{FnOSApp: true, WebDir: "./ui", GatewayWebDir: "ui/"}, want: false},
		{name: "双入口", cfg: Config{FnOSApp: true, WebDir: "www", GatewayWebDir: "ui"}, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.DualEntry(); got != tc.want {
				t.Fatalf("DualEntry() = %v, want %v", got, tc.want)
			}
		})
	}
}

// 显式指定的前端目录缺入口页时退回兄弟目录：飞牛包只带 ui/ 或只带 www/ 都能起。
func TestResolveWebDirSiblingFallback(t *testing.T) {
	root := t.TempDir()
	original, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(original) })

	writeFileWithIndex(t, filepath.Join(root, "ui"))
	if got := resolveWebDir(filepath.Join(root, "www"), true); got != filepath.Join(root, "ui") {
		t.Fatalf("缺 index.html 的 www 应退回 ui，实际 %q", got)
	}
	if got := resolveWebDir(filepath.Join(root, "ui"), true); got != filepath.Join(root, "ui") {
		t.Fatalf("命中入口页时不得改动目录，实际 %q", got)
	}
}

// 没显式指定时按 "." → www → ui → static/dist 探测，四种部署布局都能起来。
func TestResolveWebDirProbesLayouts(t *testing.T) {
	original, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(original) })

	for _, layout := range []string{".", "www", "ui", "static/dist"} {
		t.Run(layout, func(t *testing.T) {
			root := t.TempDir()
			writeFileWithIndex(t, filepath.Join(root, layout))
			if err := os.Chdir(root); err != nil {
				t.Fatal(err)
			}
			if got := filepath.Clean(resolveWebDir("./", false)); got != filepath.Clean(layout) {
				t.Fatalf("探测结果 = %q, want %q", got, layout)
			}
		})
	}
}

func TestApplyIntEnvReportsInvalidValue(t *testing.T) {
	t.Setenv("FUNGO_TEST_INT", "80o0")
	target := 7
	var errs []string
	applyIntEnv("FUNGO_TEST_INT", &target, &errs)
	if target != 7 {
		t.Fatalf("非法值不应覆盖默认/flag 值: %d", target)
	}
	if len(errs) != 1 || !strings.Contains(errs[0], "FUNGO_TEST_INT") {
		t.Fatalf("非法环境变量应记录错误: %v", errs)
	}
	t.Setenv("FUNGO_TEST_INT", "9090")
	applyIntEnv("FUNGO_TEST_INT", &target, &errs)
	if target != 9090 || len(errs) != 1 {
		t.Fatalf("合法值应生效且不新增错误: target=%d errs=%v", target, errs)
	}
}

func TestEnsureDataDirsReturnsError(t *testing.T) {
	root := t.TempDir()
	c := Config{DataDir: filepath.Join(root, "data")}
	c.UploadDir = filepath.Join(c.DataDir, "uploads")
	if err := ensureDataDirs(c); err != nil {
		t.Fatalf("正常目录应创建成功: %v", err)
	}
	blocker := filepath.Join(root, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	bad := Config{DataDir: filepath.Join(blocker, "data")}
	bad.UploadDir = filepath.Join(bad.DataDir, "uploads")
	err := ensureDataDirs(bad)
	if err == nil || !strings.Contains(err.Error(), "创建目录") {
		t.Fatalf("目录创建失败应返回错误: %v", err)
	}
}

func TestPrintHelpListsDatabaseAndUploadFlags(t *testing.T) {
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	PrintHelp()
	_ = w.Close()
	os.Stdout = old
	data, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil {
		t.Fatal(err)
	}
	help := string(data)
	for _, want := range []string{
		"-db-driver", "-db-dsn", "-upload-profile", "-upload-max-mb", "-upload-dir",
		"DB_DRIVER", "DB_DSN", "UPLOAD_PROFILE", "UPLOAD_MAX_MB",
	} {
		if !strings.Contains(help, want) {
			t.Fatalf("帮助文案缺少 %q", want)
		}
	}
}
