package nxs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const commandPathEnvName = "NEXUS_NXS_COMMAND_PATH"

// RuntimeSource 表示 nxs runtime 路径来源。
type RuntimeSource string

const (
	RuntimeSourceEnv RuntimeSource = "env"
)

// StatusError 表示 nxs runtime 探测失败的机器可读原因。
type StatusError string

const (
	StatusErrorNotFound         StatusError = "not_found"
	StatusErrorEnvNotExecutable StatusError = "env_not_executable"
)

// Status 表示 nxs runtime 在当前主机上的本地可用状态。
type Status struct {
	Available   bool          `json:"available"`
	Path        string        `json:"path,omitempty"`
	Source      RuntimeSource `json:"source,omitempty"`
	CanDownload bool          `json:"can_download"`
	Error       StatusError   `json:"error,omitempty"`
}

// RuntimeInspector 负责探测明确配置的 nxs runtime。
type RuntimeInspector struct {
	goos   string
	getenv func(string) string
	stat   func(string) (os.FileInfo, error)
}

// RuntimeInspectorOption 配置 RuntimeInspector。
type RuntimeInspectorOption func(*RuntimeInspector)

// NewRuntimeInspector 创建 nxs runtime 探测器。
func NewRuntimeInspector(options ...RuntimeInspectorOption) *RuntimeInspector {
	inspector := &RuntimeInspector{
		goos:   runtime.GOOS,
		getenv: os.Getenv,
		stat:   os.Stat,
	}
	for _, option := range options {
		if option != nil {
			option(inspector)
		}
	}
	return inspector.withDefaults()
}

// WithPlatform 设置探测平台，主要用于测试。
func WithPlatform(goos string, _ string) RuntimeInspectorOption {
	return func(inspector *RuntimeInspector) {
		inspector.goos = strings.TrimSpace(goos)
	}
}

// InspectRuntime 返回当前平台 nxs runtime 本地状态。
func InspectRuntime(options ...RuntimeInspectorOption) Status {
	return NewRuntimeInspector(options...).Status()
}

// EnsureRuntime 检查当前平台 nxs runtime 是否已明确配置。
func EnsureRuntime(options ...RuntimeInspectorOption) (Status, error) {
	return NewRuntimeInspector(options...).Ensure()
}

// Status 返回 nxs runtime 本地状态，不触发下载或路径猜测。
func (i *RuntimeInspector) Status() Status {
	inspector := i.withDefaults()
	if status, ok := inspector.statusFromEnv(); ok {
		return status
	}
	return Status{
		Available:   false,
		CanDownload: false,
		Error:       StatusErrorNotFound,
	}
}

// Ensure 确保 nxs runtime 已明确配置；不会下载或回退到其他路径。
func (i *RuntimeInspector) Ensure() (Status, error) {
	status := i.Status()
	if status.Available {
		return status, nil
	}
	return status, errorForStatus(status)
}

func (i *RuntimeInspector) withDefaults() *RuntimeInspector {
	if i == nil {
		return NewRuntimeInspector()
	}
	result := *i
	if result.goos == "" {
		result.goos = runtime.GOOS
	}
	if result.getenv == nil {
		result.getenv = os.Getenv
	}
	if result.stat == nil {
		result.stat = os.Stat
	}
	return &result
}

func (i *RuntimeInspector) statusFromEnv() (Status, bool) {
	path := strings.TrimSpace(i.getenv(commandPathEnvName))
	if path == "" {
		return Status{}, false
	}
	if i.isExecutable(path) {
		return Status{
			Available:   true,
			Path:        filepath.Clean(path),
			Source:      RuntimeSourceEnv,
			CanDownload: false,
		}, true
	}
	return Status{
		Available:   false,
		Path:        filepath.Clean(path),
		Source:      RuntimeSourceEnv,
		CanDownload: false,
		Error:       StatusErrorEnvNotExecutable,
	}, true
}

func (i *RuntimeInspector) isExecutable(path string) bool {
	path = strings.TrimSpace(path)
	if path == "" {
		return false
	}
	info, err := i.stat(path)
	if err != nil || info == nil || info.IsDir() || info.Size() <= 0 {
		return false
	}
	if runtime.GOOS == "windows" || i.goos == "windows" {
		return true
	}
	return info.Mode().Perm()&0o111 != 0
}

func errorForStatus(status Status) error {
	switch status.Error {
	case StatusErrorEnvNotExecutable:
		return errors.New("nxs runtime env command is not executable")
	default:
		return errors.New("nxs runtime command path is not configured")
	}
}

// SandboxBackendStatus 报告原生后端实现及默认依赖；不表示当前策略已经生效。
type SandboxBackendStatus struct {
	Version               int    `json:"version"`
	Platform              string `json:"platform"`
	BackendSupported      bool   `json:"backend_supported"`
	DependenciesAvailable bool   `json:"dependencies_available"`
	UnavailableReason     string `json:"unavailable_reason,omitempty"`
}

// SandboxStatus 只运行配置路径的 --sandbox-status，最多等待五秒、接收 16 KiB。
// 旧 runtime、无效响应及执行失败返回错误，调用方必须展示未知而非推断可用。
func (i *RuntimeInspector) SandboxStatus(ctx context.Context) (*SandboxBackendStatus, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	status, err := i.Ensure()
	if err != nil {
		return nil, err
	}
	bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	path, err := filepath.Abs(status.Path)
	if err != nil {
		return nil, err
	}
	command := exec.CommandContext(bounded, path, "--sandbox-status")
	command.WaitDelay = 250 * time.Millisecond
	output := &sandboxStatusOutput{}
	command.Stdout = output
	command.Stderr = io.Discard
	if err := command.Run(); err != nil {
		if bounded.Err() != nil {
			return nil, bounded.Err()
		}
		if output.exceeded {
			return nil, errors.New("nxs sandbox diagnosis exceeds output limit")
		}
		return nil, errors.New("nxs sandbox diagnosis unavailable")
	}
	return decodeSandboxStatus(output.buffer.Bytes())
}

// sandboxStatusOutput 限制捕获内存；超限后交由命令截止与 WaitDelay 收口。
type sandboxStatusOutput struct {
	buffer   bytes.Buffer
	exceeded bool
}

func (b *sandboxStatusOutput) Write(data []byte) (int, error) {
	if len(data) > 16384-b.buffer.Len() {
		b.exceeded = true
		return 0, errors.New("sandbox diagnostic output too large")
	}
	return b.buffer.Write(data)
}

// decodeSandboxStatus 拒绝缺字段、未知版本及自相矛盾的可用性声明。
func decodeSandboxStatus(data []byte) (*SandboxBackendStatus, error) {
	var wire struct {
		Version      int    `json:"version"`
		Platform     string `json:"platform"`
		Supported    *bool  `json:"backend_supported"`
		Dependencies *bool  `json:"dependencies_available"`
		Reason       string `json:"unavailable_reason"`
	}
	if err := json.Unmarshal(data, &wire); err != nil || wire.Version != 1 || wire.Platform == "" || wire.Supported == nil || wire.Dependencies == nil {
		return nil, errors.New("invalid nxs sandbox diagnosis")
	}
	if (*wire.Dependencies && (!*wire.Supported || wire.Reason != "")) || (!*wire.Dependencies && wire.Reason == "") {
		return nil, errors.New("inconsistent nxs sandbox diagnosis")
	}
	return &SandboxBackendStatus{Version: wire.Version, Platform: wire.Platform, BackendSupported: *wire.Supported, DependenciesAvailable: *wire.Dependencies, UnavailableReason: wire.Reason}, nil
}
