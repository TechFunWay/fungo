package scripts

import (
	"encoding/json"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestNewAppScaffoldDefaultDescriptionAndSelfCheck(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("脚手架依赖 bash")
	}
	display := "审查笔记"
	result := runNewApp(t, "review-notes", display, "8914")

	var manifest struct {
		DisplayName string `json:"displayName"`
		Desc        string `json:"desc"`
		Port        int    `json:"port"`
	}
	readJSON(t, filepath.Join(result.output, "server", "appmanifest.json"), &manifest)
	wantDesc := display + "：基于 AppForge 底座的应用（登录、权限、审计、备份、实时、统计由底座提供）"
	if manifest.DisplayName != display || manifest.Desc != wantDesc || manifest.Port != 8914 {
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
	assertFileContains(t, filepath.Join(result.output, "Makefile"), "8914")
}

func TestNewAppScaffoldEscapesTemplateAndJSONValues(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("脚手架依赖 bash")
	}
	display := `研发 "A&B" | C:\笔记`
	desc := `一句话 "甲&乙" | D:\apps\笔记`
	result := runNewApp(t, "escaped-notes", display, "08914", desc)

	var manifest struct {
		DisplayName string `json:"displayName"`
		Desc        string `json:"desc"`
		Port        int    `json:"port"`
	}
	readJSON(t, filepath.Join(result.output, "server", "appmanifest.json"), &manifest)
	if manifest.DisplayName != display || manifest.Desc != desc || manifest.Port != 8914 {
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
	cmd := exec.Command("bash", newAppScript(t), "newline-note", "第一\n第二", "8914", output)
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
