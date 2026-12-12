package config

import (
	"os"
	"path/filepath"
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
