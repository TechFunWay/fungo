//go:build !windows

package daemon

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

// configureBackground 让子进程脱离当前终端：Unix 用 Setsid 新建会话，
// 关掉终端窗口后服务继续跑，也不会收到终端发来的 SIGHUP。
func configureBackground(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// processRunning 用信号 0 探活。EPERM 表示进程存在但不属于当前用户，同样算在跑。
func processRunning(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

// processExecutable 返回 PID 对应的可执行文件路径，供 Stop 核对是不是自家进程。
func processExecutable(pid int) string {
	if pid <= 0 {
		return ""
	}
	// Linux 的 /proc/<pid>/exe 是内核维护的精确可执行路径。
	if runtime.GOOS == "linux" {
		if exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)); err == nil {
			return trimDeletedExecutableSuffix(exe)
		}
	}
	// macOS 的 ps comm 只有进程名；lsof 的 txt 记录才带可执行路径。
	if out, err := exec.Command("lsof", "-a", "-p", strconv.Itoa(pid), "-d", "txt", "-Fn").Output(); err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			if strings.HasPrefix(line, "n") && strings.TrimSpace(strings.TrimPrefix(line, "n")) != "" {
				return strings.TrimSpace(strings.TrimPrefix(line, "n"))
			}
		}
	}
	// 最后回退到不含参数的可执行名，由 sameExecutable 做完整名称比较。
	out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "comm=").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// terminateProcess 优雅停止：先 SIGTERM，让应用走完优雅退出与数据库收尾。
func terminateProcess(pid int) error { return syscall.Kill(pid, syscall.SIGTERM) }

// forceKill 强制结束，只在 SIGTERM 等超时之后用。
func forceKill(pid int) error { return syscall.Kill(pid, syscall.SIGKILL) }
