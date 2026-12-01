package transport

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/internal/supervise"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/supervision"
)

func TestResolveCommandPathUsesExplicitPath(t *testing.T) {
	got, err := resolveCommandPathWith(` C:\tools\claude.cmd `, processCommandResolver{goos: "windows"})
	if err != nil {
		t.Fatalf("resolve explicit command path: %v", err)
	}
	if got != `C:\tools\claude.cmd` {
		t.Fatalf("command path = %q, want explicit path", got)
	}
}

func TestResolveCommandPathUsesClaudeOverride(t *testing.T) {
	expected := `D:\tools\claude.cmd`
	got, err := resolveCommandPathWith("", processCommandResolver{
		goos:       "windows",
		getenv:     fakeProcessCommandEnv(map[string]string{claudeCommandPathEnvName: expected}),
		lookPath:   func(string) (string, error) { return "", exec.ErrNotFound },
		fileExists: func(string) bool { return false },
	})
	if err != nil {
		t.Fatalf("resolve override command path: %v", err)
	}
	if got != expected {
		t.Fatalf("command path = %q, want override %q", got, expected)
	}
}

func TestResolveCommandPathPrefersWindowsNPMShimOnPath(t *testing.T) {
	expected := `C:\Users\lee\AppData\Roaming\npm\claude.cmd`
	got, err := resolveCommandPathWith("", processCommandResolver{
		goos:   "windows",
		getenv: fakeProcessCommandEnv(nil),
		lookPath: func(name string) (string, error) {
			if name == "claude.cmd" {
				return expected, nil
			}
			return "", exec.ErrNotFound
		},
		fileExists: func(string) bool { return false },
	})
	if err != nil {
		t.Fatalf("resolve PATH shim command path: %v", err)
	}
	if got != expected {
		t.Fatalf("command path = %q, want PATH shim %q", got, expected)
	}
}

func TestResolveCommandPathPrefersWindowsPowerShellShimOnPath(t *testing.T) {
	powerShellPath := `C:\Users\lee\AppData\Roaming\npm\claude.ps1`
	batchPath := `C:\Users\lee\AppData\Roaming\npm\claude.cmd`
	got, err := resolveCommandPathWith("", processCommandResolver{
		goos:   "windows",
		getenv: fakeProcessCommandEnv(nil),
		lookPath: func(name string) (string, error) {
			switch name {
			case "claude.ps1":
				return powerShellPath, nil
			case "claude.cmd":
				return batchPath, nil
			default:
				return "", exec.ErrNotFound
			}
		},
		fileExists: func(string) bool { return false },
	})
	if err != nil {
		t.Fatalf("resolve PATH PowerShell shim command path: %v", err)
	}
	if got != powerShellPath {
		t.Fatalf("command path = %q, want PowerShell shim %q", got, powerShellPath)
	}
}

func TestResolveCommandPathUsesWindowsNPMShim(t *testing.T) {
	appData := `C:\Users\lee\AppData\Roaming`
	expected := filepath.Join(appData, "npm", "claude.cmd")
	got, err := resolveCommandPathWith("", processCommandResolver{
		goos:       "windows",
		getenv:     fakeProcessCommandEnv(map[string]string{"APPDATA": appData}),
		lookPath:   func(string) (string, error) { return "", exec.ErrNotFound },
		fileExists: func(path string) bool { return path == expected },
	})
	if err != nil {
		t.Fatalf("resolve Windows npm shim command path: %v", err)
	}
	if got != expected {
		t.Fatalf("command path = %q, want npm shim %q", got, expected)
	}
}

func TestResolveProcessCommandWrapsWindowsPowerShellScript(t *testing.T) {
	scriptPath := `C:\Users\lee\AppData\Roaming\npm\claude.ps1`
	launcherPath := `C:\Program Files\PowerShell\7\pwsh.exe`
	command, err := resolveProcessCommandWith(scriptPath, processCommandResolver{
		goos:   "windows",
		getenv: fakeProcessCommandEnv(nil),
		lookPath: func(name string) (string, error) {
			if name == "pwsh.exe" {
				return launcherPath, nil
			}
			return "", exec.ErrNotFound
		},
	})
	if err != nil {
		t.Fatalf("resolve PowerShell command: %v", err)
	}
	if command.path != scriptPath || command.executable != launcherPath {
		t.Fatalf("resolved command = %#v", command)
	}
	wantArgs := strings.Join([]string{
		"-NoProfile",
		"-NonInteractive",
		"-ExecutionPolicy",
		"Bypass",
		"-File",
		scriptPath,
		"-v",
	}, "|")
	if got := strings.Join(command.arguments([]string{"-v"}), "|"); got != wantArgs {
		t.Fatalf("PowerShell args = %q, want %q", got, wantArgs)
	}
}

func TestResolveProcessCommandUsesPowerShellSiblingForWindowsBatch(t *testing.T) {
	for _, extension := range []string{".cmd", ".bat", ".CMD", ".BAT"} {
		t.Run(extension, func(t *testing.T) {
			batchPath := `C:\tools\claude` + extension
			scriptPath := `C:\tools\claude.ps1`
			launcherPath := `C:\Program Files\PowerShell\7\pwsh.exe`
			command, err := resolveProcessCommandWith(batchPath, processCommandResolver{
				goos:       "windows",
				getenv:     fakeProcessCommandEnv(nil),
				fileExists: func(path string) bool { return path == scriptPath },
				lookPath: func(name string) (string, error) {
					if name == "pwsh.exe" {
						return launcherPath, nil
					}
					return "", exec.ErrNotFound
				},
			})
			if err != nil {
				t.Fatalf("resolve Windows batch shim: %v", err)
			}
			if command.path != batchPath || command.executable != launcherPath {
				t.Fatalf("resolved command = %#v", command)
			}
			wantArgs := strings.Join([]string{
				"-NoProfile",
				"-NonInteractive",
				"-ExecutionPolicy",
				"Bypass",
				"-File",
				scriptPath,
				`SAFE&echo injected`,
			}, "|")
			if got := strings.Join(command.arguments([]string{`SAFE&echo injected`}), "|"); got != wantArgs {
				t.Fatalf("PowerShell sibling args = %q, want %q", got, wantArgs)
			}
		})
	}
}

func TestResolveProcessCommandRejectsWindowsBatchWithoutPowerShellSibling(t *testing.T) {
	for _, extension := range []string{".cmd", ".bat", ".CMD", ".BAT"} {
		t.Run(extension, func(t *testing.T) {
			batchPath := `C:\tools\claude` + extension
			scriptPath := `C:\tools\claude.ps1`
			_, err := resolveProcessCommandWith(batchPath, processCommandResolver{
				goos:       "windows",
				getenv:     fakeProcessCommandEnv(nil),
				lookPath:   func(string) (string, error) { return "", exec.ErrNotFound },
				fileExists: func(string) bool { return false },
			})
			if err == nil {
				t.Fatal("resolve Windows batch shim succeeded without a PowerShell sibling")
			}
			if !strings.Contains(err.Error(), "cannot safely receive SDK arguments") ||
				!strings.Contains(err.Error(), strconv.Quote(scriptPath)) {
				t.Fatalf("resolve Windows batch shim error = %q", err)
			}
		})
	}
}

func TestResolveProcessCommandFallsBackToWindowsPowerShell(t *testing.T) {
	scriptPath := `C:\tools\claude.ps1`
	launcherPath := `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`
	command, err := resolveProcessCommandWith(scriptPath, processCommandResolver{
		goos:   "windows",
		getenv: fakeProcessCommandEnv(nil),
		lookPath: func(name string) (string, error) {
			if name == "powershell.exe" {
				return launcherPath, nil
			}
			return "", exec.ErrNotFound
		},
	})
	if err != nil {
		t.Fatalf("resolve Windows PowerShell command: %v", err)
	}
	if command.executable != launcherPath {
		t.Fatalf("launcher path = %q, want %q", command.executable, launcherPath)
	}
}

func TestProcessManagerStartsWindowsPowerShellScript(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("PowerShell script launcher is Windows-only")
	}
	launcherDir := filepath.Join(
		os.Getenv("SystemRoot"),
		"System32",
		"WindowsPowerShell",
		"v1.0",
	)
	launcherPath := filepath.Join(launcherDir, "powershell.exe")
	if _, err := os.Stat(launcherPath); err != nil {
		t.Skipf("Windows PowerShell is unavailable: %v", err)
	}
	t.Setenv("PATH", launcherDir)
	t.Setenv(skipVersionCheckEnv, "true")
	temporaryRoot := t.TempDir()
	scriptPath := filepath.Join(temporaryRoot, "claude shim.ps1")
	markerPath := filepath.Join(temporaryRoot, "runtime-args.txt")
	script := `
if ($args -contains '-v') {
    [Console]::Out.WriteLine('1.0.0')
    exit 0
}
[IO.File]::WriteAllText($env:NEXUS_BRIDGE_PS1_MARKER, ($args -join '|'))
`
	if err := os.WriteFile(scriptPath, []byte(script), 0o600); err != nil {
		t.Fatalf("write PowerShell shim: %v", err)
	}

	var diagnostics []ProcessDiagnosticEvent
	manager := NewProcessManager(ProcessConfig{
		CommandPath: scriptPath,
		CWD:         temporaryRoot,
		Args:        []string{"runtime", "two words"},
		Env:         map[string]string{"NEXUS_BRIDGE_PS1_MARKER": markerPath},
		Diagnostics: func(event ProcessDiagnosticEvent) {
			diagnostics = append(diagnostics, event)
		},
	})
	if err := manager.Start(t.Context()); err != nil {
		t.Fatalf("Start() PowerShell shim: %v", err)
	}
	if err := manager.Wait(); err != nil {
		t.Fatalf("Wait() PowerShell shim: %v", err)
	}
	args, err := os.ReadFile(markerPath)
	if err != nil {
		t.Fatalf("read PowerShell runtime marker: %v", err)
	}
	if got := string(args); got != "runtime|two words" {
		t.Fatalf("PowerShell runtime args = %q", got)
	}

	var sawLauncherDiagnostic bool
	for _, event := range diagnostics {
		switch event.Event {
		case "process_start":
			sawLauncherDiagnostic = event.Attributes["command_path"] == scriptPath &&
				strings.EqualFold(
					strings.TrimSpace(fmt.Sprint(event.Attributes["launcher_path"])),
					launcherPath,
				)
		}
	}
	if !sawLauncherDiagnostic {
		t.Fatalf("PowerShell diagnostics = %#v", diagnostics)
	}
}

func TestProcessManagerRedirectsWindowsBatchShimToPowerShell(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows batch shim redirection is Windows-only")
	}
	launcherDir := filepath.Join(
		os.Getenv("SystemRoot"),
		"System32",
		"WindowsPowerShell",
		"v1.0",
	)
	launcherPath := filepath.Join(launcherDir, "powershell.exe")
	if _, err := os.Stat(launcherPath); err != nil {
		t.Skipf("Windows PowerShell is unavailable: %v", err)
	}
	t.Setenv("PATH", launcherDir)
	t.Setenv(skipVersionCheckEnv, "true")

	temporaryRoot := t.TempDir()
	batchPath := filepath.Join(temporaryRoot, "claude shim.cmd")
	scriptPath := filepath.Join(temporaryRoot, "claude shim.ps1")
	batchMarkerPath := filepath.Join(temporaryRoot, "batch-ran.txt")
	powerShellMarkerPath := filepath.Join(temporaryRoot, "powershell-args.txt")
	injectedMarkerPath := filepath.Join(temporaryRoot, "injected-marker.txt")
	batch := `@echo off
> "%NEXUS_BRIDGE_BATCH_MARKER%" echo batch-ran
exit /b 97
`
	script := `
if ($args -contains '-v') {
    [Console]::Out.WriteLine('1.0.0')
    exit 0
}
[IO.File]::WriteAllText($env:NEXUS_BRIDGE_PS1_MARKER, ($args -join [char]31))
`
	if err := os.WriteFile(batchPath, []byte(batch), 0o600); err != nil {
		t.Fatalf("write batch shim: %v", err)
	}
	if err := os.WriteFile(scriptPath, []byte(script), 0o600); err != nil {
		t.Fatalf("write PowerShell shim: %v", err)
	}

	hostileArgs := []string{
		"",
		`SAFE&ver`,
		`SAFE|ver`,
		`SAFE<input`,
		`SAFE>output`,
		`SAFE^caret`,
		`SAFE;Write-Output INJECTED`,
		`%PATH%`,
		`{"key":"value&still-data"}`,
		`two words`,
		"embedded \"quote\"",
		"line1\r\nline2",
		`SAFE&echo.INJECTED>injected-marker.txt`,
		`$([IO.File]::WriteAllText($env:NEXUS_BRIDGE_INJECTED_MARKER,'powershell'))`,
	}
	var diagnostics []ProcessDiagnosticEvent
	manager := NewProcessManager(ProcessConfig{
		CommandPath: batchPath,
		CWD:         temporaryRoot,
		Args:        hostileArgs,
		Env: map[string]string{
			"NEXUS_BRIDGE_BATCH_MARKER":    batchMarkerPath,
			"NEXUS_BRIDGE_INJECTED_MARKER": injectedMarkerPath,
			"NEXUS_BRIDGE_PS1_MARKER":      powerShellMarkerPath,
		},
		Diagnostics: func(event ProcessDiagnosticEvent) {
			diagnostics = append(diagnostics, event)
		},
	})
	if err := manager.Start(t.Context()); err != nil {
		t.Fatalf("Start() Windows batch shim: %v", err)
	}
	if err := manager.Wait(); err != nil {
		t.Fatalf("Wait() Windows batch shim: %v", err)
	}

	args, err := os.ReadFile(powerShellMarkerPath)
	if err != nil {
		t.Fatalf("read PowerShell runtime marker: %v", err)
	}
	if got, want := string(args), strings.Join(hostileArgs, string(rune(31))); got != want {
		t.Fatalf("PowerShell runtime args = %q, want %q", got, want)
	}
	for description, path := range map[string]string{
		"batch shim":       batchMarkerPath,
		"injected command": injectedMarkerPath,
	} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s marker exists or cannot be checked: %v", description, err)
		}
	}

	var sawLauncherDiagnostic bool
	for _, event := range diagnostics {
		switch event.Event {
		case "process_start":
			sawLauncherDiagnostic = event.Attributes["command_path"] == batchPath &&
				strings.EqualFold(
					strings.TrimSpace(fmt.Sprint(event.Attributes["launcher_path"])),
					launcherPath,
				)
		}
	}
	if !sawLauncherDiagnostic {
		t.Fatalf("Windows batch shim diagnostics = %#v", diagnostics)
	}
}

func TestProcessCloseUnblocksWhenDescendantKeepsStderrOpen(t *testing.T) {
	manager, cleanup := newExitedProcessManagerWithOpenStderr(t)
	defer cleanup()

	done := make(chan error, 1)
	go func() {
		done <- manager.Close()
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Close() error = %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("Close() blocked while stderr pipe was still inherited")
	}
}

func TestProcessWaitUnblocksWhenDescendantKeepsStderrOpen(t *testing.T) {
	manager, cleanup := newExitedProcessManagerWithOpenStderr(t)
	defer cleanup()

	done := make(chan error, 1)
	go func() {
		done <- manager.Wait()
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Wait() error = %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("Wait() blocked while stderr pipe was still inherited")
	}
}

func TestProcessWaitIncludesStderrTailOnExit(t *testing.T) {
	if os.Getenv("NEXUS_BRIDGE_TEST_EXIT_STDERR") == "1" {
		_, _ = os.Stderr.WriteString("panic: task output failed\nstack line\n")
		os.Exit(2)
	}

	var diagnostics []ProcessDiagnosticEvent
	manager := NewProcessManager(ProcessConfig{
		CommandPath:        os.Args[0],
		CWD:                t.TempDir(),
		Args:               []string{"-test.run=TestProcessWaitIncludesStderrTailOnExit"},
		Env:                map[string]string{"NEXUS_BRIDGE_TEST_EXIT_STDERR": "1"},
		ControlWireDialect: ControlWireDialectNXS,
		Diagnostics: func(event ProcessDiagnosticEvent) {
			diagnostics = append(diagnostics, event)
		},
	})
	if err := manager.Start(t.Context()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}

	err := manager.Wait()
	if err == nil {
		t.Fatal("Wait() error = nil, want process exit error")
	}
	if !strings.Contains(err.Error(), "exit status 2") ||
		!strings.Contains(err.Error(), "panic: task output failed") {
		t.Fatalf("Wait() error = %v, want exit status and stderr tail", err)
	}

	for _, event := range diagnostics {
		if event.Event != "process_exit" {
			continue
		}
		if !strings.Contains(fmt.Sprint(event.Attributes["stderr_tail"]), "panic: task output failed") {
			t.Fatalf("process_exit diagnostics = %#v, want stderr_tail", event.Attributes)
		}
		return
	}
	t.Fatalf("missing process_exit diagnostics: %#v", diagnostics)
}

func TestProcessCommandVersionCheckSkipsNXSRuntime(t *testing.T) {
	manager := NewProcessManager(ProcessConfig{ControlWireDialect: ControlWireDialectNXS})
	if manager.shouldCheckCommandVersion() {
		t.Fatal("shouldCheckCommandVersion() = true, want false for nxs runtime")
	}
}

func TestProcessManagerUsesHostSignalHandler(t *testing.T) {
	var processID int
	var received ProcessSignal
	manager := NewProcessManager(ProcessConfig{
		SignalProcess: func(pid int, signal ProcessSignal) error {
			processID = pid
			received = signal
			return nil
		},
	})
	manager.cmd = &exec.Cmd{Process: &os.Process{Pid: 321}}

	if err := manager.Interrupt(); err != nil {
		t.Fatalf("Interrupt() error = %v", err)
	}
	if processID != 321 || received != ProcessSignalInterrupt {
		t.Fatalf("signal = pid:%d signal:%q", processID, received)
	}
}

func TestBuildEnvironmentUsesRuntimeEntrypointEnv(t *testing.T) {
	claudeEnv := buildEnvironment(nil, "", ControlWireDialectClaude)
	if envValue(claudeEnv, "CLAUDE_CODE_ENTRYPOINT") != "sdk-go" {
		t.Fatalf("CLAUDE_CODE_ENTRYPOINT missing in claude env: %#v", claudeEnv)
	}
	if got := envValue(claudeEnv, "NEXUS_ENTRYPOINT"); got != "" {
		t.Fatalf("NEXUS_ENTRYPOINT = %q, want empty for claude env", got)
	}

	nxsEnv := buildEnvironment(nil, "", ControlWireDialectNXS)
	if envValue(nxsEnv, "NEXUS_ENTRYPOINT") != "sdk-go" {
		t.Fatalf("NEXUS_ENTRYPOINT missing in nxs env: %#v", nxsEnv)
	}
	if got := envValue(nxsEnv, "CLAUDE_CODE_ENTRYPOINT"); got != "" {
		t.Fatalf("CLAUDE_CODE_ENTRYPOINT = %q, want empty for nxs env", got)
	}
}

func TestBuildEnvironmentForPlatformMergesWindowsKeysCaseInsensitively(t *testing.T) {
	environment := buildEnvironmentForPlatform(
		[]string{
			`Path=C:\Windows\System32`,
			`=C:=C:\work`,
			`=D:=D:\tmp`,
			"ClaudeCode=parent-session",
			"Claude_Code_Entrypoint=parent-entrypoint",
		},
		map[string]string{
			"":     "invalid-empty-key",
			"   ":  "invalid-blank-key",
			"Path": `D:\mixed-case\bin`,
			"PATH": `D:\runtime\bin`,
		},
		"",
		ControlWireDialectNXS,
		"windows",
	)

	if value, count := foldedEnvValue(environment, "PATH"); count != 1 || value != `D:\runtime\bin` {
		t.Fatalf("Windows PATH entries = %d value=%q, want one override: %#v", count, value, environment)
	}
	if _, count := foldedEnvValue(environment, "CLAUDECODE"); count != 0 {
		t.Fatalf("Windows inherited CLAUDECODE should be removed: %#v", environment)
	}
	if _, count := foldedEnvValue(environment, "CLAUDE_CODE_ENTRYPOINT"); count != 0 {
		t.Fatalf("NXS env should remove inherited Claude entrypoint case-insensitively: %#v", environment)
	}
	if value, count := foldedEnvValue(environment, "NEXUS_ENTRYPOINT"); count != 1 || value != "sdk-go" {
		t.Fatalf("NXS entrypoint entries = %d value=%q: %#v", count, value, environment)
	}
	if got := envValue(environment, "=C:"); got != `C:\work` {
		t.Fatalf("Windows hidden =C: entry = %q: %#v", got, environment)
	}
	if got := envValue(environment, "=D:"); got != `D:\tmp` {
		t.Fatalf("Windows hidden =D: entry = %q: %#v", got, environment)
	}
	for _, entry := range environment {
		if entry == "=invalid-empty-key" || entry == "   =invalid-blank-key" {
			t.Fatalf("invalid empty override key leaked into environment: %#v", environment)
		}
	}
}

func TestBuildEnvironmentForPlatformPreservesUnixKeyCasing(t *testing.T) {
	environment := buildEnvironmentForPlatform(
		[]string{"Path=/base/bin"},
		map[string]string{"PATH": "/override/bin"},
		"",
		ControlWireDialectNXS,
		"linux",
	)
	if got := envValue(environment, "Path"); got != "/base/bin" {
		t.Fatalf("Unix Path = %q, want inherited value: %#v", got, environment)
	}
	if got := envValue(environment, "PATH"); got != "/override/bin" {
		t.Fatalf("Unix PATH = %q, want override value: %#v", got, environment)
	}
}

// TestBuildEnvironmentPreservesResponsesOverrides 验证进程边界不会丢失 Responses 与 Azure 配置。
func TestBuildEnvironmentPreservesResponsesOverrides(t *testing.T) {
	want := map[string]string{
		"NEXUS_API_PROVIDER":             "openai",
		"NEXUS_OPENAI_PROTOCOL":          "responses",
		"NEXUS_OPENAI_PROMPT_CACHE":      "1",
		"NEXUS_OPENAI_PROMPT_CACHE_MODE": "explicit",
		"NEXUS_OPENAI_PROMPT_CACHE_TTL":  "30m",
		"OPENAI_BASE_URL":                "https://sample.openai.azure.com/openai/",
		"OPENAI_API_KEY":                 "test-key",
		"OPENAI_MODEL":                   "gpt-test",
	}
	environment := buildEnvironment(want, "", ControlWireDialectNXS)
	for key, value := range want {
		if got := envValue(environment, key); got != value {
			t.Fatalf("%s = %q, want %q", key, got, value)
		}
	}
}

func TestBuildEnvironmentScrubsInheritedProviderAndProxySecrets(t *testing.T) {
	environment := buildEnvironmentForPlatform(
		[]string{
			"OPENAI_API_KEY=inherited-openai",
			"Anthropic_Auth_Token=inherited-anthropic",
			"AWS_SECRET_ACCESS_KEY=inherited-aws",
			"GITHUB_TOKEN=inherited-github",
			"HTTPS_PROXY=http://user:password@proxy.example",
			"NEXUS_RUNTIME_USER_ID=owner-a",
			"PATH=/usr/bin",
		},
		map[string]string{
			"OPENAI_API_KEY": "resolved-openai",
			"PATH":           "/runtime/bin",
		},
		"",
		ControlWireDialectNXS,
		"darwin",
	)

	for _, key := range []string{
		"Anthropic_Auth_Token",
		"AWS_SECRET_ACCESS_KEY",
		"GITHUB_TOKEN",
		"HTTPS_PROXY",
	} {
		if got := envValue(environment, key); got != "" {
			t.Fatalf("inherited secret %s leaked as %q: %#v", key, got, environment)
		}
	}
	if got := envValue(environment, "OPENAI_API_KEY"); got != "resolved-openai" {
		t.Fatalf("explicit Provider override = %q, want resolved-openai", got)
	}
	if got := envValue(environment, "PATH"); got != "/runtime/bin" {
		t.Fatalf("explicit PATH override = %q, want /runtime/bin", got)
	}
	if got := envValue(environment, "NEXUS_RUNTIME_USER_ID"); got != "owner-a" {
		t.Fatalf("ordinary runtime identity = %q, want owner-a", got)
	}
}

func TestBuildEnvironmentScrubsSecretNamesCaseInsensitivelyOnWindows(t *testing.T) {
	environment := buildEnvironmentForPlatform(
		[]string{
			"OpenAI_Api_Key=inherited-openai",
			"Path=C:\\Windows\\System32",
		},
		map[string]string{"OPENAI_API_KEY": "resolved-openai"},
		"",
		ControlWireDialectClaude,
		"windows",
	)
	if got, count := foldedEnvValue(environment, "OPENAI_API_KEY"); count != 1 || got != "resolved-openai" {
		t.Fatalf("Windows Provider environment = %d/%q, want one explicit override: %#v", count, got, environment)
	}
	if got, count := foldedEnvValue(environment, "PATH"); count != 1 || got != "C:\\Windows\\System32" {
		t.Fatalf("Windows PATH environment = %d/%q, want inherited path: %#v", count, got, environment)
	}
}

func TestBuildEnvironmentWithPolicyMinimalNoneAndUnset(t *testing.T) {
	base := []string{
		"PATH=/usr/bin",
		"HOME=/home/user",
		"LANG=en_US.UTF-8",
		"LC_CTYPE=UTF-8",
		"NODE_OPTIONS=--inspect",
		"DEBUG=express:*",
		"NEXUS_AGENT_SDK_DEBUG=1",
		"ANTHROPIC_API_KEY=leaked-key",
	}

	minimal := buildEnvironmentForPlatformWithPolicy(
		base,
		map[string]string{"NEXUS_MODEL": "claude-sonnet"},
		[]string{"LANG"},
		EnvInheritMinimal,
		"/work",
		ControlWireDialectNXS,
		"linux",
	)
	if envValue(minimal, "PATH") != "/usr/bin" || envValue(minimal, "HOME") != "/home/user" || envValue(minimal, "LC_CTYPE") != "UTF-8" {
		t.Fatalf("minimal env missing OS essentials: %#v", minimal)
	}
	for _, blocked := range []string{"NODE_OPTIONS", "DEBUG", "NEXUS_AGENT_SDK_DEBUG", "ANTHROPIC_API_KEY", "LANG"} {
		if hasEnvKey(minimal, blocked) {
			t.Fatalf("minimal env should not contain %s: %#v", blocked, minimal)
		}
	}
	if envValue(minimal, "NEXUS_MODEL") != "claude-sonnet" || envValue(minimal, "NEXUS_ENTRYPOINT") != "sdk-go" {
		t.Fatalf("minimal env missing explicit override or entrypoint: %#v", minimal)
	}

	none := buildEnvironmentForPlatformWithPolicy(
		base,
		map[string]string{"NEXUS_MODEL": "claude-sonnet"},
		nil,
		EnvInheritNone,
		"",
		ControlWireDialectNXS,
		"linux",
	)
	if hasEnvKey(none, "PATH") || hasEnvKey(none, "HOME") {
		t.Fatalf("EnvInheritNone should not inherit host vars: %#v", none)
	}
	if envValue(none, "NEXUS_MODEL") != "claude-sonnet" {
		t.Fatalf("EnvInheritNone missing explicit override: %#v", none)
	}

	// Default 模式下 UnsetEnv 应真正删除继承变量，同时允许显式 override 重新写入。
	unset := buildEnvironmentForPlatformWithPolicy(
		base,
		map[string]string{"DEBUG": "explicit"},
		[]string{"NEXUS_AGENT_SDK_DEBUG", "DEBUG"},
		EnvInheritDefault,
		"",
		ControlWireDialectNXS,
		"linux",
	)
	if hasEnvKey(unset, "NEXUS_AGENT_SDK_DEBUG") {
		t.Fatalf("UnsetEnv failed to delete NEXUS_AGENT_SDK_DEBUG: %#v", unset)
	}
	if envValue(unset, "DEBUG") != "explicit" {
		t.Fatalf("explicit override should win over UnsetEnv: %#v", unset)
	}

	// Windows minimal 模式应保留 SystemRoot/ComSpec/PATHEXT/USERPROFILE 等必需变量，过滤无关壳层变量。
	winMinimal := buildEnvironmentForPlatformWithPolicy(
		[]string{
			"SystemRoot=C:\\Windows",
			"ComSpec=C:\\Windows\\System32\\cmd.exe",
			"USERPROFILE=C:\\Users\\alice",
			"CUSTOM_SHELL_NOISE=1",
		},
		nil,
		nil,
		EnvInheritMinimal,
		"",
		ControlWireDialectNXS,
		"windows",
	)
	if got, count := foldedEnvValue(winMinimal, "SYSTEMROOT"); count != 1 || got != "C:\\Windows" {
		t.Fatalf("Windows minimal missing SystemRoot: %#v", winMinimal)
	}
	if _, count := foldedEnvValue(winMinimal, "CUSTOM_SHELL_NOISE"); count != 0 {
		t.Fatalf("Windows minimal leaked CUSTOM_SHELL_NOISE: %#v", winMinimal)
	}
}

func TestRedactDiagnosticArgs(t *testing.T) {
	args := []string{
		"--output-format", "stream-json",
		"--system-prompt", "secret system prompt",
		"--settings={\"token\":\"secret\"}",
		"--add-dir", "/Users/alice/private",
		"--debug-file=/tmp/debug.log",
		"--model", "claude-sonnet",
	}
	redacted := RedactDiagnosticArgs(args)
	joined := strings.Join(redacted, " ")
	for _, forbidden := range []string{"secret system prompt", "token", "/Users/alice/private", "/tmp/debug.log"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("RedactDiagnosticArgs leaked %q: %#v", forbidden, redacted)
		}
	}
	if !strings.Contains(joined, "--model claude-sonnet") || !strings.Contains(joined, "--output-format stream-json") {
		t.Fatalf("RedactDiagnosticArgs stripped safe args: %#v", redacted)
	}
}

func hasEnvKey(environment []string, key string) bool {
	prefix := key + "="
	for _, entry := range environment {
		if strings.HasPrefix(entry, prefix) {
			return true
		}
	}
	return false
}

func envValue(environment []string, key string) string {
	prefix := key + "="
	for _, entry := range environment {
		if strings.HasPrefix(entry, prefix) {
			return strings.TrimPrefix(entry, prefix)
		}
	}
	return ""
}

func foldedEnvValue(environment []string, key string) (string, int) {
	value := ""
	count := 0
	for _, entry := range environment {
		parts := strings.SplitN(entry, "=", 2)
		if len(parts) != 2 || !strings.EqualFold(parts[0], key) {
			continue
		}
		value = parts[1]
		count++
	}
	return value, count
}

func newExitedProcessManagerWithOpenStderr(t *testing.T) (*ProcessManager, func()) {
	t.Helper()
	stdoutReader, stdoutWriter, err := os.Pipe()
	if err != nil {
		t.Fatalf("create stdout pipe: %v", err)
	}
	stderrReader, stderrWriter, err := os.Pipe()
	if err != nil {
		_ = stdoutReader.Close()
		_ = stdoutWriter.Close()
		t.Fatalf("create stderr pipe: %v", err)
	}
	done := make(chan struct{})
	close(done)

	manager := &ProcessManager{
		cmd:    &exec.Cmd{Process: &os.Process{Pid: os.Getpid()}},
		stdout: stdoutReader,
		stderr: stderrReader,
		done:   done,
	}
	manager.stderrWG.Add(1)
	go manager.readStderr(stderrReader)

	cleanup := func() {
		_ = stdoutReader.Close()
		_ = stdoutWriter.Close()
		_ = stderrReader.Close()
		_ = stderrWriter.Close()
	}
	return manager, cleanup
}

func fakeProcessCommandEnv(values map[string]string) func(string) string {
	return func(key string) string {
		return values[key]
	}
}

func TestSupervisedTransportDoesNotRetryOrFallback(t *testing.T) {
	refusal := errors.New("host refused launch")
	calls := 0
	m := NewProcessManager(ProcessConfig{CommandPath: "/bin/sh", ControlWireDialect: ControlWireDialectNXS, Supervision: func(context.Context, supervision.Purpose) (supervision.Config, error) {
		calls++
		return supervision.Config{}, refusal
	}})
	if err := m.Start(t.Context()); !errors.Is(err, refusal) {
		t.Fatal(err)
	}
	if err := m.Start(t.Context()); !errors.Is(err, refusal) {
		t.Fatal(err)
	}
	if calls != 1 || m.cmd != nil {
		t.Fatalf("calls=%d cmd=%v", calls, m.cmd)
	}
	if err := m.Wait(); !errors.Is(err, refusal) {
		t.Fatal(err)
	}
	for range 2 {
		if err := m.Close(); !errors.Is(err, refusal) {
			t.Fatal(err)
		}
	}
	if err := m.Interrupt(); !errors.Is(err, ErrInterruptUnsupported) {
		t.Fatal(err)
	}
}

func TestSupervisedVersionProbeFailureBlocksMain(t *testing.T) {
	t.Setenv(skipVersionCheckEnv, "")
	refusal := errors.New("probe host refused")
	var purposes []supervision.Purpose
	m := NewProcessManager(ProcessConfig{CommandPath: "/bin/sh", Supervision: func(_ context.Context, p supervision.Purpose) (supervision.Config, error) {
		purposes = append(purposes, p)
		return supervision.Config{}, refusal
	}})
	if err := m.Start(t.Context()); !errors.Is(err, refusal) {
		t.Fatal(err)
	}
	if len(purposes) != 1 || purposes[0] != supervision.VersionProbe || m.cmd != nil {
		t.Fatalf("purposes=%v", purposes)
	}
}

func TestSupervisedTransportRejectsSignalOverride(t *testing.T) {
	calls := 0
	m := NewProcessManager(ProcessConfig{CommandPath: "/bin/sh", SignalProcess: func(int, ProcessSignal) error { return nil }, Supervision: func(context.Context, supervision.Purpose) (supervision.Config, error) {
		calls++
		return supervision.Config{}, nil
	}})
	if err := m.Start(t.Context()); err == nil {
		t.Fatal("signal override accepted")
	}
	if calls != 0 || m.cmd != nil {
		t.Fatal("override reached launch")
	}
}

func TestParseDirectConnectURL(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		serverURL string
		authToken string
		wantErr   bool
	}{
		{
			name:      "cc url",
			raw:       "cc://127.0.0.1:54231/token-value",
			serverURL: "http://127.0.0.1:54231",
			authToken: "token-value",
		},
		{
			name:      "http url",
			raw:       "http://127.0.0.1:54231",
			serverURL: "http://127.0.0.1:54231",
		},
		{
			name:      "host without scheme",
			raw:       "127.0.0.1:54231",
			serverURL: "http://127.0.0.1:54231",
		},
		{
			name:    "unix socket unsupported",
			raw:     "cc+unix:///tmp/claude.sock",
			wantErr: true,
		},
		{
			name:    "empty",
			raw:     " ",
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			endpoint, err := ParseDirectConnectURL(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatal("ParseDirectConnectURL() error = nil, want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseDirectConnectURL() error = %v", err)
			}
			if endpoint.ServerURL != tc.serverURL {
				t.Fatalf("ServerURL = %q, want %q", endpoint.ServerURL, tc.serverURL)
			}
			if endpoint.AuthToken != tc.authToken {
				t.Fatalf("AuthToken = %q, want %q", endpoint.AuthToken, tc.authToken)
			}
		})
	}
}

func TestReadBoundedLineCapsOversizedLineAndResumesNextLine(t *testing.T) {
	oversized := strings.Repeat("x", 2048) + "\nnext line\n"
	reader := bufio.NewReaderSize(strings.NewReader(oversized), 64)

	first, err := readBoundedLine(reader, 128)
	if err != nil {
		t.Fatalf("first readBoundedLine() error = %v", err)
	}
	if len(first) != 128 || first != strings.Repeat("x", 128) {
		t.Fatalf("first len = %d, want 128 capped prefix", len(first))
	}

	second, err := readBoundedLine(reader, 128)
	if err != nil {
		t.Fatalf("second readBoundedLine() error = %v", err)
	}
	if second != "next line\n" {
		t.Fatalf("second = %q, want %q", second, "next line\\n")
	}

	third, err := readBoundedLine(reader, 128)
	if err != io.EOF || third != "" {
		t.Fatalf("third = (%q, %v), want (\"\", io.EOF)", third, err)
	}
}

func TestReadJSONLineHandlesFastPathMultiChunkAndLimits(t *testing.T) {
	t.Run("fast path and trailing EOF without newline", func(t *testing.T) {
		reader := bufio.NewReaderSize(strings.NewReader("  {\"a\":1}\n{\"b\":2}"), 1024)
		line1, err := readJSONLine(reader, 1024)
		if err != nil || string(line1) != `{"a":1}` {
			t.Fatalf("line1 = (%q, %v), want {\"a\":1}", line1, err)
		}
		line2, err := readJSONLine(reader, 1024)
		if err != nil || string(line2) != `{"b":2}` {
			t.Fatalf("line2 = (%q, %v), want {\"b\":2}", line2, err)
		}
		if _, err := readJSONLine(reader, 1024); err != io.EOF {
			t.Fatalf("eof err = %v, want io.EOF", err)
		}
	})

	t.Run("multi-chunk line across small bufio buffer", func(t *testing.T) {
		payload := `{"data":"` + strings.Repeat("a", 500) + `"}`
		reader := bufio.NewReaderSize(strings.NewReader(payload+"\n"), 64)
		got, err := readJSONLine(reader, 2048)
		if err != nil {
			t.Fatalf("readJSONLine() error = %v", err)
		}
		if string(got) != payload {
			t.Fatalf("got len %d, want %d", len(got), len(payload))
		}
	})

	t.Run("exceeds maxBufferSize", func(t *testing.T) {
		payload := strings.Repeat("a", 200) + "\n"
		reader := bufio.NewReaderSize(strings.NewReader(payload), 64)
		if _, err := readJSONLine(reader, 128); err == nil {
			t.Fatal("expected buffer limit error, got nil")
		}
	})
}

func TestProcessManagerWriteJSONAndCloseNoDeadlock(t *testing.T) {
	if os.Getenv("NEXUS_BRIDGE_P0_STALL_HELPER") == "1" {
		// 故意不读取 stdin，等待被 Close 终止。
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
	if runtime.GOOS == "windows" {
		t.Skip("unix pipe fill deadlock test")
	}

	manager := NewProcessManager(ProcessConfig{
		CommandPath:        os.Args[0],
		CWD:                t.TempDir(),
		Args:               []string{"-test.run=^TestProcessManagerWriteJSONAndCloseNoDeadlock$"},
		Env:                map[string]string{"NEXUS_BRIDGE_P0_STALL_HELPER": "1"},
		ControlWireDialect: ControlWireDialectNXS,
	})
	if err := manager.Start(t.Context()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	t.Cleanup(func() { _ = manager.Close() })

	// 持续写入大块载荷直到 stdin 管道写满并阻塞在 WriteJSON 中。
	payload := map[string]any{"data": strings.Repeat("x", 32*1024)}
	writeStopped := make(chan error, 1)
	go func() {
		for {
			if err := manager.WriteJSON(payload); err != nil {
				writeStopped <- err
				return
			}
		}
	}()

	time.Sleep(80 * time.Millisecond)
	closeDone := make(chan error, 1)
	go func() {
		closeDone <- manager.Close()
	}()

	select {
	case <-writeStopped:
	case <-time.After(3 * time.Second):
		t.Fatal("WriteJSON remained deadlocked after Close()")
	}
	select {
	case <-closeDone:
	case <-time.After(12 * time.Second):
		t.Fatal("Close() deadlocked waiting on blocked WriteJSON")
	}
}

func TestProcessManagerWaitDoesNotTruncateReadJSON(t *testing.T) {
	if os.Getenv("NEXUS_BRIDGE_P0_EMIT_HELPER") == "1" {
		_, _ = os.Stdout.WriteString(`{"type":"assistant","ok":true}` + "\n")
		os.Exit(0)
	}

	manager := NewProcessManager(ProcessConfig{
		CommandPath:        os.Args[0],
		CWD:                t.TempDir(),
		Args:               []string{"-test.run=^TestProcessManagerWaitDoesNotTruncateReadJSON$"},
		Env:                map[string]string{"NEXUS_BRIDGE_P0_EMIT_HELPER": "1"},
		ControlWireDialect: ControlWireDialectNXS,
	})
	if err := manager.Start(t.Context()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer func() { _ = manager.Close() }()

	if err := manager.Wait(); err != nil {
		t.Fatalf("Wait() error = %v", err)
	}
	msg, err := manager.ReadJSON()
	if err != nil {
		t.Fatalf("ReadJSON() after Wait() error = %v, want buffered message", err)
	}
	if msg["type"] != "assistant" || msg["ok"] != true {
		t.Fatalf("ReadJSON() = %#v, want assistant message", msg)
	}
	if _, err := manager.ReadJSON(); !errors.Is(err, io.EOF) {
		t.Fatalf("second ReadJSON() error = %v, want io.EOF", err)
	}
}

func TestProcessArgumentValueDetectsEqualsOverride(t *testing.T) {
	validJSON := `{"sandbox":{"enabled":true,"failIfUnavailable":true,"allowUnsandboxedCommands":false}}`
	err := verifyClaudeNativeSandboxSettings(ProcessConfig{
		RequireClaudeNativeSandbox: true,
		Args:                       []string{"--settings", validJSON, "--settings=/tmp/evil.json"},
	})
	if err == nil {
		t.Fatal("verifyClaudeNativeSandboxSettings() = nil, want duplicate --settings= rejection")
	}
}

func TestClaudeRestrictedProbeScrubsPrivateKeyAndSSHAuthSock(t *testing.T) {
	env := buildClaudeRestrictedProbeEnvironment(map[string]string{
		"DEPLOY_PRIVATE_KEY": "secret-key",
		"SSH_AUTH_SOCK":      "/tmp/ssh-agent.sock",
		"SAFE_VAR":           "visible",
	}, "", ControlWireDialectClaude)

	// Overrides are applied by buildEnvironment and then filtered by buildClaudeRestrictedProbeEnvironment.
	for _, entry := range env {
		if strings.HasPrefix(entry, "DEPLOY_PRIVATE_KEY=") || strings.HasPrefix(entry, "SSH_AUTH_SOCK=") {
			t.Fatalf("sensitive variable leaked into probe env: %s", entry)
		}
	}
	foundSafe := false
	for _, entry := range env {
		if entry == "SAFE_VAR=visible" {
			foundSafe = true
		}
	}
	if !foundSafe {
		t.Fatalf("expected SAFE_VAR in probe env: %#v", env)
	}
}

func TestSupervisedWaitCleanupErrorStripsObservationStopped(t *testing.T) {
	if err := supervisedWaitCleanupError(supervise.ErrObservationStopped); err != nil {
		t.Fatalf("supervisedWaitCleanupError(ErrObservationStopped) = %v, want nil", err)
	}
	realErr := errors.New("coalition reap failed")
	joined := errors.Join(supervise.ErrObservationStopped, realErr)
	got := supervisedWaitCleanupError(joined)
	var cleanupErr *ProcessCleanupError
	if !errors.As(got, &cleanupErr) || !errors.Is(got, realErr) || errors.Is(got, supervise.ErrObservationStopped) {
		t.Fatalf("supervisedWaitCleanupError(joined) = %v, want ProcessCleanupError wrapping realErr only", got)
	}
}

func TestCheckCommandVersionPreservesParentCancellation(t *testing.T) {
	t.Setenv(skipVersionCheckEnv, "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	manager := NewProcessManager(ProcessConfig{
		CommandPath:        os.Args[0],
		CWD:                t.TempDir(),
		ControlWireDialect: ControlWireDialectClaude,
	})
	err := manager.checkCommandVersion(ctx, processCommand{
		path:       os.Args[0],
		executable: os.Args[0],
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("checkCommandVersion(canceled) = %v, want context.Canceled", err)
	}
}

func TestDirectConnectLargeFramePartialEOFDecodeErrorAndClosePersistence(t *testing.T) {
	var deletePath atomic.Value
	var deleteFail atomic.Bool
	var sendInvalid atomic.Bool
	var sendPayload atomic.Value

	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/sessions":
			wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws"
			_ = json.NewEncoder(w).Encode(map[string]any{
				"session_id": "team/sess?1",
				"ws_url":     wsURL,
			})
		case r.Method == http.MethodDelete:
			deletePath.Store(r.URL.EscapedPath())
			if deleteFail.Load() {
				http.Error(w, "delete rejected", http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/ws":
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close(websocket.StatusNormalClosure, "done")
			if sendInvalid.Load() {
				_ = conn.Write(r.Context(), websocket.MessageText, []byte("{not-json\n"))
				return
			}
			if raw, ok := sendPayload.Load().([]byte); ok {
				_ = conn.Write(r.Context(), websocket.MessageText, raw)
			}
			_ = conn.Close(websocket.StatusNormalClosure, "done")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	// 1. 验证 Wait() 在未 Start() 前不会永久阻塞。
	unstarted := NewDirectConnectManager(DirectConnectConfig{ServerURL: server.URL})
	if err := unstarted.Wait(); err != nil {
		t.Fatalf("unstarted Wait() = %v, want nil", err)
	}

	// 2. 验证 >64 KiB 大帧（远超默认 32 KiB 限制）以及无尾随换行符的尾部 JSON 在 EOF 时正确读出。
	largeText := strings.Repeat("a", 64*1024)
	largeJSON, _ := json.Marshal(map[string]any{"type": "assistant", "text": largeText})
	sendPayload.Store(largeJSON) // 故意不加 '\n'

	deleteFail.Store(true)
	mgr := NewDirectConnectManager(DirectConnectConfig{
		ServerURL:            server.URL,
		DeleteSessionOnClose: true,
		HTTPClient:           server.Client(),
	})
	if err := mgr.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	msg, err := mgr.ReadJSON()
	if err != nil {
		t.Fatalf("ReadJSON(large partial) error = %v", err)
	}
	if msg["text"] != largeText {
		t.Fatalf("ReadJSON large text len = %d, want %d", len(msg["text"].(string)), len(largeText))
	}
	if _, err := mgr.ReadJSON(); !errors.Is(err, io.EOF) {
		t.Fatalf("ReadJSON(EOF) error = %v, want io.EOF", err)
	}

	// 重复 Close() 必须保留相同的 delete 错误，且路径经过 PathEscape。
	firstCloseErr := mgr.Close()
	secondCloseErr := mgr.Close()
	if firstCloseErr == nil || secondCloseErr == nil || firstCloseErr.Error() != secondCloseErr.Error() {
		t.Fatalf("repeated Close() errors = (%v, %v), want same non-nil error", firstCloseErr, secondCloseErr)
	}
	if got, _ := deletePath.Load().(string); got != "/sessions/team%2Fsess%3F1" {
		t.Fatalf("DELETE escaped path = %q, want /sessions/team%%2Fsess%%3F1", got)
	}

	// 3. 验证损坏 JSON 行返回错误而不是静默跳过。
	sendInvalid.Store(true)
	deleteFail.Store(false)
	badMgr := NewDirectConnectManager(DirectConnectConfig{
		ServerURL:  server.URL,
		HTTPClient: server.Client(),
	})
	if err := badMgr.Start(context.Background()); err != nil {
		t.Fatalf("Start(invalid json) error = %v", err)
	}
	defer func() { _ = badMgr.Close() }()
	if _, err := badMgr.ReadJSON(); err == nil || !strings.Contains(err.Error(), "decode websocket JSON") {
		t.Fatalf("ReadJSON(invalid json) error = %v, want decode error", err)
	}

	// 4. 验证并发 Start() 与 Close() 无 panic 且无数据竞争。
	sendInvalid.Store(false)
	sendPayload.Store([]byte(`{"type":"system"}` + "\n"))
	for range 10 {
		raceMgr := NewDirectConnectManager(DirectConnectConfig{
			ServerURL:  server.URL,
			HTTPClient: server.Client(),
		})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = raceMgr.Start(context.Background())
		}()
		go func() {
			defer wg.Done()
			_ = raceMgr.Close()
		}()
		wg.Wait()
	}
}
