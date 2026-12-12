//go:build windows

package daemon

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// configureBackground 让子进程脱离当前控制台：
// DETACHED_PROCESS 不给子进程分配控制台（关窗口不会带走服务），
// CREATE_NEW_PROCESS_GROUP 让它属于独立进程组，这样 Stop 才能用
// CTRL_BREAK_EVENT 只通知它一个，不误伤同控制台的其他进程。
//
// 注意：应用版本里这里写的是 0x08000000|0x00000200，前者其实是
// CREATE_NO_WINDOW（隐藏窗口）而不是 DETACHED_PROCESS（0x00000008）；
// 底座按规范用后者的具名常量。子进程的标准输入输出都已重定向到日志文件，
// 完全没有控制台也不会写失败。
func configureBackground(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP,
	}
}

// processRunning 查进程退出码： STILL_ACTIVE(259) 表示还活着。
// 只拿到句柄不算数——句柄可能是刚退出还没回收的僵尸进程。
func processRunning(pid int) bool {
	if pid <= 0 {
		return false
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(handle)
	var exitCode uint32
	if err := windows.GetExitCodeProcess(handle, &exitCode); err != nil {
		return false
	}
	return exitCode == 259
}

// processExecutable 返回 PID 对应的完整可执行路径，供 Stop 核对是不是自家进程。
func processExecutable(pid int) string {
	if pid <= 0 {
		return ""
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(handle)
	buf := make([]uint16, 32768)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(handle, 0, &buf[0], &size); err != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:size])
}

// terminateProcess 优雅停止：向独立进程组发 CTRL_BREAK，让应用走完优雅退出；
// 发不出去（进程组已没了、或不是本会话拉起的）就直接终止，保证 Stop 一定有结果。
func terminateProcess(pid int) error {
	if pid > 0 {
		if err := windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, uint32(pid)); err == nil {
			return nil
		}
	}
	return killProcess(pid)
}

// killProcess 直接 TerminateProcess，不发送控制台事件。
func killProcess(pid int) error {
	handle, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	return windows.TerminateProcess(handle, 1)
}

// forceKill 必须真正终止进程，不能复用可能只发送 CTRL_BREAK 的 terminateProcess。
func forceKill(pid int) error { return killProcess(pid) }
