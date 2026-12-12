package scripts

import (
	"encoding/json"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func TestNewAppScaffoldDefaultDescriptionAndSelfCheck(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("脚手架依赖 bash")
	}
	display := "审查笔记"
	result := runNewApp(t, "review-notes", display, "8921")

	var manifest struct {
		DisplayName string `json:"displayName"`
		Desc        string `json:"desc"`
		Port        int    `json:"port"`
	}
	readJSON(t, filepath.Join(result.output, "server", "appmanifest.json"), &manifest)
	wantDesc := display + "：基于 AppForge 底座的应用（登录、权限、审计、备份、实时、统计由底座提供）"
	if manifest.DisplayName != display || manifest.Desc != wantDesc || manifest.Port != 8921 {
		t.Fatalf("生成清单不符: %#v", manifest)
	}
	if !strings.Contains(result.goLog, "run github.com/TechFunWay/appforge/cmd/gen-manifest -dir .. -write") ||
		!strings.Contains(result.goLog, "run github.com/TechFunWay/appforge/cmd/gen-manifest -dir .. -check") {
		t.Fatalf("自检没有调用真实派生器路径:\n%s", result.goLog)
	}
	if strings.Contains(result.goLog, "@MOD@") {
		t.Fatalf("自检命令残留模板占位符:\n%s", result.goLog)
	}
	assertFileContains(t, filepath.Join(result.output, "AGENTS.md"), "fnpack 全目录")
	assertFileContains(t, filepath.Join(result.output, "Makefile"), "8921")

	// 家族硬约束必须随骨架一起落地：飞牛双入口两套前端、三平台打包、启动参数口径。
	// fnpack/cmd/main 本身由库模板派生（就绪门禁与 -gateway-web-dir），
	// 那部分断言在 core/manifest 的 fnpack_lifecycle_test.go 里，本用例只验脚手架自有产物。
	fnpackScript := readFile(t, filepath.Join(result.output, "scripts", "build-fnpack.sh"))
	for _, want := range []string{"tmp/fnos-direct-web", "tmp/fnos-gateway-web", "VITE_BASE_PATH=\"/app/techfunway-review-notes/\"", "fnpack_build"} {
		if !strings.Contains(fnpackScript, want) {
			t.Fatalf("生成的 build-fnpack.sh 缺 %q（双入口两套前端与签名口径）", want)
		}
	}
	allScript := readFile(t, filepath.Join(result.output, "scripts", "build-all.sh"))
	for _, want := range []string{"darwin/amd64", "windows/amd64", "linux/arm64", "LABEL=\"${GOOS/darwin/macos}\"", "zig", "SHA256SUMS"} {
		if !strings.Contains(allScript, want) {
			t.Fatalf("生成的 build-all.sh 缺 %q（三平台与校验和口径）", want)
		}
	}
	for _, tc := range []struct{ rel, want string }{
		{"scripts/build-all.sh", "techfunway-review-notes"},
		{"scripts/build-docker-multi.sh", "techfunways/review-notes"},
		{"scripts/build-fnpack.sh", "techfunway-review-notes"},
		{"scripts/RELEASE-README.txt", "@DISPLAY@ 已渲染: 审查笔记"},
		{"Dockerfile", "techfunway-review-notes"},
		{"deploy/docker-compose.yml", "review-notes"},
		{"deploy/docker-compose.latest.yml", "review-notes"},
	} {
		want := tc.want
		if strings.HasPrefix(want, "@DISPLAY@ 已渲染: ") {
			want = strings.TrimPrefix(want, "@DISPLAY@ 已渲染: ")
		}
		assertFileContains(t, filepath.Join(result.output, filepath.FromSlash(tc.rel)), want)
	}
	for _, want := range []string{"飞牛双入口", "交互式 setup", "macos-", "Docker Hub", "业务配置", "七维复查"} {
		if !strings.Contains(readFile(t, filepath.Join(result.output, "AGENTS.md")), want) {
			t.Fatalf("生成的 AGENTS.md 缺家族硬约束 %q", want)
		}
	}
	if !strings.Contains(readFile(t, filepath.Join(result.output, "README.md")), "安装与使用（零基础照着做）") {
		t.Fatal("生成的 README 缺零基础安装章节（父仓库 2026-12-02 硬要求）")
	}
}

func TestNewAppScaffoldEscapesTemplateAndJSONValues(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("脚手架依赖 bash")
	}
	display := `研发 "A&B" | C:\笔记`
	desc := `一句话 "甲&乙" | D:\apps\笔记`
	result := runNewApp(t, "escaped-notes", display, "08921", desc)

	var manifest struct {
		DisplayName string `json:"displayName"`
		Desc        string `json:"desc"`
		Port        int    `json:"port"`
	}
	readJSON(t, filepath.Join(result.output, "server", "appmanifest.json"), &manifest)
	if manifest.DisplayName != display || manifest.Desc != desc || manifest.Port != 8921 {
		t.Fatalf("特殊字符未按原值进入清单: %#v", manifest)
	}
	assertFileContains(t, filepath.Join(result.output, "README.md"), display)
	assertFileContains(t, filepath.Join(result.output, "AGENTS.md"), display)
	for _, name := range []string{"main.go", "escapednotes/app.go", "escapednotes/models.go", "escapednotes/handler.go"} {
		assertValidGo(t, filepath.Join(result.output, "server", name))
	}
}

func TestNewAppScaffoldRejectsInvalidPortAndNewline(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("脚手架依赖 bash")
	}
	for _, port := range []string{"0", "65536", "abc", "123456"} {
		t.Run("port_"+port, func(t *testing.T) {
			output := filepath.Join(t.TempDir(), "must-not-exist")
			cmd := exec.Command("bash", newAppScript(t), "invalid-port", "测试", port, output)
			if output, err := cmd.CombinedOutput(); err == nil {
				t.Fatalf("非法端口竟然成功: %s", output)
			}
			if _, err := os.Stat(output); !os.IsNotExist(err) {
				t.Fatalf("参数校验前不应创建目标目录: %v", err)
			}
		})
	}

	output := filepath.Join(t.TempDir(), "must-not-exist")
	cmd := exec.Command("bash", newAppScript(t), "newline-note", "第一\n第二", "8921", output)
	if message, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(message), "不能包含换行") {
		t.Fatalf("换行显示名未被明确拒绝: err=%v output=%s", err, message)
	}
}

type scaffoldResult struct {
	output string
	goLog  string
}

func runNewApp(t *testing.T, name, display, port string, description ...string) scaffoldResult {
	t.Helper()
	temp := t.TempDir()
	output := filepath.Join(temp, "app")
	bin := filepath.Join(temp, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	goLog := filepath.Join(temp, "go.log")
	writeExecutable(t, filepath.Join(bin, "go"), "#!/bin/sh\nprintf '%s\n' \"$*\" >> \"$FAKE_GO_LOG\"\n")
	writeExecutable(t, filepath.Join(bin, "gofmt"), "#!/bin/sh\nexit 0\n")

	args := []string{newAppScript(t), name, display, port, output}
	args = append(args, description...)
	cmd := exec.Command("bash", args...)
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "FAKE_GO_LOG="+goLog)
	if message, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("脚手架执行失败: %v\n%s", err, message)
	}
	log, err := os.ReadFile(goLog)
	if err != nil {
		t.Fatalf("读取假 go 调用日志: %v", err)
	}
	return scaffoldResult{output: output, goLog: string(log)}
}

func newAppScript(t *testing.T) string {
	t.Helper()
	_, current, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("无法定位测试文件")
	}
	return filepath.Join(filepath.Dir(current), "new-app.sh")
}

func writeExecutable(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

func readJSON(t *testing.T, path string, target interface{}) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, target); err != nil {
		t.Fatalf("%s 不是合法 JSON: %v\n%s", path, err, data)
	}
}

func assertValidGo(t *testing.T, path string) {
	t.Helper()
	if _, err := parser.ParseFile(token.NewFileSet(), path, nil, 0); err != nil {
		t.Fatalf("生成的 Go 源码语法无效: %s: %v", path, err)
	}
}

func assertFileContains(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), want) {
		t.Fatalf("%s 缺少 %q", path, want)
	}
}

// 家族端口表里登记过的端口一律拒绝：新应用一建仓就撞端口，本机 99xx 换算与
// 飞牛验收口径会一起错。FORCE_PORT=1 是显式越过的后门。
func TestNewAppScaffoldPortGate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("脚手架依赖 bash")
	}
	blocked := filepath.Join(t.TempDir(), "must-not-exist")
	message, err := exec.Command("bash", newAppScript(t), "dup-port", "测试", "8914", blocked).CombinedOutput()
	if err == nil || !strings.Contains(string(message), "已在父仓库端口家族表里登记") {
		t.Fatalf("已占用端口 8914 应被拒绝: err=%v output=%s", err, message)
	}
	if _, err := os.Stat(blocked); !os.IsNotExist(err) {
		t.Fatalf("端口校验失败时不应创建目标目录: %v", err)
	}

	forced := filepath.Join(t.TempDir(), "forced")
	cmd := exec.Command("bash", newAppScript(t), "forced-port", "测试", "8914", forced)
	cmd.Env = append(scaffoldEnv(t), "FORCE_PORT=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("FORCE_PORT=1 应越过端口门禁: %v\n%s", err, out)
	}
	var manifest struct{ Port int }
	readJSON(t, filepath.Join(forced, "server", "appmanifest.json"), &manifest)
	if manifest.Port != 8914 {
		t.Fatalf("强制复用的端口没进清单: %#v", manifest)
	}
}

// 不传端口时默认值由父仓库端口家族表现查——从 8915 起取第一个没被占用的号。
//
// 断言写成"查表推导应该等于脚本挑出来的"，而不是钉死 8915：钉死的话，家族每加一个
// 应用（points-hub 一占 8915 就发生过）都得回来改测试。
func TestNewAppScaffoldDefaultPortIsNextFree(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("脚手架依赖 bash")
	}
	table := portTablePath(t)
	if _, err := os.Stat(table); err != nil {
		t.Skip("拿不到父仓库端口家族表（独立检出本仓时正常），跳过")
	}
	want := firstFreePort(t, table)

	output := filepath.Join(t.TempDir(), "default-port")
	cmd := exec.Command("bash", newAppScript(t), "default-port-app", "默认端口", "-", output)
	cmd.Env = scaffoldEnv(t)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("默认端口生成失败: %v\n%s", err, out)
	}
	var manifest struct{ Port int }
	readJSON(t, filepath.Join(output, "server", "appmanifest.json"), &manifest)
	if manifest.Port != want {
		t.Fatalf("默认端口 = %d，按家族表应取第一个未占用的 %d", manifest.Port, want)
	}
	if manifest.Port < 8915 || manifest.Port > 8999 {
		t.Fatalf("默认端口 %d 不在家族 89xx 段内", manifest.Port)
	}
}

// portTablePath 返回父仓库的端口家族表路径（本仓库是被父仓库忽略的独立仓）。
func portTablePath(t *testing.T) string {
	t.Helper()
	return filepath.Join("..", "..", ".agents", "apps", "INDEX.md")
}

// firstFreePort 自己实现一遍"从 8915 起找表里没有的号"，用来交叉验证脚本的判断。
func firstFreePort(t *testing.T, table string) int {
	t.Helper()
	raw, err := os.ReadFile(table)
	if err != nil {
		t.Fatal(err)
	}
	used := map[int]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "|") {
			continue
		}
		first := strings.Trim(strings.Split(line, "|")[1], " ")
		if port, convErr := strconv.Atoi(first); convErr == nil && port >= 8915 && port <= 8999 {
			used[port] = true
		}
	}
	for port := 8915; port <= 8999; port++ {
		if !used[port] {
			return port
		}
	}
	t.Fatal("8915-8999 全被占用，家族该扩端口段了")
	return 0
}

// scaffoldEnv 用假 go 让脚手架自检走完全程：本用例只验生成物，不真编译。
func scaffoldEnv(t *testing.T) []string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	writeExecutable(t, filepath.Join(bin, "go"), "#!/bin/sh\nexit 0\n")
	writeExecutable(t, filepath.Join(bin, "gofmt"), "#!/bin/sh\nexit 0\n")
	return append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
