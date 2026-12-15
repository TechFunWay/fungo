package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	must := func(name, content string) {
		full := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	must("appmanifest.json", `{"name":"kitdemo","displayName":"底座試作","version":"0.2.0","desc":"底座验证应用","port":8914}`)
	must("CHANGELOG.md", "# 更新日志\n\n## v0.2.0\n\n- 第二版。\n\n## v0.1.0\n\n- 首版。\n")
	return dir
}

func TestWriteThenCheckRoundTrip(t *testing.T) {
	code, err := run(fixture(t), true)
	if err != nil || code != 0 {
		t.Fatalf("write 应成功: code=%d err=%v", code, err)
	}
}

func TestCheckDetectsDrift(t *testing.T) {
	// 完整流程：write → check 通过 → 篡改 VERSION（模拟手改产物）→ check 必须失败
	// 并指出行，且能靠 write 修复回一致。
	var dir string
	// fixture 每次建新目录，这里手动编排。
	dir = fixture(t)
	if code, err := run(dir, true); err != nil || code != 0 {
		t.Fatalf("write: %d %v", code, err)
	}
	if code, err := run(dir, false); err != nil || code != 0 {
		t.Fatalf("write 之后 check 应通过: %d %v", code, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "VERSION"), []byte("v9.9.9\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, err := run(dir, false); err != nil || code != 1 {
		t.Fatalf("篡改后 check 应返回 1: %d %v", code, err)
	}
	if code, err := run(dir, true); err != nil || code != 0 {
		t.Fatalf("修复 write 应成功: %d %v", code, err)
	}
	if code, err := run(dir, false); err != nil || code != 0 {
		t.Fatalf("修复后 check 应通过: %d %v", code, err)
	}
}

func requirePerm(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Fatalf("%s 权限 = %04o，期望 %04o", path, got, want)
	}
}

func TestWriteRepairsPermissionDrift(t *testing.T) {
	dir := fixture(t)
	if code, err := run(dir, true); err != nil || code != 0 {
		t.Fatalf("write: %d %v", code, err)
	}
	tt, err := targets(dir)
	if err != nil {
		t.Fatal(err)
	}
	for name, target := range tt {
		requirePerm(t, filepath.Join(dir, name), expectedMode(target))
	}

	paths := []string{filepath.Join(dir, "fnpack", "cmd", "main"), filepath.Join(dir, "app.json")}
	before := make(map[string]string, len(paths))
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		before[path] = string(raw)
	}
	// 内容保持完全一致，只制造权限漂移：可执行文件丢失执行位，普通文件误加执行位。
	if err := os.Chmod(paths[0], 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(paths[1], 0o755); err != nil {
		t.Fatal(err)
	}
	if code, err := run(dir, true); err != nil || code != 0 {
		t.Fatalf("权限修复 write: %d %v", code, err)
	}
	requirePerm(t, paths[0], 0o755)
	requirePerm(t, paths[1], 0o644)
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != before[path] {
			t.Fatalf("权限修复不应改变 %s 内容", path)
		}
	}
	if code, err := run(dir, false); err != nil || code != 0 {
		t.Fatalf("权限修复后 check 应通过: %d %v", code, err)
	}
}

func TestCheckDetectsPermissionDrift(t *testing.T) {
	for _, tc := range []struct {
		name string
		rel  string
		mode os.FileMode
	}{
		{name: "可执行文件丢失执行位", rel: "fnpack/cmd/main", mode: 0o644},
		{name: "普通文件误加执行位", rel: "app.json", mode: 0o755},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := fixture(t)
			if code, err := run(dir, true); err != nil || code != 0 {
				t.Fatalf("write: %d %v", code, err)
			}
			path := filepath.Join(dir, tc.rel)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, tc.mode); err != nil {
				t.Fatal(err)
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(after) != string(before) {
				t.Fatal("测试前置条件失败：权限漂移不应改变内容")
			}
			if code, err := run(dir, false); err != nil || code != 1 {
				t.Fatalf("同内容权限漂移应使 check 返回 1: code=%d err=%v", code, err)
			}
			requirePerm(t, path, tc.mode) // check 只报告，不擅自修复
		})
	}
}

func TestCheckMissingFile(t *testing.T) {
	// 只有清单、没有产物：check 应报缺失并返回 1。
	if code, err := run(fixture(t), false); err != nil || code != 1 {
		t.Fatalf("缺产物时 check 应返回 1: %d %v", code, err)
	}
}

func TestChangelogFlowsIntoFnpack(t *testing.T) {
	dir := fixture(t)
	if code, err := run(dir, true); err != nil || code != 0 {
		t.Fatalf("write: %d %v", code, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "fnpack", "manifest"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if !strings.Contains(s, "v0.2.0 更新：\n- 第二版。") || !strings.Contains(s, "v0.1.0 更新：\n- 首版。") {
		t.Fatalf("fnpack changelog 未从 CHANGELOG.md 流入:\n%s", s)
	}
}

func TestManifestUnderServerDir(t *testing.T) {
	// 脚手架把清单放 server/（go:embed 约束），工具必须两处都能找。
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "server"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "server", "appmanifest.json"),
		[]byte(`{"name":"kitdemo","displayName":"d","version":"0.1.0","desc":"x","port":8914}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, err := run(dir, true); err != nil || code != 0 {
		t.Fatalf("server/ 下清单应可用: %d %v", code, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "VERSION")); err != nil {
		t.Fatalf("VERSION 应生成到应用根目录: %v", err)
	}
}

func TestBadManifestFailsHard(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "appmanifest.json"), []byte(`{"name":"ok","version":"1.0"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := run(dir, true)
	if err == nil {
		t.Fatal("坏清单必须报错而不是写产物")
	}
}

// Windows 没有 POSIX 权限位：Stat 对可读写普通文件返回 0666，Chmod 只能切只读位。
// 只比较可写位，避免 -check 永远失败 / -write 每次报权限漂移。
func TestModeMatchesWindows(t *testing.T) {
	cases := []struct {
		current os.FileMode
		want    os.FileMode
		goos    string
		ok      bool
	}{
		{0o666, 0o644, "windows", true},
		{0o666, 0o755, "windows", true},
		{0o444, 0o644, "windows", false},
		{0o444, 0o755, "windows", false},
		{0o644, 0o644, "linux", true},
		{0o644, 0o755, "linux", false},
		{0o755, 0o644, "darwin", false},
		{0o755, 0o755, "darwin", true},
	}
	for _, tc := range cases {
		if got := modeMatches(tc.current, tc.want, tc.goos); got != tc.ok {
			t.Errorf("modeMatches(%04o, %04o, %s) = %v, want %v", tc.current, tc.want, tc.goos, got, tc.ok)
		}
	}
}
