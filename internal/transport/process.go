package transport

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/supervision"
)

const defaultCloseTimeout = 5 * time.Second
const defaultStderrDrainTimeout = 100 * time.Millisecond
const defaultMaxBufferSize = 1024 * 1024
const defaultReadBufferSize = 64 * 1024
const maxStderrLineBytes = 64 * 1024
const diagnosticTextLimit = 2048
const diagnosticTailLimit = 4096
const minimumCommandVersion = "2.0.0"
const claudeCommandPathEnvName = "NEXUS_CLAUDE_COMMAND_PATH"
const skipVersionCheckEnv = "CLAUDE_AGENT_SDK_SKIP_VERSION_CHECK"
const versionCheckTimeout = 2 * time.Second

var commandVersionPattern = regexp.MustCompile(`^([0-9]+\.[0-9]+\.[0-9]+)`)

type processCommandResolver struct {
	goos       string
	getenv     func(string) string
	lookPath   func(string) (string, error)
	fileExists func(string) bool
}

type processCommand struct {
	path       string
	executable string
	prefixArgs []string
}

func (c processCommand) arguments(args []string) []string {
	result := make([]string, 0, len(c.prefixArgs)+len(args))
	result = append(result, c.prefixArgs...)
	return append(result, args...)
}

// ProcessDiagnosticEvent 表示 process bridge 产生的一条诊断事件。
type ProcessDiagnosticEvent struct {
	Component  string
	Event      string
	Attributes map[string]any
}

// ProcessSignal 表示宿主请求的进程生命周期信号。
type ProcessSignal string

const (
	ProcessSignalInterrupt ProcessSignal = "interrupt"
	ProcessSignalTerminate ProcessSignal = "terminate"
	ProcessSignalKill      ProcessSignal = "kill"
)

// ProcessSignalHandler 允许宿主跨 OS 身份边界发送进程信号。
type ProcessSignalHandler func(processID int, signal ProcessSignal) error

// StdoutDecodeError 携带 stdout JSON 解码失败时的现场信息。
type StdoutDecodeError struct {
	Err           error
	StdoutBytes   int
	StdoutPrefix  string
	StdoutSuffix  string
	ProcessExited bool
	ProcessError  string
	StderrTail    string
}

func (e *StdoutDecodeError) Error() string {
	if e == nil {
		return "process: decode stdout JSON message failed"
	}
	detail := fmt.Sprintf(
		"process: decode stdout JSON message failed: %v stdout_bytes=%d stdout_prefix=%q stdout_suffix=%q",
		e.Err,
		e.StdoutBytes,
		e.StdoutPrefix,
		e.StdoutSuffix,
	)
	if e.ProcessExited {
		detail += " process_exited=true"
	}
	if processError := strings.TrimSpace(e.ProcessError); processError != "" {
		detail += " process_error=" + processError
	}
	if stderrTail := strings.TrimSpace(e.StderrTail); stderrTail != "" {
		detail += " stderr_tail=" + stderrTail
	}
	return detail
}

func (e *StdoutDecodeError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// 环境变量继承策略常量；与公开 client.EnvInheritance 一一对应。
const (
	EnvInheritDefault = ""
	EnvInheritMinimal = "minimal"
	EnvInheritNone    = "none"
)

// ProcessConfig 表示子进程传输配置。
type ProcessConfig struct {
	Supervision    supervision.Factory
	CommandPath    string
	CWD            string
	User           string
	MaxBufferSize  int
	Args           []string
	Env            map[string]string
	EnvInheritance string
	UnsetEnv       []string
	// RequireClaudeRestricted makes process admission verify that the selected
	// Claude CLI accepts the native restricted launch contract before the
	// stream-json process is started. It is deliberately separate from the nxs
	// control-wire dialect and is only set by the typed Bridge option.
	RequireClaudeRestricted bool
	// RequireClaudeNativeSandbox makes process admission verify the generated
	// Claude sandbox settings before the stream-json process is started.
	RequireClaudeNativeSandbox bool
	Stderr                     func(string)
	Diagnostics                func(ProcessDiagnosticEvent)
	SignalProcess              ProcessSignalHandler
	ControlWireDialect         ControlWireDialect
}

// ProcessManager 管理 Claude CLI 子进程。
type ProcessManager struct {
	stateMu             sync.RWMutex
	closing             bool
	supervised          *supervision.Process
	supervisedAttempted bool
	supervisedStartErr  error
	config              ProcessConfig
	cmd                 *exec.Cmd
	stdin               io.WriteCloser
	stdout              io.ReadCloser
	stderr              io.ReadCloser
	reader              *bufio.Reader
	writeMu             sync.Mutex
	closeOnce           sync.Once
	closeErr            error // closeOnce 发布的共享结果；重复关闭保留同一失败。
	done                chan struct{}
	waitResult          processWaitResult
	waitMu              sync.Mutex
	stderrWG            sync.WaitGroup
	maxBufferSize       int
	stderrTail          diagnosticTail
}

// NewProcessManager 创建进程管理器。
func NewProcessManager(config ProcessConfig) *ProcessManager {
	return &ProcessManager{
		config:     config,
		done:       make(chan struct{}),
		stderrTail: diagnosticTail{limit: diagnosticTailLimit},
	}
}

func (m *ProcessManager) isClosing() bool {
	m.stateMu.RLock()
	defer m.stateMu.RUnlock()
	return m.closing
}

func (m *ProcessManager) currentCmd() *exec.Cmd {
	m.stateMu.RLock()
	defer m.stateMu.RUnlock()
	return m.cmd
}

func (m *ProcessManager) currentSupervised() (*supervision.Process, error) {
	m.stateMu.RLock()
	defer m.stateMu.RUnlock()
	return m.supervised, m.supervisedStartErr
}

func (m *ProcessManager) currentStdin() io.WriteCloser {
	m.stateMu.RLock()
	defer m.stateMu.RUnlock()
	return m.stdin
}

func (m *ProcessManager) currentReader() (*bufio.Reader, int) {
	m.stateMu.RLock()
	defer m.stateMu.RUnlock()
	return m.reader, m.maxBufferSize
}

func (m *ProcessManager) closeStdoutPipe() {
	m.stateMu.Lock()
	stdout := m.stdout
	m.stdout = nil
	m.stateMu.Unlock()
	if stdout != nil {
		_ = stdout.Close()
	}
}

// StderrTail 返回最近的 stderr 诊断尾部。
func (m *ProcessManager) StderrTail() string {
	if m == nil {
		return ""
	}
	return m.stderrTail.String()
}

// Start 启动子进程。
func (m *ProcessManager) Start(ctx context.Context) (startErr error) {
	m.stateMu.Lock()
	if m.closing {
		m.stateMu.Unlock()
		return errors.New("process: manager closed")
	}
	if m.supervisedAttempted {
		err := m.supervisedStartErr
		m.stateMu.Unlock()
		return err
	}
	if m.config.Supervision != nil {
		m.supervisedAttempted = true
		m.stateMu.Unlock()
		defer func() {
			m.stateMu.Lock()
			m.supervisedStartErr = startErr
			m.stateMu.Unlock()
		}()
		if strings.TrimSpace(m.config.User) != "" || m.config.SignalProcess != nil {
			return errors.New("process: supervision cannot combine with user or signal overrides")
		}
	} else {
		if m.cmd != nil {
			m.stateMu.Unlock()
			return nil
		}
		m.stateMu.Unlock()
	}

	command, err := resolveProcessCommand(m.config.CommandPath)
	if err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	if err := verifyClaudeNativeSandboxSettings(m.config); err != nil {
		return err
	}
	if m.config.RequireClaudeNativeSandbox {
		if err := verifyClaudeNativeSandboxCommand(ctx, command, m.config); err != nil {
			return err
		}
		m.emitDiagnostic("claude_native_sandbox_probe", map[string]any{
			"command_path": command.path,
			"required":     true,
		})
	}
	if m.config.RequireClaudeRestricted {
		if err := verifyClaudeRestrictedCommand(ctx, command, m.config); err != nil {
			return err
		}
		m.emitDiagnostic("claude_restricted_probe", map[string]any{
			"command_path": command.path,
			"required":     true,
		})
	}
	if err := m.checkCommandVersion(ctx, command); err != nil {
		return err
	}
	if m.isClosing() {
		return errors.New("process: manager closed")
	}
	if m.config.Supervision != nil {
		return m.startSupervised(ctx, command)
	}

	cmd := exec.Command(command.executable, command.arguments(m.config.Args)...)
	cmd.Dir = m.config.CWD
	cmd.Env = buildEnvironmentWithPolicy(
		m.config.Env,
		m.config.UnsetEnv,
		m.config.EnvInheritance,
		m.config.CWD,
		m.config.ControlWireDialect,
	)
	if err := applyCommandUser(cmd, m.config.User); err != nil {
		return err
	}
	configureProcessSession(cmd)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("process: create stdin pipe failed: %w", err)
	}

	stdoutReader, stdoutWriter, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		return fmt.Errorf("process: create stdout pipe failed: %w", err)
	}
	cmd.Stdout = stdoutWriter

	stderrReader, stderrWriter, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdoutReader.Close()
		_ = stdoutWriter.Close()
		return fmt.Errorf("process: create stderr pipe failed: %w", err)
	}
	cmd.Stderr = stderrWriter

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdoutReader.Close()
		_ = stdoutWriter.Close()
		_ = stderrReader.Close()
		_ = stderrWriter.Close()
		return fmt.Errorf("process: start command failed: %w", err)
	}
	processSession, sessionErr := startedProcessSession(cmd)
	if sessionErr != nil {
		// 未能建立独立的进程清理边界时，不能继续把 runtime 当作已受理；
		// 先关闭父侧管道并终止主进程，再把边界错误交给调用方核对。
		_ = stdin.Close()
		_ = stdoutReader.Close()
		_ = stdoutWriter.Close()
		_ = stderrReader.Close()
		_ = stderrWriter.Close()
		return errors.Join(
			fmt.Errorf("process: establish descendant cleanup boundary failed: %w", sessionErr),
			m.abortStartedProcess(cmd, processSession),
		)
	}
	if err := ctx.Err(); err != nil {
		_ = stdin.Close()
		_ = stdoutReader.Close()
		_ = stdoutWriter.Close()
		_ = stderrReader.Close()
		_ = stderrWriter.Close()
		return errors.Join(err, m.abortStartedProcess(cmd, processSession))
	}
	attributes := map[string]any{
		"command_path": command.path,
		"cwd":          m.config.CWD,
		"pid":          cmd.Process.Pid,
		"args":         RedactDiagnosticArgs(m.config.Args),
	}
	if !strings.EqualFold(command.path, command.executable) {
		attributes["launcher_path"] = command.executable
	}
	m.emitDiagnostic("process_start", attributes)

	if err := stdoutWriter.Close(); err != nil {
		_ = stdin.Close()
		_ = stdoutReader.Close()
		_ = stderrReader.Close()
		_ = stderrWriter.Close()
		return errors.Join(
			fmt.Errorf("process: close parent stdout writer failed: %w", err),
			m.abortStartedProcess(cmd, processSession),
		)
	}
	if err := stderrWriter.Close(); err != nil {
		_ = stdin.Close()
		_ = stdoutReader.Close()
		_ = stderrReader.Close()
		return errors.Join(
			fmt.Errorf("process: close parent stderr writer failed: %w", err),
			m.abortStartedProcess(cmd, processSession),
		)
	}

	maxBuffer := m.config.MaxBufferSize
	if maxBuffer <= 0 {
		maxBuffer = defaultMaxBufferSize
	}

	m.stateMu.Lock()
	if m.closing {
		m.stateMu.Unlock()
		_ = stdin.Close()
		_ = stdoutReader.Close()
		_ = stderrReader.Close()
		return errors.Join(errors.New("process: manager closed during start"), m.abortStartedProcess(cmd, processSession))
	}
	m.cmd = cmd
	m.stdin = stdin
	m.stdout = stdoutReader
	m.reader = bufio.NewReaderSize(stdoutReader, defaultReadBufferSize)
	m.maxBufferSize = maxBuffer
	m.stderr = stderrReader
	m.stateMu.Unlock()

	m.stderrWG.Add(1)
	go m.readStderr(stderrReader)

	go func() {
		defer close(m.done)
		status := cmd.Wait()
		cleanup := m.cleanupProcessSession(processSession)
		if _, exited := status.(*exec.ExitError); status != nil && !exited {
			cleanup, status = errors.Join(status, cleanup), nil
		}
		result := processWaitResult{status: status, cleanup: cleanup}
		m.setWaitResult(result)
		m.waitForStderrReader()
		stderrTail := strings.TrimSpace(m.stderrTail.String())
		attributes := map[string]any{"pid": cmd.Process.Pid}
		if normalizedErr := result.diagnostic(stderrTail, nil); normalizedErr != nil {
			attributes["error"] = normalizedErr.Error()
		}
		if stderrTail != "" {
			attributes["stderr_tail"] = stderrTail
		}
		m.emitDiagnostic("process_exit", attributes)
	}()

	return nil
}

// cleanupProcessSession 将平台或宿主清理失败传到 Wait/Close，不能只写诊断。
func (m *ProcessManager) cleanupProcessSession(session processSession) error {
	var callbackErr error
	if m.config.SignalProcess != nil && session.id() > 1 {
		callbackErr = m.config.SignalProcess(session.id(), ProcessSignalKill)
		// Unix 的宿主信号回调可能跨越用户身份边界，Bridge 不能再自行枚举
		// 或杀进程。Windows Job Object 则是本地已建立的独立清理边界，
		// 即使宿主回调只终止主进程，也必须继续收口其后代。
		if !session.hasDirectCleanup() {
			if callbackErr != nil {
				m.emitDiagnostic("process_descendant_cleanup_error", map[string]any{
					"session_id": session.id(),
					"error":      callbackErr.Error(),
				})
				return &ProcessCleanupError{SessionID: session.id(), Err: callbackErr}
			}
			return nil
		}
	}
	terminated, err := session.cleanup()
	err = errors.Join(callbackErr, err)
	if terminated > 0 && err == nil {
		m.emitDiagnostic("process_descendants_terminated", map[string]any{
			"session_id":       session.id(),
			"terminated_count": terminated,
		})
	}
	if err != nil {
		m.emitDiagnostic("process_descendant_cleanup_error", map[string]any{
			"session_id": session.id(),
			"error":      err.Error(),
		})
		return &ProcessCleanupError{SessionID: session.id(), Err: err}
	}
	return nil
}

// ReadJSON 读取下一条 JSON 消息。
func (m *ProcessManager) ReadJSON() (map[string]any, error) {
	reader, maxBufferSize := m.currentReader()
	if reader == nil {
		return nil, errors.New("process: manager not started")
	}

	for {
		line, err := readJSONLine(reader, maxBufferSize)
		if err != nil {
			if errors.Is(err, io.EOF) {
				m.closeStdoutPipe()
			}
			return nil, err
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}

		// 中文注释：CLI 在某些平台会把调试输出写到 stdout，这些非 JSON 行需要跳过，
		// 否则会污染协议流并导致后续真实消息无法解析。
		if line[0] != '{' {
			continue
		}

		decoder := json.NewDecoder(bytes.NewReader(line))
		decoder.UseNumber()

		var payload map[string]any
		if err := decoder.Decode(&payload); err != nil {
			return nil, m.newStdoutDecodeError(err, line)
		}
		return payload, nil
	}
}

// WriteJSON 写入一条 JSON 消息。
func (m *ProcessManager) WriteJSON(payload any) error {
	m.writeMu.Lock()
	defer m.writeMu.Unlock()

	stdin := m.currentStdin()
	if stdin == nil {
		return errors.New("process: stdin unavailable")
	}
	if processExited, processError := m.processExitSnapshot(); processExited {
		if processError = strings.TrimSpace(processError); processError != "" {
			return fmt.Errorf("process: cannot write to exited process: %s", processError)
		}
		return errors.New("process: cannot write to exited process")
	}

	data, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("process: marshal payload failed: %w", err)
	}

	if _, err := stdin.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("process: write payload failed: %w", err)
	}
	return nil
}

// EndInput 主动关闭 stdin；不等待写锁，避免 WriteJSON 卡在满管道时阻塞 Close 终止子进程。
func (m *ProcessManager) EndInput() error {
	m.stateMu.Lock()
	stdin := m.stdin
	m.stdin = nil
	m.stateMu.Unlock()

	if stdin == nil {
		return nil
	}
	if err := stdin.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
		return fmt.Errorf("process: close stdin failed: %w", err)
	}
	return nil
}

// Interrupt 发送中断信号。
func (m *ProcessManager) Interrupt() error {
	// 监督路径不按裸 PID 发信号；client 复用已有的 round control 中断协议。
	if m.config.Supervision != nil {
		return ErrInterruptUnsupported
	}
	cmd := m.currentCmd()
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	return m.signalProcess(cmd.Process, ProcessSignalInterrupt)
}

func processInterruptSignal(goos string) (os.Signal, error) {
	if goos == "windows" {
		return nil, ErrInterruptUnsupported
	}
	return os.Interrupt, nil
}

func signalProcess(process *os.Process, signal ProcessSignal) error {
	if process == nil {
		return nil
	}
	switch signal {
	case ProcessSignalInterrupt:
		value, err := processInterruptSignal(runtime.GOOS)
		if err != nil {
			return err
		}
		return process.Signal(value)
	case ProcessSignalTerminate:
		if runtime.GOOS == "windows" {
			return process.Kill()
		}
		return process.Signal(syscall.SIGTERM)
	case ProcessSignalKill:
		return process.Kill()
	default:
		return fmt.Errorf("process: unsupported process signal %q", signal)
	}
}

func (m *ProcessManager) signalProcess(process *os.Process, signal ProcessSignal) error {
	if process == nil {
		return nil
	}
	if m.config.SignalProcess != nil {
		return m.config.SignalProcess(process.Pid, signal)
	}
	return signalProcess(process, signal)
}

func (m *ProcessManager) abortStartedProcess(cmd *exec.Cmd, session processSession) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	killErr := m.killStartedProcess(cmd.Process)
	if killErr != nil && !errors.Is(killErr, os.ErrProcessDone) && !errors.Is(killErr, syscall.ESRCH) {
		m.emitDiagnostic("process_kill_error", map[string]any{
			"pid":   cmd.Process.Pid,
			"error": killErr.Error(),
		})
		// 主进程 kill 失败时仍立即尝试清理已建立的后代边界，并保留 ProcessCleanupError。
		cleanupErr := m.cleanupProcessSession(session)
		go func() {
			_ = cmd.Wait()
			_ = m.cleanupProcessSession(session)
		}()
		return &ProcessCleanupError{
			SessionID: session.id(),
			Err:       errors.Join(fmt.Errorf("process: kill started command failed: %w", killErr), cleanupErr),
		}
	}
	_ = cmd.Wait()
	return m.cleanupProcessSession(session)
}

func (m *ProcessManager) killStartedProcess(process *os.Process) error {
	err := m.signalProcess(process, ProcessSignalKill)
	if err == nil || m.config.SignalProcess == nil {
		return err
	}
	if fallbackErr := signalProcess(process, ProcessSignalKill); fallbackErr != nil {
		return errors.Join(err, fallbackErr)
	}
	return nil
}

func applyCommandUser(cmd *exec.Cmd, userName string) error {
	if strings.TrimSpace(userName) == "" {
		return nil
	}
	if !commandCredentialSupported() {
		return fmt.Errorf("process: setting subprocess user is not supported on this platform")
	}

	resolvedUser, err := user.Lookup(userName)
	if err != nil {
		return fmt.Errorf("process: lookup user %q failed: %w", userName, err)
	}

	uid, err := strconv.ParseUint(resolvedUser.Uid, 10, 32)
	if err != nil {
		return fmt.Errorf("process: parse user %q uid failed: %w", userName, err)
	}
	gid, err := strconv.ParseUint(resolvedUser.Gid, 10, 32)
	if err != nil {
		return fmt.Errorf("process: parse user %q gid failed: %w", userName, err)
	}

	return setCommandCredential(cmd, uid, gid)
}

func commandCredentialSupported() bool {
	credentialField, ok := commandCredentialField(&syscall.SysProcAttr{})
	return ok && credentialField.Kind() == reflect.Pointer && credentialField.Type().Elem().Kind() == reflect.Struct
}

func setCommandCredential(cmd *exec.Cmd, uid uint64, gid uint64) error {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	credentialField, ok := commandCredentialField(cmd.SysProcAttr)
	if !ok {
		return fmt.Errorf("process: setting subprocess user is not supported on this platform")
	}

	credential := reflect.New(credentialField.Type().Elem())
	if !setUnsignedStructField(credential.Elem(), "Uid", uid) {
		return fmt.Errorf("process: setting subprocess uid is not supported on this platform")
	}
	if !setUnsignedStructField(credential.Elem(), "Gid", gid) {
		return fmt.Errorf("process: setting subprocess gid is not supported on this platform")
	}
	credentialField.Set(credential)
	return nil
}

func commandCredentialField(attributes *syscall.SysProcAttr) (reflect.Value, bool) {
	if attributes == nil {
		return reflect.Value{}, false
	}
	value := reflect.ValueOf(attributes).Elem()
	field := value.FieldByName("Credential")
	if !field.IsValid() || !field.CanSet() {
		return reflect.Value{}, false
	}
	return field, true
}

func setUnsignedStructField(value reflect.Value, name string, number uint64) bool {
	field := value.FieldByName(name)
	if !field.IsValid() || !field.CanSet() {
		return false
	}
	switch field.Kind() {
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		if field.OverflowUint(number) {
			return false
		}
		field.SetUint(number)
		return true
	default:
		return false
	}
}

func resolveProcessCommand(commandPath string) (processCommand, error) {
	return resolveProcessCommandWith(commandPath, defaultProcessCommandResolver())
}

func resolveProcessCommandWith(
	commandPath string,
	resolver processCommandResolver,
) (processCommand, error) {
	resolver = normalizeProcessCommandResolver(resolver)
	resolvedPath, err := resolveCommandPathWith(commandPath, resolver)
	if err != nil {
		return processCommand{}, err
	}
	command := processCommand{
		path:       resolvedPath,
		executable: resolvedPath,
	}
	if resolver.goos != "windows" {
		return command, nil
	}

	scriptPath := resolvedPath
	switch strings.ToLower(filepath.Ext(resolvedPath)) {
	case ".cmd", ".bat":
		// 批处理会通过 cmd.exe 再解释 SDK 参数，无法安全承载 prompt、JSON
		// 与路径中的 shell 元字符。标准 npm 安装同时提供同名 PowerShell
		// shim；只允许转到这个无二次 shell 解析的入口。
		scriptPath = strings.TrimSuffix(resolvedPath, filepath.Ext(resolvedPath)) + ".ps1"
		if !resolver.fileExists(scriptPath) {
			return processCommand{}, fmt.Errorf(
				"process: Windows batch cli shim %q cannot safely receive SDK arguments; install or configure sibling PowerShell shim %q or a native executable",
				resolvedPath,
				scriptPath,
			)
		}
	case ".ps1":
	default:
		return command, nil
	}

	for _, name := range []string{"pwsh.exe", "pwsh", "powershell.exe", "powershell"} {
		launcherPath, err := resolver.lookPath(name)
		launcherPath = strings.TrimSpace(launcherPath)
		if err != nil || launcherPath == "" {
			continue
		}
		command.executable = launcherPath
		command.prefixArgs = []string{
			"-NoProfile",
			"-NonInteractive",
			"-ExecutionPolicy",
			"Bypass",
			"-File",
			scriptPath,
		}
		return command, nil
	}
	return processCommand{}, fmt.Errorf(
		"process: PowerShell launcher for cli script %q not found: %w",
		scriptPath,
		exec.ErrNotFound,
	)
}

func defaultProcessCommandResolver() processCommandResolver {
	return processCommandResolver{
		goos:     runtime.GOOS,
		getenv:   os.Getenv,
		lookPath: exec.LookPath,
		fileExists: func(path string) bool {
			info, err := os.Stat(path)
			return err == nil && !info.IsDir()
		},
	}
}

func resolveCommandPathWith(commandPath string, resolver processCommandResolver) (string, error) {
	commandPath = strings.TrimSpace(commandPath)
	if commandPath != "" {
		return commandPath, nil
	}

	resolver = normalizeProcessCommandResolver(resolver)
	if override := strings.TrimSpace(resolver.getenv(claudeCommandPathEnvName)); override != "" {
		return override, nil
	}
	names := commandNames(resolver.goos)
	for _, name := range names {
		if path, err := resolver.lookPath(name); err == nil && strings.TrimSpace(path) != "" {
			return path, nil
		}
	}
	for _, candidate := range knownCommandPaths(resolver.goos, resolver.getenv) {
		if resolver.fileExists(candidate) {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("process: cli executable %q not found: %w", strings.Join(names, "|"), exec.ErrNotFound)
}

func normalizeProcessCommandResolver(resolver processCommandResolver) processCommandResolver {
	if strings.TrimSpace(resolver.goos) == "" {
		resolver.goos = runtime.GOOS
	}
	if resolver.getenv == nil {
		resolver.getenv = os.Getenv
	}
	if resolver.lookPath == nil {
		resolver.lookPath = exec.LookPath
	}
	if resolver.fileExists == nil {
		resolver.fileExists = func(path string) bool {
			info, err := os.Stat(path)
			return err == nil && !info.IsDir()
		}
	}
	return resolver
}

func commandNames(goos string) []string {
	if goos == "windows" {
		// PowerShell shim 保留 argv 边界；批处理只能作为同名 ps1 的发现线索。
		return []string{"claude.exe", "claude.ps1", "claude.cmd", "claude"}
	}
	return []string{"claude"}
}

func knownCommandPaths(goos string, getenv func(string) string) []string {
	if goos == "windows" {
		return knownWindowsCommandPaths(getenv)
	}

	home := strings.TrimSpace(getenv("HOME"))
	if home == "" {
		if homeDir, err := os.UserHomeDir(); err == nil {
			home = homeDir
		}
	}
	name := commandNames(goos)[0]
	paths := make([]string, 0, 6)
	if home != "" {
		paths = append(paths, filepath.Join(home, ".npm-global", "bin", name))
	}
	paths = append(paths,
		filepath.Join(string(filepath.Separator), "usr", "local", "bin", name),
	)
	if home != "" {
		paths = append(paths,
			filepath.Join(home, ".local", "bin", name),
			filepath.Join(home, "node_modules", ".bin", name),
			filepath.Join(home, ".yarn", "bin", name),
			filepath.Join(home, ".claude", "local", name),
		)
	}
	return compactCommandPaths(paths)
}

func knownWindowsCommandPaths(getenv func(string) string) []string {
	paths := []string{}
	if appData := strings.TrimSpace(getenv("APPDATA")); appData != "" {
		paths = appendCommandNames(paths, filepath.Join(appData, "npm"), "windows")
	}
	if userProfile := strings.TrimSpace(getenv("USERPROFILE")); userProfile != "" {
		paths = appendCommandNames(paths, filepath.Join(userProfile, ".local", "bin"), "windows")
		paths = appendCommandNames(paths, filepath.Join(userProfile, ".claude", "local"), "windows")
		paths = appendCommandNames(paths, filepath.Join(userProfile, "node_modules", ".bin"), "windows")
	}
	return compactCommandPaths(paths)
}

func appendCommandNames(paths []string, dir string, goos string) []string {
	for _, name := range commandNames(goos) {
		paths = append(paths, filepath.Join(dir, name))
	}
	return paths
}

func compactCommandPaths(paths []string) []string {
	seen := map[string]struct{}{}
	result := make([]string, 0, len(paths))
	for _, path := range paths {
		normalized := strings.TrimSpace(path)
		if normalized == "" {
			continue
		}
		key := strings.ToLower(filepath.Clean(normalized))
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, normalized)
	}
	return result
}

func (m *ProcessManager) checkCommandVersion(parent context.Context, command processCommand) error {
	if !m.shouldCheckCommandVersion() {
		return nil
	}
	ctx, cancel := context.WithTimeout(parent, versionCheckTimeout)
	defer cancel()

	probe := exec.Command(command.executable, command.arguments([]string{"-v"})...)
	probe.Dir = m.config.CWD
	probe.Env = buildClaudeRestrictedProbeEnvironment(m.config.Env, m.config.CWD, m.config.ControlWireDialect)
	if err := applyCommandUser(probe, m.config.User); err != nil {
		return nil
	}
	var output limitedProbeBuffer
	output.limit = claudeRestrictedProbeLimit
	probe.Stdout, probe.Stderr = &output, io.Discard
	if err := runConfiguredProbe(ctx, probe, m.config, supervision.VersionProbe); err != nil {
		// 传统版本检查的普通退出/超时仅为提示；但监督失败、后代清理失败与调用方主动取消不能被吞掉。
		var cleanupErr *ProcessCleanupError
		if m.config.Supervision != nil || errors.As(err, &cleanupErr) || parent.Err() != nil {
			return err
		}
		return nil
	}
	m.emitUnsupportedCommandVersionDiagnostic(command.path, output.String())
	return nil
}

func (m *ProcessManager) shouldCheckCommandVersion() bool {
	if versionCheckSkipped() {
		return false
	}
	if m != nil && m.config.ControlWireDialect == ControlWireDialectNXS {
		return false
	}
	return true
}

func (m *ProcessManager) emitUnsupportedCommandVersionDiagnostic(commandPath, output string) {
	version, ok := parseCommandVersion(output)
	if !ok || compareSemanticVersion(version, minimumCommandVersion) >= 0 {
		return
	}
	m.emitDiagnostic("cli_version_unsupported", map[string]any{
		"command_path":     commandPath,
		"version":          version,
		"minimum_version":  minimumCommandVersion,
		"version_check_ms": versionCheckTimeout.Milliseconds(),
	})
}

func versionCheckSkipped() bool {
	value := strings.ToLower(strings.TrimSpace(os.Getenv(skipVersionCheckEnv)))
	switch value {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func parseCommandVersion(output string) (string, bool) {
	output = strings.TrimSpace(output)
	match := commandVersionPattern.FindStringSubmatch(output)
	if len(match) != 2 {
		return "", false
	}
	return match[1], true
}

func compareSemanticVersion(left string, right string) int {
	leftParts := semanticVersionParts(left)
	rightParts := semanticVersionParts(right)
	for index := 0; index < 3; index++ {
		if leftParts[index] < rightParts[index] {
			return -1
		}
		if leftParts[index] > rightParts[index] {
			return 1
		}
	}
	return 0
}

func semanticVersionParts(version string) [3]int {
	var parts [3]int
	for index, segment := range strings.Split(version, ".") {
		if index >= len(parts) {
			break
		}
		value, err := strconv.Atoi(segment)
		if err != nil {
			continue
		}
		parts[index] = value
	}
	return parts
}

// Wait 等待进程结束。
func (m *ProcessManager) Wait() error {
	cmd := m.currentCmd()
	supervised, supervisedStartErr := m.currentSupervised()
	if cmd == nil && supervised == nil {
		return supervisedStartErr
	}
	if supervisedStartErr != nil {
		return supervisedStartErr
	}

	<-m.done
	// 不在 Wait 中提前关闭 stdout，避免并发 ReadJSON 尚未排空缓冲区时被截断。
	m.waitForStderrReader()
	return m.processResult().diagnostic(m.stderrTail.String(), nil)
}

// Close 关闭进程。
func (m *ProcessManager) Close() error {
	var closeErr error
	m.closeOnce.Do(func() {
		defer func() { m.closeErr = closeErr }()
		m.stateMu.Lock()
		m.closing = true
		cmd := m.cmd
		supervised := m.supervised
		supervisedStartErr := m.supervisedStartErr
		m.stateMu.Unlock()

		_ = m.EndInput()
		if supervised != nil {
			closeErr = m.closeSupervised()
			return
		}
		if supervisedStartErr != nil {
			closeErr = supervisedStartErr
			return
		}

		if cmd == nil || cmd.Process == nil {
			m.closeOutputPipes()
			return
		}

		forcedExit := false
		if !m.waitForDone(defaultCloseTimeout) {
			m.emitDiagnostic("process_close_timeout_terminate", map[string]any{
				"pid":        cmd.Process.Pid,
				"timeout_ms": defaultCloseTimeout.Milliseconds(),
			})
			forcedExit = true
			if err := m.signalProcess(cmd.Process, ProcessSignalTerminate); err != nil {
				m.emitDiagnostic("process_terminate_error", map[string]any{
					"pid":   cmd.Process.Pid,
					"error": err.Error(),
				})
			}
			if !m.waitForDone(defaultCloseTimeout) {
				m.emitDiagnostic("process_terminate_timeout_kill", map[string]any{
					"pid":        cmd.Process.Pid,
					"timeout_ms": defaultCloseTimeout.Milliseconds(),
				})
				if err := m.signalProcess(cmd.Process, ProcessSignalKill); err != nil &&
					!errors.Is(err, os.ErrProcessDone) && !errors.Is(err, syscall.ESRCH) {
					m.emitDiagnostic("process_kill_error", map[string]any{
						"pid":   cmd.Process.Pid,
						"error": err.Error(),
					})
					closeErr = errors.Join(closeErr, &ProcessCleanupError{
						SessionID: cmd.Process.Pid,
						Err:       fmt.Errorf("process: kill failed: %w", err),
					})
				} else {
					<-m.done
				}
			}
		}

		m.closeOutputPipes()
		m.waitForStderrReader()
		result := m.processResult()
		if forcedExit {
			closeErr = errors.Join(closeErr, result.cleanup)
		} else {
			closeErr = result.diagnostic(m.stderrTail.String(), closeErr)
		}
	})
	return m.closeErr
}

func (m *ProcessManager) closeOutputPipes() {
	m.stateMu.Lock()
	stdout := m.stdout
	m.stdout = nil
	stderr := m.stderr
	m.stderr = nil
	m.stateMu.Unlock()

	if stdout != nil {
		_ = stdout.Close()
	}
	if stderr != nil {
		m.closeFileWithTimeout("stderr", stderr, defaultStderrDrainTimeout)
	}
}

func (m *ProcessManager) closeFileWithTimeout(name string, file io.Closer, timeout time.Duration) {
	if file == nil {
		return
	}
	done := make(chan struct{})
	go func() {
		_ = file.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
		m.emitDiagnostic("pipe_close_timeout", map[string]any{
			"name":       name,
			"timeout_ms": timeout.Milliseconds(),
		})
	}
}

func (m *ProcessManager) waitForStderrReader() {
	done := make(chan struct{})
	go func() {
		m.stderrWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(defaultStderrDrainTimeout):
		m.emitDiagnostic("stderr_drain_timeout", map[string]any{
			"timeout_ms": defaultStderrDrainTimeout.Milliseconds(),
		})
	}
}

func (m *ProcessManager) waitForDone(timeout time.Duration) bool {
	select {
	case <-m.done:
		return true
	case <-time.After(timeout):
		return false
	}
}

func (m *ProcessManager) readStderr(stderr io.Reader) {
	defer m.stderrWG.Done()
	if stderr == nil {
		return
	}

	reader := bufio.NewReaderSize(stderr, 16*1024)
	for {
		line, err := readBoundedLine(reader, maxStderrLineBytes)
		line = strings.TrimSpace(line)
		if line != "" {
			m.stderrTail.Append(line)
			if m.config.Stderr != nil {
				m.config.Stderr(line)
			}
		}

		if err != nil {
			if errors.Is(err, io.EOF) || isClosedReadError(err) {
				return
			}
			m.emitDiagnostic("stderr_read_error", map[string]any{
				"error": err.Error(),
			})
			return
		}
	}
}

// readBoundedLine 按行读取 stderr，单行超过 limit 时丢弃剩余字节直到换行或 EOF，避免无换行大输出耗尽内存。
func readBoundedLine(reader *bufio.Reader, limit int) (string, error) {
	var buf []byte
	for {
		fragment, err := reader.ReadSlice('\n')
		if len(buf) == 0 && !errors.Is(err, bufio.ErrBufferFull) {
			if limit >= 0 && len(fragment) > limit {
				fragment = fragment[:limit]
			}
			return string(fragment), err
		}
		if len(fragment) > 0 && len(buf) < limit {
			take := limit - len(buf)
			if len(fragment) < take {
				take = len(fragment)
			}
			buf = append(buf, fragment[:take]...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return string(buf), err
	}
}

func (m *ProcessManager) setWaitResult(result processWaitResult) {
	m.waitMu.Lock()
	defer m.waitMu.Unlock()
	m.waitResult = result
}

func (m *ProcessManager) processResult() processWaitResult {
	m.waitMu.Lock()
	defer m.waitMu.Unlock()
	return m.waitResult
}

func (m *ProcessManager) newStdoutDecodeError(err error, line []byte) error {
	processExited, processError := m.processExitSnapshot()
	diagnosticErr := &StdoutDecodeError{
		Err:           err,
		StdoutBytes:   len(line),
		StdoutPrefix:  diagnosticPreview(line, false),
		StdoutSuffix:  diagnosticPreview(line, true),
		ProcessExited: processExited,
		ProcessError:  processError,
		StderrTail:    m.stderrTail.String(),
	}
	m.emitDiagnostic("stdout_decode_error", map[string]any{
		"error":          err.Error(),
		"stdout_bytes":   diagnosticErr.StdoutBytes,
		"stdout_prefix":  diagnosticErr.StdoutPrefix,
		"stdout_suffix":  diagnosticErr.StdoutSuffix,
		"process_exited": diagnosticErr.ProcessExited,
		"process_error":  diagnosticErr.ProcessError,
		"stderr_tail":    diagnosticErr.StderrTail,
	})
	return diagnosticErr
}

func (m *ProcessManager) processExitSnapshot() (bool, string) {
	select {
	case <-m.done:
		if err := m.processResult().diagnostic("", nil); err != nil {
			return true, err.Error()
		}
		return true, ""
	default:
		return false, ""
	}
}

func (m *ProcessManager) emitDiagnostic(event string, attributes map[string]any) {
	if m.config.Diagnostics == nil {
		return
	}
	copied := map[string]any{}
	for key, value := range attributes {
		if strings.TrimSpace(key) == "" {
			continue
		}
		copied[key] = value
	}
	m.config.Diagnostics(ProcessDiagnosticEvent{
		Component:  "bridge.process",
		Event:      event,
		Attributes: copied,
	})
}

func buildEnvironment(overrides map[string]string, cwd string, dialect ControlWireDialect) []string {
	return buildEnvironmentWithPolicy(overrides, nil, EnvInheritDefault, cwd, dialect)
}

func buildEnvironmentWithPolicy(
	overrides map[string]string,
	unset []string,
	inheritance string,
	cwd string,
	dialect ControlWireDialect,
) []string {
	return buildEnvironmentForPlatformWithPolicy(os.Environ(), overrides, unset, inheritance, cwd, dialect, runtime.GOOS)
}

type processEnvironmentEntry struct {
	key   string
	value string
}

func buildEnvironmentForPlatform(
	baseEnvironment []string,
	overrides map[string]string,
	cwd string,
	dialect ControlWireDialect,
	platform string,
) []string {
	return buildEnvironmentForPlatformWithPolicy(baseEnvironment, overrides, nil, EnvInheritDefault, cwd, dialect, platform)
}

func buildEnvironmentForPlatformWithPolicy(
	baseEnvironment []string,
	overrides map[string]string,
	unset []string,
	inheritance string,
	cwd string,
	dialect ControlWireDialect,
	platform string,
) []string {
	environment := map[string]processEnvironmentEntry{}
	setEnvironment := func(key string, value string) {
		environment[processEnvironmentKey(key, platform)] = processEnvironmentEntry{key: key, value: value}
	}
	deleteEnvironment := func(key string) {
		delete(environment, processEnvironmentKey(key, platform))
	}

	if inheritance != EnvInheritNone {
		for _, entry := range baseEnvironment {
			key, value, ok := splitProcessEnvironmentEntry(entry)
			if !ok {
				continue
			}
			// The Bridge is also usable without Nexus. Never let a standalone
			// caller accidentally lend the child process credentials inherited
			// from the host shell. Explicit typed overrides are applied below and
			// remain the only way to project the selected Provider credential.
			if inheritedProcessEnvironmentSecretKey(key) {
				continue
			}
			normalizedKey := processEnvironmentKey(key, platform)
			if normalizedKey == processEnvironmentKey("CLAUDECODE", platform) ||
				normalizedKey == processEnvironmentKey("TRACEPARENT", platform) ||
				normalizedKey == processEnvironmentKey("TRACESTATE", platform) {
				continue
			}
			if inheritance == EnvInheritMinimal && !minimalInheritedEnvironmentKey(key, platform) {
				continue
			}
			setEnvironment(key, value)
		}
	}

	if dialect == ControlWireDialectNXS {
		setEnvironment("NEXUS_ENTRYPOINT", "sdk-go")
		// 宿主可能是 cc 会话，剥掉继承的 cc 入口标记，避免误导下游诊断。
		deleteEnvironment("CLAUDE_CODE_ENTRYPOINT")
	} else {
		// cc 方言：CLAUDE_* 是 Claude Code CLI 的契约变量，保持原名。
		setEnvironment("CLAUDE_CODE_ENTRYPOINT", "sdk-go")
		setEnvironment("CLAUDE_AGENT_SDK_VERSION", "dev")
	}
	if cwd != "" {
		setEnvironment("PWD", cwd)
	}
	// 先按 UnsetEnv 真正移除继承变量，再应用显式 overrides（确保显式 Env 优先）。
	for _, key := range unset {
		if trimmed := strings.TrimSpace(key); trimmed != "" {
			deleteEnvironment(trimmed)
		}
	}
	for _, entry := range selectProcessEnvironmentOverrides(overrides, platform) {
		setEnvironment(entry.key, entry.value)
	}

	results := make([]string, 0, len(environment))
	keys := make([]string, 0, len(environment))
	for key := range environment {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		entry := environment[key]
		results = append(results, fmt.Sprintf("%s=%s", entry.key, entry.value))
	}
	return results
}

// minimalInheritedEnvironmentKey 返回 EnvInheritMinimal 模式下允许从宿主继承的 OS 基础变量。
func minimalInheritedEnvironmentKey(key string, platform string) bool {
	normalized := strings.ToUpper(strings.TrimSpace(key))
	if normalized == "" {
		return false
	}
	if platform == "windows" {
		switch normalized {
		case "PATH", "PATHEXT", "COMSPEC", "SYSTEMROOT", "SYSTEMDRIVE", "WINDIR", "OS",
			"USERPROFILE", "HOMEDRIVE", "HOMEPATH", "APPDATA", "LOCALAPPDATA",
			"PROGRAMDATA", "PROGRAMFILES", "PROGRAMFILES(X86)",
			"COMMONPROGRAMFILES", "COMMONPROGRAMFILES(X86)",
			"TEMP", "TMP", "USERNAME", "USERDOMAIN", "COMPUTERNAME",
			"NUMBER_OF_PROCESSORS", "PROCESSOR_ARCHITECTURE",
			"SSL_CERT_FILE", "SSL_CERT_DIR", "LANG", "TZ":
			return true
		default:
			return false
		}
	}
	if strings.HasPrefix(normalized, "LC_") {
		return true
	}
	switch normalized {
	case "PATH", "HOME", "USER", "LOGNAME", "SHELL", "TERM", "COLORTERM",
		"TMPDIR", "LANG", "TZ", "SSL_CERT_FILE", "SSL_CERT_DIR":
		return true
	default:
		return false
	}
}

// RedactDiagnosticArgs 在发出 process_start 诊断事件前脱敏敏感参数值，
// 防止 system prompt、settings JSON、MCP 配置或目录路径进入日志。
func RedactDiagnosticArgs(args []string) []string {
	if len(args) == 0 {
		return nil
	}
	result := make([]string, 0, len(args))
	for index := 0; index < len(args); index++ {
		arg := args[index]
		flagName := strings.TrimSpace(arg)
		hasInline := false
		if eq := strings.Index(flagName, "="); eq >= 0 {
			flagName = strings.TrimSpace(flagName[:eq])
			hasInline = true
		}
		if DiagnosticArgValueShouldBeRedacted(flagName) {
			if hasInline {
				result = append(result, flagName+"=<redacted>")
				continue
			}
			result = append(result, arg)
			if index+1 < len(args) {
				result = append(result, "<redacted>")
				index++
			}
			continue
		}
		result = append(result, arg)
	}
	return result
}

// DiagnosticArgValueShouldBeRedacted 是启动参数脱敏名单的唯一来源，供快照与诊断共用。
func DiagnosticArgValueShouldBeRedacted(flag string) bool {
	flag = strings.TrimSpace(flag)
	switch flag {
	case "--system-prompt",
		"--append-system-prompt",
		"--system-prompt-file",
		"--append-system-prompt-file",
		"--settings",
		"--mcp-config",
		"--json-schema",
		"--add-dir",
		"--debug-file":
		return true
	default:
		return false
	}
}

// inheritedProcessEnvironmentSecretKey identifies environment names that are
// commonly used for Provider credentials, bearer tokens, private material,
// cookies, or proxy authentication. The match is intentionally conservative:
// PATH, HOME, runtime identity, and ordinary configuration variables remain
// inherited, while an explicit Options.Env override is still applied after
// this filter and can therefore carry the host-resolved credential.
func inheritedProcessEnvironmentSecretKey(key string) bool {
	normalized := strings.ToUpper(strings.TrimSpace(key))
	if normalized == "" {
		return true
	}
	for _, marker := range []string{
		"_API_KEY",
		"_AUTH_TOKEN",
		"_ACCESS_TOKEN",
		"_TOKEN",
		"_SECRET",
		"_PASSWORD",
		"_PASS",
		"_CREDENTIAL",
		"_PRIVATE_KEY",
		"AUTHORIZATION",
		"COOKIE",
		"SSH_AUTH_SOCK",
		"HTTP_PROXY",
		"HTTPS_PROXY",
		"ALL_PROXY",
		"NO_PROXY",
	} {
		if strings.Contains(normalized, marker) {
			return true
		}
	}
	return false
}

func processEnvironmentKey(key string, platform string) string {
	if platform == "windows" {
		return strings.ToUpper(key)
	}
	return key
}

func splitProcessEnvironmentEntry(entry string) (string, string, bool) {
	separatorStart := 0
	if strings.HasPrefix(entry, "=") {
		// Windows 的隐藏盘符当前目录键形如 =C:=C:\work；首个等号属于键。
		separatorStart = 1
	}
	separator := strings.Index(entry[separatorStart:], "=")
	if separator < 0 {
		return "", "", false
	}
	separator += separatorStart
	key := entry[:separator]
	if strings.TrimSpace(key) == "" {
		return "", "", false
	}
	return key, entry[separator+1:], true
}

func selectProcessEnvironmentOverrides(overrides map[string]string, platform string) []processEnvironmentEntry {
	selected := make(map[string]processEnvironmentEntry, len(overrides))
	for key, value := range overrides {
		if strings.TrimSpace(key) == "" {
			continue
		}
		normalizedKey := processEnvironmentKey(key, platform)
		current, exists := selected[normalizedKey]
		if !exists || preferProcessEnvironmentKey(key, current.key, normalizedKey) {
			selected[normalizedKey] = processEnvironmentEntry{key: key, value: value}
		}
	}
	keys := make([]string, 0, len(selected))
	for key := range selected {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]processEnvironmentEntry, 0, len(keys))
	for _, key := range keys {
		result = append(result, selected[key])
	}
	return result
}

func preferProcessEnvironmentKey(candidate string, current string, normalized string) bool {
	candidateCanonical := candidate == normalized
	currentCanonical := current == normalized
	if candidateCanonical != currentCanonical {
		return candidateCanonical
	}
	return candidate > current
}

func normalizeExitError(err error) error {
	if err == nil {
		return nil
	}

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return fmt.Errorf("process: command exited with error: %w", err)
	}
	return err
}

func normalizeExitErrorWithStderr(err error, stderrTail string) error {
	normalized := normalizeExitError(err)
	if normalized == nil {
		return nil
	}
	stderrTail = strings.TrimSpace(stderrTail)
	if stderrTail == "" {
		return normalized
	}
	return fmt.Errorf("%w stderr_tail=%q", normalized, stderrTail)
}

func readJSONLine(reader *bufio.Reader, maxBufferSize int) ([]byte, error) {
	var buffer []byte
	for {
		fragment, err := reader.ReadSlice('\n')
		if len(fragment) > 0 {
			if len(buffer)+len(fragment) > maxBufferSize {
				return nil, fmt.Errorf("process: JSON message exceeded maximum buffer size of %d bytes", maxBufferSize)
			}
			// 单缓冲命中的常规行直接零拷贝返回；仅跨缓冲或需拼接多片时才分配并追加。
			if len(buffer) == 0 && (err == nil || errors.Is(err, io.EOF) || isClosedReadError(err)) {
				return bytes.TrimSpace(fragment), nil
			}
			buffer = append(buffer, fragment...)
		}

		switch {
		case err == nil:
			return bytes.TrimSpace(buffer), nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF), isClosedReadError(err):
			if len(buffer) == 0 {
				return nil, io.EOF
			}
			return bytes.TrimSpace(buffer), nil
		default:
			return nil, err
		}
	}
}

func isClosedReadError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, os.ErrClosed) {
		return true
	}
	return strings.Contains(err.Error(), "file already closed")
}

type diagnosticTail struct {
	mu    sync.Mutex
	limit int
	text  string
}

func (t *diagnosticTail) Append(line string) {
	value := strings.TrimSpace(line)
	if value == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.limit <= 0 {
		t.limit = diagnosticTailLimit
	}
	if t.text == "" {
		t.text = value
	} else {
		t.text += "\n" + value
	}
	if len(t.text) > t.limit {
		t.text = t.text[len(t.text)-t.limit:]
	}
}

func (t *diagnosticTail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.text
}

func diagnosticPreview(value []byte, suffix bool) string {
	text := string(bytes.TrimSpace(value))
	if len(text) <= diagnosticTextLimit {
		return text
	}
	if suffix {
		return text[len(text)-diagnosticTextLimit:]
	}
	return text[:diagnosticTextLimit]
}

// ProcessCleanupError 表示后代 session 清理没有确认成功；主进程退出不能消除它。
// 成功清理 Unix session 也不证明 setsid 脱离的进程或全部平台后代已退出。
type ProcessCleanupError struct {
	SessionID int
	Err       error
}

// Error 将清理失败与主进程退出状态分开描述。
func (e *ProcessCleanupError) Error() string {
	return fmt.Sprintf("process: runtime session %d cleanup failed: %v", e.SessionID, e.Err)
}

// Unwrap 保留宿主信号或平台观察错误的原始身份。
func (e *ProcessCleanupError) Unwrap() error { return e.Err }

// processWaitResult 由持有主进程的 transport 在 Wait 处记录错误来源。
type processWaitResult struct {
	status  error
	cleanup error
}

type processDiagnostic struct {
	error
	cleanup error
}

func (d *processDiagnostic) Unwrap() error { return d.error }

func (w processWaitResult) diagnostic(stderr string, closeErr error) error {
	cleanup := errors.Join(w.cleanup, closeErr)
	err := normalizeExitErrorWithStderr(errors.Join(w.status, cleanup), stderr)
	if err == nil {
		return nil
	}
	return &processDiagnostic{error: err, cleanup: cleanup}
}

// CleanupError 只采用本 transport 已拆分的进程结果；自定义 transport 的错误保持原义。
// 这里刻意用类型断言而非 errors.As：结果一旦被外层包装，就无法确认包装层
// 没有附加清理失败，于是整体保守地视为清理错误，继续保留关闭栅栏。
func CleanupError(err error) error {
	if result, ok := err.(*processDiagnostic); ok {
		return result.cleanup
	}
	return err
}
