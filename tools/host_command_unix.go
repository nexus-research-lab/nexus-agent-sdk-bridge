//go:build !windows

package tools

import (
	"os/exec"
	"syscall"
	"time"
)

// configureHostCommand 为宿主命令分配独立进程组并在取消时回收整组后代，防止管道被孤儿进程占用而卡死。
func configureHostCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if err == syscall.ESRCH {
			return nil
		}
		return err
	}
	cmd.WaitDelay = 500 * time.Millisecond
}
