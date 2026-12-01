package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/supervision"
)

const claudeNativeSandboxProbeTimeout = 2 * time.Second

// verifyClaudeNativeSandboxSettings checks the exact generated --settings JSON
// before starting Claude. The CLI owns the actual OS enforcement; this check
// prevents a duplicate or user-supplied settings argument from replacing the
// host's fail-closed policy.
func verifyClaudeNativeSandboxSettings(config ProcessConfig) error {
	if !config.RequireClaudeNativeSandbox {
		return nil
	}
	settingsValue, count := processArgumentValue(config.Args, "--settings")
	if count != 1 || strings.TrimSpace(settingsValue) == "" {
		return errors.New("process: Claude native sandbox requires one generated --settings object")
	}
	var root map[string]any
	decoder := json.NewDecoder(strings.NewReader(settingsValue))
	decoder.UseNumber()
	if err := decoder.Decode(&root); err != nil {
		return fmt.Errorf("process: Claude native sandbox settings are invalid JSON: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return errors.New("process: Claude native sandbox settings contain trailing JSON")
	}
	sandbox, ok := root["sandbox"].(map[string]any)
	if !ok {
		return errors.New("process: Claude native sandbox settings are missing sandbox object")
	}
	if value, ok := sandbox["enabled"].(bool); !ok || !value {
		return errors.New("process: Claude native sandbox requires sandbox.enabled=true")
	}
	if value, ok := sandbox["failIfUnavailable"].(bool); !ok || !value {
		return errors.New("process: Claude native sandbox requires sandbox.failIfUnavailable=true")
	}
	if value, ok := sandbox["allowUnsandboxedCommands"].(bool); !ok || value {
		return errors.New("process: Claude native sandbox must reject unsandboxed commands")
	}
	return nil
}

// verifyClaudeNativeSandboxCommand checks the exact CLI's --settings parser
// before a stream-json process is started. This is deliberately a no-model
// --help probe: it proves that the selected Claude build accepts the host
// settings entry point, while the CLI remains the authority for OS sandbox
// initialization and command enforcement.
func verifyClaudeNativeSandboxCommand(parent context.Context, command processCommand, config ProcessConfig) error {
	if !config.RequireClaudeNativeSandbox {
		return nil
	}
	settingsValue, count := processArgumentValue(config.Args, "--settings")
	if count != 1 || strings.TrimSpace(settingsValue) == "" {
		return errors.New("process: Claude native sandbox command probe requires one generated --settings object")
	}
	if err := parent.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(parent, claudeNativeSandboxProbeTimeout)
	defer cancel()
	cmd := exec.Command(command.executable, command.arguments([]string{"--settings", settingsValue, "--help"})...)
	cmd.Dir = config.CWD
	cmd.Env = buildClaudeRestrictedProbeEnvironment(config.Env, config.CWD, config.ControlWireDialect)
	if err := applyCommandUser(cmd, config.User); err != nil {
		return fmt.Errorf("process: Claude native sandbox probe user setup failed: %w", err)
	}
	configureProcessSession(cmd)
	var stdout, stderr limitedProbeBuffer
	stdout.limit = claudeRestrictedProbeLimit
	stderr.limit = claudeRestrictedProbeLimit
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := runConfiguredProbe(ctx, cmd, config, supervision.ClaudeSandboxProbe); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return errors.Join(fmt.Errorf("process: Claude native sandbox probe timed out after %s", claudeNativeSandboxProbeTimeout), err)
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			return errors.Join(ctx.Err(), err)
		}
		return fmt.Errorf("process: Claude CLI rejected native sandbox settings probe: %w", err)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	output := strings.ToLower(stdout.String() + "\n" + stderr.String())
	if !bytes.Contains([]byte(output), []byte("--settings")) {
		return errors.New("process: Claude native sandbox probe did not advertise --settings")
	}
	return nil
}

func processArgumentValue(arguments []string, name string) (string, int) {
	count := 0
	value := ""
	prefix := name + "="
	for index := 0; index < len(arguments); index++ {
		if arguments[index] == name {
			count++
			if index+1 < len(arguments) {
				value = arguments[index+1]
				index++
			}
			continue
		}
		if strings.HasPrefix(arguments[index], prefix) {
			count++
			value = strings.TrimPrefix(arguments[index], prefix)
		}
	}
	return value, count
}

const (
	claudeRestrictedProbeTimeout = 2 * time.Second
	claudeRestrictedProbeLimit   = 256 * 1024
)

// verifyClaudeRestrictedCommand runs the exact resolved CLI (including a
// Windows PowerShell shim when applicable) with a no-prompt parser probe. The
// probe intentionally receives a scrubbed environment: checking a flag must
// not expose Provider credentials or proxy secrets to a helper process.
func verifyClaudeRestrictedCommand(
	parent context.Context,
	command processCommand,
	config ProcessConfig,
) error {
	if err := parent.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(parent, claudeRestrictedProbeTimeout)
	defer cancel()

	cmd := exec.Command(command.executable, command.arguments([]string{"--restricted", "--help"})...)
	cmd.Dir = config.CWD
	cmd.Env = buildClaudeRestrictedProbeEnvironment(config.Env, config.CWD, config.ControlWireDialect)
	if err := applyCommandUser(cmd, config.User); err != nil {
		return fmt.Errorf("process: Claude restricted probe user setup failed: %w", err)
	}
	configureProcessSession(cmd)

	var stdout, stderr limitedProbeBuffer
	stdout.limit = claudeRestrictedProbeLimit
	stderr.limit = claudeRestrictedProbeLimit
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := runConfiguredProbe(ctx, cmd, config, supervision.ClaudeRestrictedProbe); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return errors.Join(fmt.Errorf("process: Claude restricted probe timed out after %s", claudeRestrictedProbeTimeout), err)
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			return errors.Join(ctx.Err(), err)
		}
		return fmt.Errorf("process: Claude CLI does not accept --restricted: %w", err)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	output := strings.ToLower(stdout.String() + "\n" + stderr.String())
	if !strings.Contains(output, "--restricted") {
		return errors.New("process: Claude restricted probe did not advertise --restricted")
	}
	return nil
}

// buildClaudeRestrictedProbeEnvironment keeps path/configuration discovery but
// removes common secret and network-credential variables. Unknown variables
// remain available for CLI launchers; the probe is not a general environment
// sanitizer for the actual Claude runtime.
func buildClaudeRestrictedProbeEnvironment(
	overrides map[string]string,
	cwd string,
	dialect ControlWireDialect,
) []string {
	environment := buildEnvironment(overrides, cwd, dialect)
	filtered := make([]string, 0, len(environment))
	for _, entry := range environment {
		key, _, ok := splitProcessEnvironmentEntry(entry)
		if !ok || claudeRestrictedProbeSecretKey(key) {
			continue
		}
		filtered = append(filtered, entry)
	}
	return filtered
}

func claudeRestrictedProbeSecretKey(key string) bool {
	return inheritedProcessEnvironmentSecretKey(key)
}

type limitedProbeBuffer struct {
	bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedProbeBuffer) Write(payload []byte) (int, error) {
	if b.limit <= 0 {
		b.limit = claudeRestrictedProbeLimit
	}
	remaining := b.limit - b.Len()
	if remaining <= 0 {
		b.truncated = true
		return len(payload), nil
	}
	if len(payload) > remaining {
		_, _ = b.Buffer.Write(payload[:remaining])
		b.truncated = true
		return len(payload), nil
	}
	return b.Buffer.Write(payload)
}

var _ io.Writer = (*limitedProbeBuffer)(nil)

// runProbeProcess starts a parser/help-only probe with the same platform
// process boundary as the real runtime. A successful parent exit is not
// enough: a helper left in the probe session is a failed admission result.
func runProbeProcess(ctx context.Context, command *exec.Cmd) error {
	if command == nil {
		return errors.New("process: probe command is nil")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	configureProcessSession(command)
	// 后代可能继承输出管道；主进程已退出也不能无限等待 io.Copy。
	if command.WaitDelay == 0 {
		command.WaitDelay = defaultStderrDrainTimeout
	}
	if err := command.Start(); err != nil {
		return err
	}
	session, err := startedProcessSession(command)
	if err != nil {
		killErr := command.Process.Kill()
		cleanupErr := cleanupProbeSession(session)
		waitErr := command.Wait()
		return errors.Join(err, ignoreProcessGone(killErr), waitErr, cleanupErr)
	}
	wait := make(chan error, 1)
	go func() { wait <- command.Wait() }()
	select {
	case waitErr := <-wait:
		return errors.Join(waitErr, cleanupProbeSession(session))
	case <-ctx.Done():
		killErr := ignoreProcessGone(command.Process.Kill())
		cleanupErr := cleanupProbeSession(session)
		waitErr := <-wait
		return errors.Join(ctx.Err(), killErr, waitErr, cleanupErr)
	}
}

func cleanupProbeSession(session processSession) error {
	terminated, err := session.cleanup()
	_ = terminated
	if err == nil {
		return nil
	}
	return &ProcessCleanupError{SessionID: session.id(), Err: err}
}

func ignoreProcessGone(err error) error {
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}
