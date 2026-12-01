//go:build darwin

// INPUT: 内核进程快照及每个进程当前的 Unix session。
// OUTPUT: 目标 session 的存活进程集合（跳过僵尸），观察失败必须返回错误。
// POS: macOS runtime session 清理的可见性边界。
package transport

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// darwinProcessZombie 对应 <sys/proc.h> 的 SZOMB。
const darwinProcessZombie = 5

// processIDsInSession 只检查同用户存活进程并忽略快照后已退出的进程，避免其他用户守护进程触发 EPERM。
func processIDsInSession(sessionID int) ([]int, error) {
	processes, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, fmt.Errorf("list process session %d: %w", sessionID, err)
	}

	currentUID := uint32(os.Getuid())
	processIDs := make([]int, 0)
	for _, process := range processes {
		processID := int(process.Proc.P_pid)
		// 僵尸进程已不再运行，只等父进程回收，不能视为残留后代；其他用户的进程不属于本用户 session。
		if processID <= 1 || process.Proc.P_stat == darwinProcessZombie || process.Eproc.Ucred.Uid != currentUID {
			continue
		}
		currentSessionID, err := syscall.Getsid(processID)
		if errors.Is(err, syscall.ESRCH) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("inspect process %d for session %d: %w", processID, sessionID, err)
		}
		if currentSessionID == sessionID {
			processIDs = append(processIDs, processID)
		}
	}
	return processIDs, nil
}
