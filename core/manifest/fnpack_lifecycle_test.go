package manifest

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 飞牛生命周期脚本承载两条全应用硬口径，改模板必须先过这里的回归：
//   - 2026-12-07 双入口拆分：直连端口服务 www/，网关 socket 服务 ui/，两套前端各自传入；
//   - 2026-12-07 启动必须等就绪：start 与 status 以健康接口返回 code:0 + status:"ok" 为准，
//     安装、升级回调显式调用 main start，配置回调调用 main restart
//     （依据 .agents/memory/fnos-app-start-readiness.md）。
func TestFnpackMainServesTwoFrontends(t *testing.T) {
	files, err := medcareParams(t).RenderFnpackFiles()
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	main := string(files["cmd/main"].Data)
	for _, want := range []string{
		`WEB_DIR="${TRIM_APPDEST}/ui"`,
		`DIRECT_DIR="${TRIM_APPDEST}/www"`,
		`-web-dir "${direct_dir}"`,
		`-gateway-web-dir "${WEB_DIR}"`,
		`[ -f "${direct_dir}/index.html" ] || direct_dir="${WEB_DIR}"`,
	} {
		if !strings.Contains(main, want) {
			t.Fatalf("cmd/main 缺双入口片段 %q", want)
		}
	}
}

// 就绪门禁：健康接口必须看到 code:0 与 status:"ok"，不能只看 HTTP 200、
// 进程存活或网关 socket 文件存在（那些都会让应用中心提前显示「打开」）。
func TestFnpackMainReadinessGate(t *testing.T) {
	files, err := medcareParams(t).RenderFnpackFiles()
	if err != nil {
		t.Fatal(err)
	}
	main := string(files["cmd/main"].Data)
	if !strings.Contains(main, "\"code\":0") || !strings.Contains(main, "\"status\":\"ok\"") {
		t.Fatalf("cmd/main 未按健康响应体判就绪：\n%s", main)
	}
	if !strings.Contains(main, "wait_ready") || !strings.Contains(main, "process exited before becoming ready") {
		t.Fatal("cmd/main 缺就绪等待或进程早退处理")
	}
	if strings.Contains(main, "[ -S \"${APP_DIR}/app.sock\" ]") {
		t.Fatal("cmd/main 不得把「网关 socket 已建好」当就绪信号")
	}
	status := main[strings.Index(main, "status() {"):]
	if !strings.Contains(status[:min(len(status), 400)], "process_alive") || !strings.Contains(status[:min(len(status), 400)], "probe_ready") {
		t.Fatalf("status 必须同时要求进程存活与健康就绪：%s", status)
	}
	for _, name := range []string{"cmd/install_callback", "cmd/upgrade_callback"} {
		body := string(files[name].Data)
		if !strings.Contains(body, `exec bash "${SCRIPT_DIR}/main" start`) {
			t.Fatalf("%s 未显式调用 main start 并等待就绪", name)
		}
		if !strings.Contains(body, "TRIM_APPDEST") || !strings.Contains(body, "TRIM_PKGVAR") {
			t.Fatalf("%s 未区分命令行 install-fpk 与真实回调", name)
		}
	}
	if body := string(files["cmd/config_callback"].Data); !strings.Contains(body, `exec bash "${SCRIPT_DIR}/main" restart`) {
		t.Fatal("cmd/config_callback 未调用 main restart")
	}
}

type fakeApp struct {
	dir    string
	port   string
	ready  *atomic.Bool
	script string
}

// newFakeFnpack 渲染出可独立执行的 fnpack 目录：假二进制走 env 指定的行为，
// 假健康接口按 ready 决定是否返回 code:0 + status:"ok"。
func newFakeFnpack(t *testing.T, binary string) *fakeApp {
	t.Helper()
	files, err := medcareParams(t).RenderFnpackFiles()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	appDir := filepath.Join(dir, "app")
	cmdDir := filepath.Join(appDir, "cmd")
	for _, name := range []string{"cmd/main", "cmd/port_config"} {
		if err := os.MkdirAll(filepath.Join(cmdDir, filepath.Dir(strings.TrimPrefix(name, "cmd/"))), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cmdDir, filepath.Base(name)), files[name].Data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(appDir, "www"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appDir, "www", "index.html"), []byte("<html>直连</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appDir, "medcare"), []byte(binary), 0o755); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ready := &atomic.Bool{}
	port := fmt.Sprintf("%d", listener.Addr().(*net.TCPAddr).Port)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ready.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"code":0,"message":"ok","data":{"status":"ok"}}`)
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return &fakeApp{dir: dir, port: port, ready: ready, script: filepath.Join(cmdDir, "main")}
}

func (f *fakeApp) run(t *testing.T, action string, timeout string) (string, error) {
	t.Helper()
	cmd := exec.Command("bash", f.script, action)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"TRIM_APPDEST=" + filepath.Join(f.dir, "app"),
		"TRIM_PKGVAR=" + filepath.Join(f.dir, "var"),
		"TRIM_PKGETC=" + filepath.Join(f.dir, "etc"),
		"wizard_service_port=" + f.port,
		"FNOS_READY_TIMEOUT=" + timeout,
	}
	output, err := cmd.CombinedOutput()
	return string(output), err
}

// 假服务延迟就绪：start 必须等就绪后才返回 0，等待期间 status 必须报未就绪。
func TestFnpackStartWaitsUntilReady(t *testing.T) {
	fake := newFakeFnpack(t, "#!/bin/bash\nexec sleep 30\n")
	t.Cleanup(func() { _, _ = fake.run(t, "stop", "5") })
	go func() {
		time.Sleep(1200 * time.Millisecond)
		fake.ready.Store(true)
	}()
	started := time.Now()
	if out, err := fake.run(t, "start", "15"); err != nil {
		t.Fatalf("start 应等待就绪后成功: %v\n%s", err, out)
	}
	if elapsed := time.Since(started); elapsed < time.Second {
		t.Fatalf("start 没有等待就绪就返回了（耗时 %v）", elapsed)
	}
	if out, err := fake.run(t, "status", "5"); err != nil {
		t.Fatalf("就绪后 status 应成功: %v\n%s", err, out)
	}
}

// 进程启动即退出、以及始终不就绪：start 都必须失败，且超时要有上限。
func TestFnpackStartFailsFast(t *testing.T) {
	// 崩溃的应用不会把健康接口打开，ready 保持 false：start 必须在秒级失败，
	// 而不是等满 FNOS_READY_TIMEOUT。
	exiting := newFakeFnpack(t, "#!/bin/bash\nsleep 0.2\nexit 1\n")
	started := time.Now()
	out, err := exiting.run(t, "start", "20")
	if err == nil {
		t.Fatalf("进程启动即退出时 start 必须失败:\n%s", out)
	}
	if elapsed := time.Since(started); elapsed > 10*time.Second {
		t.Fatalf("进程早退应立即失败，实际耗时 %v", elapsed)
	}

	stalled := newFakeFnpack(t, "#!/bin/bash\nexec sleep 30\n")
	t.Cleanup(func() { _, _ = stalled.run(t, "stop", "5") })
	started = time.Now()
	if out, err := stalled.run(t, "start", "2"); err == nil {
		t.Fatalf("服务不就绪时 start 必须失败:\n%s", out)
	}
	if elapsed := time.Since(started); elapsed < time.Second || elapsed > 8*time.Second {
		t.Fatalf("未按 FNOS_READY_TIMEOUT 收敛等待，实际耗时 %v", elapsed)
	}
	if out, err := stalled.run(t, "status", "5"); err == nil {
		t.Fatalf("未就绪时 status 必须返回非 0:\n%s", out)
	}
}

// stop 成功后必须清理 PID 与身份标记文件；PID 文件若残留/被复用，`stop` 不能
// 把无关进程当成本应用杀掉，`status` 也必须判失败并清理脏 PID 文件。
func TestFnpackStopCleansPIDFilesAndRejectsForeignPID(t *testing.T) {
	fake := newFakeFnpack(t, "#!/bin/bash\nexec sleep 30\n")
	fake.ready.Store(true)
	if out, err := fake.run(t, "start", "5"); err != nil {
		t.Fatalf("start 应成功: %v\n%s", err, out)
	}
	pidFile := filepath.Join(fake.dir, "var", "app.pid")
	markerFile := pidFile + ".start"
	for _, f := range []string{pidFile, markerFile} {
		if _, err := os.Stat(f); err != nil {
			t.Fatalf("启动后应写入 %s: %v", f, err)
		}
	}
	if out, err := fake.run(t, "stop", "5"); err != nil {
		t.Fatalf("stop 应成功: %v\n%s", err, out)
	}
	for _, f := range []string{pidFile, markerFile} {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Fatalf("正常停止后应删除 %s: %v", f, err)
		}
	}

	// 写入一个无关存活进程的 PID，并伪造过期的身份标记。
	foreign := exec.Command("sleep", "30")
	if err := foreign.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = foreign.Process.Kill()
		_ = foreign.Wait()
	})
	if err := os.MkdirAll(filepath.Dir(pidFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pidFile, []byte(fmt.Sprintf("%d\n", foreign.Process.Pid)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(markerFile, []byte("stale-marker"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := fake.run(t, "stop", "5"); err != nil {
		t.Fatalf("stop 对身份不匹配的 PID 应安全返回成功: %v\n%s", err, out)
	}
	if err := exec.Command("kill", "-0", fmt.Sprintf("%d", foreign.Process.Pid)).Run(); err != nil {
		t.Fatalf("无关进程被误杀: %v", err)
	}
	// status 对身份不匹配的 PID 必须判失败并清理 PID 文件。
	if err := os.WriteFile(pidFile, []byte(fmt.Sprintf("%d\n", foreign.Process.Pid)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(markerFile, []byte("stale-marker"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := fake.run(t, "status", "5"); err == nil {
		t.Fatalf("身份不匹配的 PID 不应被 status 判为就绪:\n%s", out)
	}
	for _, f := range []string{pidFile, markerFile} {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Fatalf("status 失败后应清理脏 PID 文件 %s: %v", f, err)
		}
	}
}
