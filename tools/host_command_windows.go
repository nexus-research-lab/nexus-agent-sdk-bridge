//go:build windows

package tools

import (
	"os/exec"
	"time"
)

// configureHostCommand 设置 Windows 取消后的管道等待上限，避免后代进程占用 stdio 导致 Run 永久阻塞。
func configureHostCommand(cmd *exec.Cmd) {
	cmd.WaitDelay = 500 * time.Millisecond
}
