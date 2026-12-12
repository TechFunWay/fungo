package manifest

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// medcareParams 渲染参考参数与 medcare 线上真源一致；
// 全量逐字节比对见 scripts/golden-fnpack（拿本仓库模板对照 medcare/fnpack）。
func medcareParams(t *testing.T) *Manifest {
	t.Helper()
	m, err := Parse([]byte(`{"name":"medcare","displayName":"用药管理","version":"0.1.37",
		"desc":"面向用药人与监护人的家庭协作用药本","port":8913,
		"intro":"用药管理是家庭协作用药本。安装完成后，首次访问并注册的用户将成为管理员。运行数据（数据库、上传文件、日志）保存在应用数据目录中。"}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return m
}

func TestRenderFnpackFilesCompleteness(t *testing.T) {
	files, err := medcareParams(t).RenderFnpackFiles()
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	want := []string{
		"app/ui/config",
		"cmd/config_callback", "cmd/config_init", "cmd/install_callback", "cmd/install_init",
		"cmd/main", "cmd/port_config", "cmd/uninstall_callback", "cmd/uninstall_init",
		"cmd/upgrade_callback", "cmd/upgrade_init",
		"config/privilege", "config/resource",
		"wizard/config", "wizard/install", "wizard/uninstall", "wizard/upgrade",
	}
	if len(files) != len(want) {
		t.Fatalf("文件数 = %d, want %d", len(files), len(want))
	}
	for _, name := range want {
		f, ok := files[name]
		if !ok {
			t.Fatalf("缺文件 %s", name)
		}
		if len(f.Data) == 0 {
			t.Fatalf("%s 内容为空", name)
		}
		if s := string(f.Data); strings.Contains(s, "{{.") || strings.Contains(s, "}}") {
			t.Fatalf("%s 残留未替换占位符", name)
		}
	}
	for name, f := range files {
		isCmd := strings.HasPrefix(name, "cmd/")
		if f.Exec != isCmd {
			t.Fatalf("%s 可执行位 = %v, want %v", name, f.Exec, isCmd)
		}
	}
}

func TestRenderFnpackFilesParameterizedLines(t *testing.T) {
	files, err := medcareParams(t).RenderFnpackFiles()
	if err != nil {
		t.Fatal(err)
	}
	checks := map[string][]string{
		"cmd/main": {
			"./medcare",
			`-gateway-prefix "/app/techfunway-medcare"`,
			"Starting 用药管理 direct port ${PORT} and fnOS unified gateway ...",
			"Stopping 用药管理 ...",
			"TRIM_PKGVAR",
		},
		"cmd/port_config": {
			`printf "%s" "8913"`,
			// bash printf 的转义字面量必须原样保留（不能被渲染成真换行）
			`printf "%s\n"`,
			"TRIM_SERVICE_PORT",
		},
		"config/resource": {
			`"name": "techfunway-medcare"`,
			`"name": "techfunway-medcare/data"`,
		},
		"app/ui/config": {
			`"techfunway-medcare.main": {`,
			`"title": "用药管理",`,
			`"url": "/app/techfunway-medcare/fnos-entry.html"`,
		},
		"wizard/install": {
			`"stepTitle": "安装 用药管理"`,
			`"initValue": "8913"`,
		},
		"wizard/uninstall": {`"stepTitle": "卸载 用药管理"`},
		"wizard/upgrade":   {`"stepTitle": "升级 用药管理"`, `"initValue": "8913"`},
	}
	for name, wants := range checks {
		got := string(files[name].Data)
		for _, w := range wants {
			if !strings.Contains(got, w) {
				t.Fatalf("%s 缺少期望片段 %q", name, w)
			}
		}
	}
}

// JSON 类文件渲染后必须仍是合法 JSON。
func TestRenderFnpackFilesJSONValid(t *testing.T) {
	files, err := medcareParams(t).RenderFnpackFiles()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"config/privilege", "config/resource", "app/ui/config", "wizard/config", "wizard/install", "wizard/uninstall", "wizard/upgrade"} {
		var v any
		if err := json.Unmarshal(files[name].Data, &v); err != nil {
			t.Fatalf("%s 渲染后不是合法 JSON: %v", name, err)
		}
	}
}

func specialCharacterManifest(t *testing.T) *Manifest {
	t.Helper()
	m := medcareParams(t)
	m.DisplayName = "研发 \"A&B\" \\ $HOME \x60printf display\x60 $(printf display)"
	m.PkgName = "techfunway-\"pkg\"\\$pkg\x60printf pkg\x60"
	m.GatewayPrefix = "/app/\"gateway\"\\$gateway\x60printf gateway\x60 $(printf gateway)"
	m.Intro = "介绍 \"A&B\" \\ $HOME \x60printf intro\x60 $(printf intro)\n第二行"
	return m
}

func TestRenderFnpackFilesSpecialCharactersJSON(t *testing.T) {
	m := specialCharacterManifest(t)
	files, err := m.RenderFnpackFiles()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"config/privilege", "config/resource", "app/ui/config", "wizard/config", "wizard/install", "wizard/uninstall", "wizard/upgrade"} {
		var value any
		if err := json.Unmarshal(files[name].Data, &value); err != nil {
			t.Fatalf("%s 特殊字符渲染后不是合法 JSON: %v\n%s", name, err, files[name].Data)
		}
	}

	var ui map[string]map[string]map[string]any
	if err := json.Unmarshal(files["app/ui/config"].Data, &ui); err != nil {
		t.Fatal(err)
	}
	mainEntry, ok := ui[".url"][m.Pkg()+".main"]
	if !ok {
		t.Fatalf("app/ui/config 缺包名派生入口，实际键：%v", ui[".url"])
	}
	if mainEntry["title"] != m.DisplayName || mainEntry["gatewayPrefix"] != m.Gateway() || mainEntry["url"] != m.Gateway() {
		t.Fatalf("主入口字符串值未完整保留：%v", mainEntry)
	}
	loginEntry, ok := ui[".url"][m.Pkg()+".FnOSLogin"]
	if !ok {
		t.Fatalf("app/ui/config 缺登录入口，实际键：%v", ui[".url"])
	}
	if loginEntry["title"] != m.DisplayName+" 飞牛登录" || loginEntry["url"] != m.Gateway()+"/fnos-entry.html" {
		t.Fatalf("登录入口字符串值未完整保留：%v", loginEntry)
	}

	var resource map[string]any
	if err := json.Unmarshal(files["config/resource"].Data, &resource); err != nil {
		t.Fatal(err)
	}
	dataShare, ok := resource["data-share"].(map[string]any)
	if !ok {
		t.Fatalf("config/resource 缺 data-share：%v", resource)
	}
	shares, ok := dataShare["shares"].([]any)
	if !ok || len(shares) != 2 {
		t.Fatalf("config/resource shares 异常：%v", dataShare)
	}
	for i, want := range []string{m.Pkg(), m.Pkg() + "/data"} {
		share, ok := shares[i].(map[string]any)
		if !ok || share["name"] != want {
			t.Fatalf("config/resource shares[%d] = %v，期望 name %q", i, shares[i], want)
		}
	}

	type wizardStep struct {
		StepTitle string
		Items     []struct {
			HelpText  string
			InitValue string
		}
	}
	decodeWizard := func(name string) wizardStep {
		t.Helper()
		var steps []wizardStep
		if err := json.Unmarshal(files[name].Data, &steps); err != nil {
			t.Fatal(err)
		}
		if len(steps) != 1 {
			t.Fatalf("%s step 数 = %d", name, len(steps))
		}
		return steps[0]
	}
	install := decodeWizard("wizard/install")
	if install.StepTitle != "安装 "+m.DisplayName || len(install.Items) < 2 || install.Items[0].HelpText != m.Intro || install.Items[1].InitValue != "8913" {
		t.Fatalf("wizard/install 特殊字符或端口未完整保留：%+v", install)
	}
	if got := decodeWizard("wizard/uninstall").StepTitle; got != "卸载 "+m.DisplayName {
		t.Fatalf("wizard/uninstall stepTitle = %q", got)
	}
	upgrade := decodeWizard("wizard/upgrade")
	if upgrade.StepTitle != "升级 "+m.DisplayName || len(upgrade.Items) < 2 || upgrade.Items[1].InitValue != "8913" {
		t.Fatalf("wizard/upgrade 特殊字符或端口未完整保留：%+v", upgrade)
	}
	config := decodeWizard("wizard/config")
	if len(config.Items) == 0 || config.Items[0].InitValue != "8913" {
		t.Fatalf("wizard/config 端口未完整保留：%+v", config)
	}
}

func TestRenderFnpackFilesShellSyntax(t *testing.T) {
	for _, tc := range []struct {
		name string
		m    *Manifest
	}{
		{name: "普通金样", m: medcareParams(t)},
		{name: "特殊字符", m: specialCharacterManifest(t)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files, err := tc.m.RenderFnpackFiles()
			if err != nil {
				t.Fatal(err)
			}
			for name, file := range files {
				if !strings.HasPrefix(name, "cmd/") {
					continue
				}
				cmd := exec.Command("bash", "-n")
				cmd.Stdin = bytes.NewReader(file.Data)
				if output, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("%s bash -n 失败: %v\n%s\n%s", name, err, output, file.Data)
				}
			}
		})
	}
}

func TestRenderFnpackFilesShellCommandSubstitution(t *testing.T) {
	dir := t.TempDir()
	dollarMarker := filepath.Join(dir, "dollar-command-substitution")
	backtickMarker := filepath.Join(dir, "backtick-command-substitution")
	m := medcareParams(t)
	m.DisplayName = "研发 \"A&B\" \\ $(touch " + dollarMarker + ") \x60touch " + backtickMarker + "\x60 $HOME"
	files, err := m.RenderFnpackFiles()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"cmd/main", "cmd/port_config"} {
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(name)), files[name].Data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dataDir := filepath.Join(dir, "data")
	cmd := exec.Command("bash", filepath.Join(dir, "main"), "stop")
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "TRIM_PKGVAR=" + dataDir, "TRIM_APPDEST=" + dir, "TRIM_PKGETC=" + filepath.Join(dir, "etc")}
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("cmd/main stop 失败: %v\n%s", err, output)
	}
	for _, marker := range []string{dollarMarker, backtickMarker} {
		if _, err := os.Stat(marker); err == nil {
			t.Fatalf("危险字符触发了命令替换，创建标记 %s", marker)
		} else if !os.IsNotExist(err) {
			t.Fatalf("检查标记 %s: %v", marker, err)
		}
	}
	logs, err := filepath.Glob(filepath.Join(dataDir, "logs", "*", "info_*.log"))
	if err != nil || len(logs) != 1 {
		t.Fatalf("应生成一份停止日志: logs=%v err=%v", logs, err)
	}
	raw, err := os.ReadFile(logs[0])
	if err != nil {
		t.Fatal(err)
	}
	if want := "Stopping " + m.DisplayName + " ..."; !strings.Contains(string(raw), want) {
		t.Fatalf("日志未逐字保留显示名 %q：\n%s", want, raw)
	}
}

// Intro 缺省推导、句号去重与显式覆盖。
func TestIntroFallback(t *testing.T) {
	m, err := Parse([]byte(`{"name":"kitdemo","displayName":"底座試作","version":"0.1.0","desc":"底座验证应用","port":8914}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := m.IntroText(); !strings.HasPrefix(got, "底座验证应用。安装完成后") {
		t.Fatalf("缺省 intro 应由 desc 拼出: %q", got)
	}
	m.Desc = "带句号的描述。"
	if !strings.HasPrefix(m.IntroText(), "带句号的描述。安装完成后") {
		t.Fatalf("句号去重失败: %q", m.IntroText())
	}
	m.Intro = "完全自定义的介绍。"
	if m.IntroText() != "完全自定义的介绍。" {
		t.Fatal("显式 intro 应原样使用")
	}
}
