//go:build darwin || linux

package transport

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestCleanupProcessSessionUsesHostSignalHandler(t *testing.T) {
	var processID int
	var received ProcessSignal
	manager := NewProcessManager(ProcessConfig{
		SignalProcess: func(pid int, signal ProcessSignal) error {
			processID = pid
			received = signal
			return nil
		},
	})

	manager.cleanupProcessSession(processSession{sessionID: 321})
	if processID != 321 || received != ProcessSignalKill {
		t.Fatalf("cleanup signal = pid:%d signal:%q", processID, received)
	}
}

func TestKillStartedProcessReportsHostAndDirectSignalFailures(t *testing.T) {
	process, err := os.FindProcess(1 << 30)
	if err != nil {
		t.Fatalf("FindProcess() error = %v", err)
	}
	hostErr := errors.New("host signal denied")
	manager := NewProcessManager(ProcessConfig{
		SignalProcess: func(int, ProcessSignal) error { return hostErr },
	})

	err = manager.killStartedProcess(process)
	if !errors.Is(err, hostErr) {
		t.Fatalf("killStartedProcess() error = %v, want host error", err)
	}
}

func TestProcessWaitTerminatesRuntimeDescendants(t *testing.T) {
	if os.Getenv("NEXUS_BRIDGE_TEST_RUNTIME_DESCENDANT") == "1" {
		child := exec.Command("/bin/sh", "-c", "exec sleep 60")
		child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := child.Start(); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "start descendant: %v\n", err)
			os.Exit(2)
		}
		markerPath := os.Getenv("NEXUS_BRIDGE_TEST_RUNTIME_DESCENDANT_PID")
		if err := os.WriteFile(markerPath, []byte(strconv.Itoa(child.Process.Pid)), 0o600); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "write descendant marker: %v\n", err)
			os.Exit(2)
		}
		os.Exit(0)
	}

	markerPath := filepath.Join(t.TempDir(), "descendant.pid")
	t.Cleanup(func() {
		data, err := os.ReadFile(markerPath)
		if err != nil {
			return
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err == nil && pid > 1 {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	})
	var diagnostics []ProcessDiagnosticEvent
	manager := NewProcessManager(ProcessConfig{
		CommandPath: os.Args[0],
		CWD:         t.TempDir(),
		Args:        []string{"-test.run=^TestProcessWaitTerminatesRuntimeDescendants$"},
		Env: map[string]string{
			"NEXUS_BRIDGE_TEST_RUNTIME_DESCENDANT":     "1",
			"NEXUS_BRIDGE_TEST_RUNTIME_DESCENDANT_PID": markerPath,
		},
		ControlWireDialect: ControlWireDialectNXS,
		Diagnostics: func(event ProcessDiagnosticEvent) {
			diagnostics = append(diagnostics, event)
		},
	})
	if err := manager.Start(t.Context()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	if err := manager.Wait(); err != nil {
		t.Fatalf("Wait() error = %v", err)
	}

	data, err := os.ReadFile(markerPath)
	if err != nil {
		t.Fatalf("read descendant marker: %v", err)
	}
	descendantPID, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatalf("parse descendant PID: %v", err)
	}

	deadline := time.Now().Add(time.Second)
	for {
		gone, err := testProcessGone(descendantPID)
		if err != nil {
			t.Fatalf("inspect descendant %d: %v", descendantPID, err)
		}
		if gone {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("descendant process %d survived runtime exit", descendantPID)
		}
		time.Sleep(10 * time.Millisecond)
	}

	for _, event := range diagnostics {
		if event.Event == "process_descendants_terminated" {
			return
		}
	}
	t.Fatalf("missing descendant cleanup diagnostics: %#v", diagnostics)
}

// testProcessGone 把已退出及等待回收的僵尸进程都视为终止；无 reaper 的容器中孤儿会停留在僵尸状态。
func testProcessGone(pid int) (bool, error) {
	err := syscall.Kill(pid, 0)
	if errors.Is(err, syscall.ESRCH) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	processes, err := processIDsInSession(testProcessSession(pid))
	if err != nil {
		return false, err
	}
	for _, processID := range processes {
		if processID == pid {
			return false, nil
		}
	}
	return true, nil
}

func testProcessSession(pid int) int {
	sessionID, err := unix.Getsid(pid)
	if err != nil {
		return pid
	}
	return sessionID
}

func TestProcessSessionCleanupStopsEarlyOnEPERM(t *testing.T) {
	listCalls := 0
	killCalls := 0
	pauses := 0
	_, err := (processSession{sessionID: 9000}).cleanupWith(
		func(int) ([]int, error) {
			listCalls++
			return []int{9001}, nil
		},
		func(int) error {
			killCalls++
			return syscall.EPERM
		},
		func(time.Duration) {
			pauses++
		},
	)
	if err == nil || !errors.Is(err, syscall.EPERM) {
		t.Fatalf("cleanupWith(EPERM) error = %v, want EPERM", err)
	}
	if killCalls != 1 || pauses != 0 || listCalls != 2 {
		t.Fatalf("cleanupWith(EPERM) calls = (list:%d kill:%d pause:%d), want (2, 1, 0)", listCalls, killCalls, pauses)
	}
}
