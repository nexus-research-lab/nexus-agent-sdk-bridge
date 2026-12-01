package client

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/agent"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/internal/transport"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/permission"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/protocol"
)

func TestOptionsTransportConfiguration(t *testing.T) {
	custom := fakeTransport{}
	options := NewOptions().
		WithCLIPath("nxs").
		WithDirectConnect(DirectConnectOptions{URL: "cc://127.0.0.1:1234/token"}).
		WithTransport(custom)

	if options.CLIPath != "nxs" {
		t.Fatalf("CLIPath = %q", options.CLIPath)
	}
	if options.Transport == nil {
		t.Fatal("Transport is nil")
	}
	if options.DirectConnect != nil {
		t.Fatalf("DirectConnect = %#v, want cleared by WithTransport", options.DirectConnect)
	}
	if got := options.processConfig().CommandPath; got != "nxs" {
		t.Fatalf("process command path = %q", got)
	}
}

func TestOptionsRuntimeControlWire(t *testing.T) {
	tests := []struct {
		name    string
		options Options
		want    transport.ControlWireDialect
	}{
		{name: "default", options: NewOptions().WithCLIPath("nxs"), want: transport.ControlWireDialectNXS},
		{name: "Claude", options: NewOptions().WithRuntime(RuntimeClaude).WithCLIPath("claude"), want: transport.ControlWireDialectClaude},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := test.options.processConfig().ControlWireDialect; got != test.want {
				t.Fatalf("control wire dialect = %q, want %q", got, test.want)
			}
		})
	}
}

func TestOptionsWithRuntimeNXSResolvesCommandPath(t *testing.T) {
	t.Run("requires explicit path", func(t *testing.T) {
		t.Setenv("NEXUS_NXS_COMMAND_PATH", "")
		_, err := NewOptions().WithRuntime(RuntimeNXS).normalized()
		if err == nil || !strings.Contains(err.Error(), "NEXUS_NXS_COMMAND_PATH") {
			t.Fatalf("normalized() error = %v, want explicit nxs command path error", err)
		}
	})
	t.Run("uses environment override", func(t *testing.T) {
		t.Setenv("NEXUS_NXS_COMMAND_PATH", "/tmp/custom-nxs")
		if got := NewOptions().WithRuntime(RuntimeNXS).processConfig().CommandPath; got != "/tmp/custom-nxs" {
			t.Fatalf("nxs command path = %q, want env override", got)
		}
	})
	t.Run("keeps explicit path", func(t *testing.T) {
		t.Setenv("NEXUS_NXS_COMMAND_PATH", "/tmp/custom-nxs")
		if got := NewOptions().WithRuntime(RuntimeNXS).WithCLIPath("/tmp/manual-nxs").processConfig().CommandPath; got != "/tmp/manual-nxs" {
			t.Fatalf("nxs command path = %q, want explicit CLIPath", got)
		}
	})
}

func TestOptionsWithRuntimeNXSInjectsDefaultEnv(t *testing.T) {
	config := NewOptions().WithRuntime(RuntimeNXS).WithCLIPath("nxs").processConfig()
	want := map[string]string{
		nxsAPIClearToolResultsEnvName:               "1",
		nxsAPIClearToolUsesEnvName:                  "1",
		nxsAPILocalClearToolHistoryEnvName:          "1",
		nxsAgentSDKDiagnosticsStreamProgressEnvName: "0",
	}
	for key, value := range want {
		if config.Env[key] != value {
			t.Fatalf("%s = %q, want %q; env=%+v", key, config.Env[key], value, config.Env)
		}
	}
	// 调试开关通过 UnsetEnv 真正移除，不再向 config.Env 注入空字符串占位。
	for _, key := range []string{
		nxsAgentSDKDiagnosticsEnvName,
		nxsAgentSDKDebugEnvName,
		nxsAgentSDKProviderDebugBodyEnvName,
	} {
		if _, exists := config.Env[key]; exists {
			t.Fatalf("%s should be scrubbed via UnsetEnv, not set to empty string in Env: %+v", key, config.Env)
		}
		if !stringSliceContains(config.UnsetEnv, key) {
			t.Fatalf("UnsetEnv = %+v, want %s", config.UnsetEnv, key)
		}
	}
	if _, exists := config.Env[processConfigDirEnv]; exists {
		t.Fatalf("RuntimeNXS should not inject %s by default: env=%+v", processConfigDirEnv, config.Env)
	}
	for _, key := range []string{"NEXUS_CACHED_MICROCOMPACT", "NEXUS_PROMPT_CACHE_1H_ELIGIBLE"} {
		if _, ok := config.Env[key]; ok {
			t.Fatalf("%s should require explicit opt-in: env=%+v", key, config.Env)
		}
	}

	// 启用结构化 RuntimeConfig 时，工具历史默认由 nxs 自身与 initialize 承接，不再注入旧版默认 env。
	structured := NewOptions().WithRuntime(RuntimeNXS).WithCLIPath("nxs").
		WithRuntimeConfig(&RuntimeConfig{Version: 1}).
		processConfig()
	for _, key := range []string{
		nxsAPIClearToolResultsEnvName,
		nxsAPIClearToolUsesEnvName,
		nxsAPILocalClearToolHistoryEnvName,
	} {
		if _, exists := structured.Env[key]; exists {
			t.Fatalf("structured RuntimeConfig should not inject legacy %s default: %+v", key, structured.Env)
		}
	}
}

// TestOptionsWithRuntimeNXSPreservesResponsesEnv 验证 bridge 不解释但完整透传 Responses provider 配置。
func TestOptionsWithRuntimeNXSPreservesResponsesEnv(t *testing.T) {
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
	config := NewOptions().
		WithRuntime(RuntimeNXS).
		WithCLIPath("nxs").
		WithEnv(want).
		processConfig()
	for key, value := range want {
		if config.Env[key] != value {
			t.Fatalf("%s = %q, want %q", key, config.Env[key], value)
		}
	}
}

func TestRuntimeNXSCacheOptInDefaultsMatchClaude(t *testing.T) {
	claudeConfig := NewOptions().WithRuntime(RuntimeClaude).WithCLIPath("claude").processConfig()
	nxsConfig := NewOptions().WithRuntime(RuntimeNXS).WithCLIPath("nxs").processConfig()
	for _, key := range []string{
		"NEXUS_CACHED_MICROCOMPACT",
		"NEXUS_PROMPT_CACHE_1H_ELIGIBLE",
	} {
		if _, ok := claudeConfig.Env[key]; ok {
			t.Fatalf("RuntimeClaude %s should be unset by default: env=%+v", key, claudeConfig.Env)
		}
		if _, ok := nxsConfig.Env[key]; ok {
			t.Fatalf("RuntimeNXS %s should match RuntimeClaude opt-in default: env=%+v", key, nxsConfig.Env)
		}
	}
}

func TestOptionsWithRuntimeNXSDoesNotEnableCachedMicrocompactForCustomAnthropicBaseURL(t *testing.T) {
	config := NewOptions().
		WithRuntime(RuntimeNXS).
		WithCLIPath("nxs").
		WithEnv(map[string]string{
			"ANTHROPIC_BASE_URL": "https://open.bigmodel.cn/api/anthropic/v1/messages",
		}).
		processConfig()
	if _, ok := config.Env["NEXUS_CACHED_MICROCOMPACT"]; ok {
		t.Fatalf("NEXUS_CACHED_MICROCOMPACT should require explicit cache-editing opt-in for custom Anthropic base URL; env=%+v", config.Env)
	}

	config = NewOptions().
		WithRuntime(RuntimeNXS).
		WithCLIPath("nxs").
		WithEnv(map[string]string{
			"ANTHROPIC_BASE_URL":        "https://open.bigmodel.cn/api/anthropic/v1/messages",
			"NEXUS_CACHED_MICROCOMPACT": "0",
		}).
		processConfig()
	if config.Env["NEXUS_CACHED_MICROCOMPACT"] != "0" {
		t.Fatalf("NEXUS_CACHED_MICROCOMPACT explicit override = %q, want preserved 0; env=%+v",
			config.Env["NEXUS_CACHED_MICROCOMPACT"],
			config.Env)
	}

	config = NewOptions().
		WithRuntime(RuntimeNXS).
		WithCLIPath("nxs").
		WithEnv(map[string]string{
			"ANTHROPIC_BASE_URL":        "https://api.anthropic.com",
			"NEXUS_CACHED_MICROCOMPACT": "1",
		}).
		processConfig()
	if config.Env["NEXUS_CACHED_MICROCOMPACT"] != "1" {
		t.Fatalf("NEXUS_CACHED_MICROCOMPACT explicit override = %q, want preserved 1; env=%+v",
			config.Env["NEXUS_CACHED_MICROCOMPACT"],
			config.Env)
	}
}

func TestOptionsWithRuntimeNXSAllowsDefaultEnvOverride(t *testing.T) {
	config := NewOptions().
		WithRuntime(RuntimeNXS).
		WithCLIPath("nxs").
		WithEnv(map[string]string{
			"NEXUS_CACHED_MICROCOMPACT":                 "0",
			nxsAPIClearToolResultsEnvName:               "",
			nxsAPILocalClearToolHistoryEnvName:          "0",
			"NEXUS_PROMPT_CACHE_1H_ELIGIBLE":            "0",
			"NEXUS_PROMPT_CACHE_1H_ALLOWLIST":           "agent:*",
			nxsAgentSDKDiagnosticsEnvName:               "stderr",
			nxsAgentSDKDiagnosticsStreamProgressEnvName: "1",
		}).
		processConfig()
	if config.Env["NEXUS_CACHED_MICROCOMPACT"] != "0" ||
		config.Env[nxsAPIClearToolResultsEnvName] != "" ||
		config.Env[nxsAPILocalClearToolHistoryEnvName] != "0" ||
		config.Env["NEXUS_PROMPT_CACHE_1H_ELIGIBLE"] != "0" ||
		config.Env["NEXUS_PROMPT_CACHE_1H_ALLOWLIST"] != "agent:*" ||
		config.Env[nxsAgentSDKDiagnosticsEnvName] != "stderr" ||
		config.Env[nxsAgentSDKDiagnosticsStreamProgressEnvName] != "1" {
		t.Fatalf("nxs default env override failed: %+v", config.Env)
	}
	if stringSliceContains(config.UnsetEnv, nxsAgentSDKDiagnosticsEnvName) {
		t.Fatalf("explicitly overridden %s should not be in UnsetEnv: %+v", nxsAgentSDKDiagnosticsEnvName, config.UnsetEnv)
	}
	if config.Env[nxsAPIClearToolUsesEnvName] != "1" {
		t.Fatalf("nxs tool use clear default missing: %+v", config.Env)
	}
}

func TestOptionsRejectUnsupportedRuntimeKind(t *testing.T) {
	_, err := NewOptions().WithRuntime(RuntimeKind("unknown")).normalized()
	if err == nil || !strings.Contains(err.Error(), "unsupported runtime kind") {
		t.Fatalf("normalized() error = %v, want unsupported runtime kind", err)
	}
}

func TestProcessOptionsExposeOfficialCLIFlags(t *testing.T) {
	options := NewOptions().
		WithPathToClaudeCodeExecutable("/opt/claude-code").
		WithExecutable("node").
		WithExecutableArgs("--loader", "tsx").
		WithResume("parent-session").
		WithSessionID("00000000-0000-0000-0000-000000000001").
		WithResumeSessionAt("11111111-1111-1111-1111-111111111111").
		WithTitle("bridge session").
		WithDebugFile("/tmp/bridge.log")

	config := options.processConfig()
	if config.CommandPath != "node" {
		t.Fatalf("command path = %q, want node", config.CommandPath)
	}
	wantPrefix := []string{"--loader", "tsx", "/opt/claude-code"}
	if len(config.Args) < len(wantPrefix) {
		t.Fatalf("args = %#v, want prefix %#v", config.Args, wantPrefix)
	}
	for i, want := range wantPrefix {
		if config.Args[i] != want {
			t.Fatalf("args[%d] = %q, want %q in %#v", i, config.Args[i], want, config.Args)
		}
	}
	assertArgValue(t, config.Args, "--resume", "parent-session")
	assertArgValue(t, config.Args, "--session-id", "00000000-0000-0000-0000-000000000001")
	assertArgValue(t, config.Args, "--resume-session-at", "11111111-1111-1111-1111-111111111111")
	assertArgValue(t, config.Args, "--name", "bridge session")
	assertArg(t, config.Args, "--debug")
	assertArgValue(t, config.Args, "--debug-file", "/tmp/bridge.log")
}

func TestClaudeResumeUsesExistingTranscriptPath(t *testing.T) {
	configDir := t.TempDir()
	projectDir := filepath.Join(configDir, "projects", "shared-project")
	if err := os.MkdirAll(projectDir, 0o700); err != nil {
		t.Fatalf("创建 transcript 目录失败: %v", err)
	}
	resumeID := "22222222-2222-4222-8222-222222222222"
	transcriptPath := filepath.Join(projectDir, resumeID+".jsonl")
	if err := os.WriteFile(transcriptPath, []byte("{}\n"), 0o600); err != nil {
		t.Fatalf("写入 transcript 失败: %v", err)
	}

	claude := NewOptions().
		WithRuntime(RuntimeClaude).
		WithCLIPath("claude").
		WithEnv(map[string]string{nexusConfigDirEnv: configDir}).
		WithResume(resumeID).
		processConfig()
	assertArgValue(t, claude.Args, "--resume", transcriptPath)

	nxs := NewOptions().
		WithRuntime(RuntimeNXS).
		WithCLIPath("nxs").
		WithEnv(map[string]string{nexusConfigDirEnv: configDir}).
		WithResume(resumeID).
		processConfig()
	assertArgValue(t, nxs.Args, "--resume", resumeID)
}

func TestSettingsObjectAndSandboxBecomeInlineSettings(t *testing.T) {
	enabled := true
	allowLocalBinding := true
	allowAppleEvents := true
	allowGitConfig := true
	options := NewOptions().
		WithCLIPath("nxs").
		WithSettingsObject(map[string]any{
			"model": "sonnet",
		}).
		WithSandbox(SandboxSettings{
			Enabled:          &enabled,
			EnabledPlatforms: []string{"macos"},
			AllowAppleEvents: &allowAppleEvents,
			Filesystem:       &SandboxFilesystemConfig{AllowGitConfig: &allowGitConfig},
			Network: &SandboxNetworkConfig{
				DeniedDomains:     []string{"blocked.example"},
				AllowLocalBinding: &allowLocalBinding,
				AllowMachLookup:   []string{"com.example.service*"},
			},
			Extra: map[string]any{"mode": "strict"},
		})

	raw := argValue(t, options.processConfig().Args, "--settings")
	var settings map[string]any
	if err := json.Unmarshal([]byte(raw), &settings); err != nil {
		t.Fatalf("settings JSON decode: %v\nraw=%s", err, raw)
	}
	if settings["model"] != "sonnet" {
		t.Fatalf("settings.model = %#v", settings["model"])
	}
	sandbox, ok := settings["sandbox"].(map[string]any)
	if !ok {
		t.Fatalf("settings.sandbox = %#v", settings["sandbox"])
	}
	if sandbox["enabled"] != true {
		t.Fatalf("sandbox.enabled = %#v", sandbox["enabled"])
	}
	if sandbox["allowAppleEvents"] != true {
		t.Fatalf("sandbox.allowAppleEvents = %#v", sandbox["allowAppleEvents"])
	}
	filesystem, ok := sandbox["filesystem"].(map[string]any)
	if !ok || filesystem["allowGitConfig"] != true {
		t.Fatalf("sandbox.filesystem.allowGitConfig = %#v, want true", sandbox["filesystem"])
	}
	if sandbox["mode"] != "strict" {
		t.Fatalf("sandbox.mode = %#v", sandbox["mode"])
	}
	network, ok := sandbox["network"].(map[string]any)
	if !ok || network["allowLocalBinding"] != true {
		t.Fatalf("sandbox.network = %#v", sandbox["network"])
	}
	if network["deniedDomains"] == nil || network["allowMachLookup"] == nil {
		t.Fatalf("sandbox.network missing complete fields: %#v", network)
	}
}

func TestInlineSettingsMergeSandbox(t *testing.T) {
	enabled := true
	options := NewOptions().
		WithCLIPath("nxs").
		WithSettings(`{"model":"sonnet","permissions":{"allow":["Read(*)"]}}`).
		WithSandbox(SandboxSettings{Enabled: &enabled})

	raw := argValue(t, options.processConfig().Args, "--settings")
	var settings map[string]any
	if err := json.Unmarshal([]byte(raw), &settings); err != nil {
		t.Fatalf("settings JSON decode: %v\nraw=%s", err, raw)
	}
	if settings["model"] != "sonnet" {
		t.Fatalf("settings.model = %#v", settings["model"])
	}
	if _, ok := settings["sandbox"].(map[string]any); !ok {
		t.Fatalf("settings.sandbox = %#v", settings["sandbox"])
	}
}

func TestSandboxPreservesExplicitEmptyLists(t *testing.T) {
	options := NewOptions().
		WithCLIPath("nxs").
		WithSandbox(SandboxSettings{EnabledPlatforms: []string{}})

	raw := argValue(t, options.processConfig().Args, "--settings")
	var settings map[string]any
	if err := json.Unmarshal([]byte(raw), &settings); err != nil {
		t.Fatalf("settings JSON decode: %v\nraw=%s", err, raw)
	}
	sandboxSettings, ok := settings["sandbox"].(map[string]any)
	if !ok {
		t.Fatalf("settings.sandbox = %#v", settings["sandbox"])
	}
	platforms, exists := sandboxSettings["enabledPlatforms"]
	if !exists {
		t.Fatal("sandbox.enabledPlatforms explicit empty list was omitted")
	}
	if values, ok := platforms.([]any); !ok || len(values) != 0 {
		t.Fatalf("sandbox.enabledPlatforms = %#v, want []", platforms)
	}

	data, err := json.Marshal(SandboxNetworkConfig{})
	if err != nil {
		t.Fatalf("marshal network config: %v", err)
	}
	var network map[string]any
	if err := json.Unmarshal(data, &network); err != nil {
		t.Fatalf("unmarshal network config: %v", err)
	}
	for _, key := range []string{"allowedDomains", "deniedDomains"} {
		value, ok := network[key]
		if !ok {
			t.Fatalf("network.%s was omitted: %#v", key, network)
		}
		items, ok := value.([]any)
		if !ok || len(items) != 0 {
			t.Fatalf("network.%s = %#v, want []", key, value)
		}
	}
}

func TestOptionsRejectInvalidCombinations(t *testing.T) {
	enabled := true
	transportConflict := NewOptions()
	transportConflict.Transport = fakeTransport{}
	transportConflict.DirectConnect = &DirectConnectOptions{URL: "cc://127.0.0.1:1234/token"}
	tests := []struct {
		name    string
		options Options
		wantErr error
	}{
		{
			name: "settings path with structured settings",
			options: NewOptions().WithCLIPath("nxs").WithSettings("/tmp/settings.json").WithSandbox(
				SandboxSettings{Enabled: &enabled},
			),
		},
		{
			name: "invalid tool preview format",
			options: NewOptions().WithCLIPath("nxs").WithToolConfig(ToolConfig{
				AskUserQuestion: &AskUserQuestionToolConfig{PreviewFormat: QuestionPreviewFormat("pdf")},
			}),
		},
		{
			name:    "executable args without executable",
			options: NewOptions().WithCLIPath("nxs").WithExecutableArgs("--loader", "tsx"),
		},
		{
			name:    "transport and direct connect",
			options: transportConflict,
			wantErr: errTransportDirectConnectConflict,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := test.options.normalized()
			if err == nil || test.wantErr != nil && !errors.Is(err, test.wantErr) {
				t.Fatalf("normalized() error = %v, want validation failure", err)
			}
		})
	}
}

type fakeTransport struct{}

func (fakeTransport) Start(context.Context) error { return nil }
func (fakeTransport) ReadJSON() (map[string]any, error) {
	return nil, errors.New("not implemented")
}
func (fakeTransport) WriteJSON(any) error { return nil }
func (fakeTransport) EndInput() error     { return nil }
func (fakeTransport) Interrupt() error    { return nil }
func (fakeTransport) Wait() error         { return nil }
func (fakeTransport) Close() error        { return nil }

func assertArg(t *testing.T, args []string, flag string) {
	t.Helper()
	for _, arg := range args {
		if arg == flag {
			return
		}
	}
	t.Fatalf("missing arg %q in %#v", flag, args)
}

func assertArgValue(t *testing.T, args []string, flag string, want string) {
	t.Helper()
	got := argValue(t, args, flag)
	if got != want {
		t.Fatalf("%s = %q, want %q in %#v", flag, got, want, args)
	}
}

func argValue(t *testing.T, args []string, flag string) string {
	t.Helper()
	for i, arg := range args {
		if arg == flag {
			if i+1 >= len(args) {
				t.Fatalf("%s has no value in %#v", flag, args)
			}
			return args[i+1]
		}
	}
	t.Fatalf("missing arg %q in %#v", flag, args)
	return ""
}

func TestAgentDefinitionToMapAndClone(t *testing.T) {
	background := true
	definition := agent.Definition{
		Description:     "review code",
		Prompt:          "Review the change.",
		Tools:           []string{"Read"},
		DisallowedTools: []string{"Write"},
		Model:           "sonnet",
		MCPServers:      []any{map[string]any{"name": "slack"}},
		Skills:          []string{"review"},
		InitialPrompt:   "Start here.",
		MaxTurns:        3,
		Background:      &background,
		Memory:          "project",
		Effort:          "high",
		PermissionMode:  permission.ModePlan,
	}

	payload := definition.ToMap()
	if payload["background"] != true || payload["permissionMode"] != permission.ModePlan || len(payload["mcpServers"].([]any)) != 1 {
		t.Fatalf("ToMap() = %#v", payload)
	}
	for _, key := range []string{"mcp_servers", "permission_mode", "disallowed_tools", "initial_prompt", "max_turns"} {
		if _, ok := payload[key]; ok {
			t.Fatalf("payload contains non-CC key %q", key)
		}
	}

	clone := definition.Clone()
	definition.Tools[0] = "Changed"
	definition.DisallowedTools[0] = "Changed"
	definition.MCPServers[0] = "changed"
	definition.Skills[0] = "changed"
	*clone.Background = false

	if clone.Tools[0] != "Read" || clone.DisallowedTools[0] != "Write" || clone.Skills[0] != "review" || !*definition.Background {
		t.Fatalf("clone did not isolate mutable fields: clone=%#v orig.bg=%v", clone, *definition.Background)
	}
	if got := payload["mcpServers"].([]any)[0].(map[string]any)["name"]; got != "slack" {
		t.Fatalf("payload mcpServers mutated to %q, want clone", got)
	}
}

func TestErrAbortedAndCancellation(t *testing.T) {
	if err := abortError(context.Canceled); !errors.Is(err, ErrAborted) || !errors.Is(err, context.Canceled) {
		t.Fatalf("abortError(Canceled) = %v", err)
	}
	if errors.Is(abortError(context.DeadlineExceeded), ErrAborted) {
		t.Fatal("abortError(DeadlineExceeded) unexpectedly matched ErrAborted")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stream := &Stream{core: newSessionCore(Options{})}
	if _, err := stream.Recv(ctx); !errors.Is(err, ErrAborted) || !errors.Is(err, context.Canceled) {
		t.Fatalf("Recv(canceled) = %v, want ErrAborted+Canceled", err)
	}

	core := newSessionCore(Options{})
	core.setReadError(context.Canceled)
	close(core.streams.readDone)
	if err := core.Wait(); !errors.Is(err, ErrAborted) || !errors.Is(err, context.Canceled) {
		t.Fatalf("Wait(canceled) = %v, want ErrAborted+Canceled", err)
	}
}

func TestStreamResultReturnsLastStreamStopDiagnostics(t *testing.T) {
	core := newSessionCore(Options{})
	streams := core.streams
	streams.messages <- protocol.ReceivedMessage{
		Type:      protocol.MessageTypeStreamEvent,
		SessionID: "session-1",
		Stream: &protocol.StreamEvent{
			Event: map[string]any{
				"type":    "message_start",
				"message": map[string]any{"id": "assistant-1", "model": "kimi-k2.6"},
			},
		},
	}
	streams.messages <- protocol.ReceivedMessage{
		Type:      protocol.MessageTypeStreamEvent,
		SessionID: "session-1",
		Stream: &protocol.StreamEvent{
			Event: map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "tool_use"}},
		},
	}
	streams.messages <- protocol.ReceivedMessage{
		Type:      protocol.MessageTypeStreamEvent,
		SessionID: "session-1",
		Stream:    &protocol.StreamEvent{Event: map[string]any{"type": "message_stop"}},
	}
	streams.messages <- protocol.ReceivedMessage{Type: protocol.MessageTypeTaskProgress, SessionID: "session-1"}
	close(streams.messages)
	close(streams.readDone)

	stream := &Stream{core: core}
	_, err := stream.Result(context.Background())
	var streamErr *StreamClosedBeforeTerminalError
	if !errors.Is(err, ErrNoResult) || errors.Is(err, io.EOF) || !errors.As(err, &streamErr) {
		t.Fatalf("Result() error = %T %v, want StreamClosedBeforeTerminalError wrapping ErrNoResult", err, err)
	}
	stop := streamErr.LastStreamStop
	if !stop.Observed || stop.MessageIndex != 3 || stop.MessagesAfter != 1 || stop.StopReason != "tool_use" ||
		stop.SessionID != "session-1" || stop.MessageID != "assistant-1" || stop.Model != "kimi-k2.6" ||
		!strings.Contains(err.Error(), "messages_after_last_stream_stop=1") {
		t.Fatalf("LastStreamStop = %+v err=%v", stop, err)
	}
}

func TestSessionCapabilities(t *testing.T) {
	nxsSession := &Session{core: newSessionCore(Options{})}
	for _, cap := range []Capability{
		CapabilitySendOptions, CapabilityTypedUsage, CapabilityTerminalCategory,
		CapabilityInternalContext, CapabilityStopTask, CapabilityInProcessMCP,
		CapabilitySessionFork, CapabilitySendTaskMessage, CapabilityAutoDream,
	} {
		if !nxsSession.Supports(cap) {
			t.Fatalf("nxs Supports(%s) = false, want true", cap)
		}
	}
	for _, negotiated := range []Capability{CapabilityHookResponseAck, CapabilityMessageExecutionPolicy, CapabilitySubagentControl} {
		if nxsSession.Supports(negotiated) {
			t.Fatalf("Supports(%s) = true before negotiation", negotiated)
		}
	}
	if _, err := nxsSession.Control().ControlSubagent(context.Background(), "tool-1", "list", nil); !errors.Is(err, ErrUnsupportedCapability) {
		t.Fatalf("unnegotiated ControlSubagent() = %v, want ErrUnsupportedCapability", err)
	}
	nxsSession.core.lifecycle.setInitializeResponse(initializeSnapshot{
		ProtocolCapabilities: []string{
			hookResponseAckProtocolCapability,
			messageExecutionPolicyProtocolCapability,
			subagentControlProtocolCapability,
		},
	})
	for _, negotiated := range []Capability{CapabilityHookResponseAck, CapabilityMessageExecutionPolicy, CapabilitySubagentControl} {
		if !nxsSession.Supports(negotiated) {
			t.Fatalf("Supports(%s) = false after negotiation", negotiated)
		}
	}

	claude := &Session{core: newSessionCore(Options{Runtime: RuntimeOptions{Kind: RuntimeClaude}})}
	if !claude.Supports(CapabilityStopTask) || !claude.Supports(CapabilityInProcessMCP) || !claude.Supports(CapabilitySessionFork) {
		t.Fatal("Claude missing baseline capabilities")
	}
	if claude.Supports(CapabilitySendTaskMessage) || claude.Supports(CapabilityAutoDream) {
		t.Fatal("Claude advertised nxs-only capabilities")
	}
	if err := claude.Control().SendTaskMessage(context.Background(), "task-1", "continue", "continue"); !errors.Is(err, ErrUnsupportedCapability) {
		t.Fatalf("Claude SendTaskMessage() = %v, want ErrUnsupportedCapability", err)
	}
	if _, err := claude.Control().TryAutoDream(context.Background()); !errors.Is(err, ErrUnsupportedCapability) {
		t.Fatalf("Claude TryAutoDream() = %v, want ErrUnsupportedCapability", err)
	}
}
