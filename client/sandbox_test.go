package client

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/permission"
)

func TestSandboxPermissionBoundaryTransport(t *testing.T) {
	for _, tc := range []struct {
		name              string
		raw               any
		include, accepted bool
	}{
		{name: "legacy", accepted: true},
		{name: "ordinary", raw: "tool", include: true, accepted: true},
		{name: "escape", raw: "sandbox_escape", include: true, accepted: true},
		{name: "network", raw: "sandbox_network", include: true, accepted: true},
		{name: "unknown", raw: "future_boundary", include: true},
		{name: "malformed", raw: 42, include: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			core := newSessionCoreWithTransport(Options{Callbacks: CallbackOptions{PermissionHandler: func(_ context.Context, request permission.Request) (permission.Decision, error) {
				calls++
				if tc.include && string(request.Boundary) != tc.raw {
					t.Fatalf("lost boundary: %q", request.Boundary)
				}
				if !request.RequiresHuman || request.ToolUseID != "exact-call" || request.Review == nil || request.Review.Rationale != "review evidence" {
					t.Fatalf("lost exact review context: %+v", request)
				}
				return permission.Allow(nil, nil), nil
			}}}, newScriptedTransport())
			request := map[string]any{"tool_name": "Bash", "tool_use_id": "exact-call", "requires_human": true, "review": map[string]any{"status": "needs_approval", "rationale": "review evidence"}}
			if tc.include {
				request["permission_boundary"] = tc.raw
			}
			result := core.resolvePermissionRequest(context.Background(), request)
			if (calls == 1) != tc.accepted {
				t.Fatalf("handler calls=%d accepted=%v", calls, tc.accepted)
			}
			if !tc.accepted && result["behavior"] != "deny" {
				t.Fatalf("unknown boundary was not denied: %#v", result)
			}
		})
	}
}

func TestRequiredSandboxNegotiationBeforePrompt(t *testing.T) {
	for _, supported := range []bool{false, true} {
		name := "unsupported"
		if supported {
			name = "supported"
		}
		t.Run(name, func(t *testing.T) {
			tr := newScriptedTransport()
			core := newSessionCoreWithTransport(Options{Transport: tr, Sandbox: &SandboxSettings{RequireSandbox: true, Filesystem: &SandboxFilesystemConfig{DenyWrite: []string{"/protected"}}}, Runtime: RuntimeOptions{Kind: RuntimeNXS, InitializeTimeout: time.Second}}, tr)
			defer func() { _ = core.Disconnect(context.Background()) }()
			done := make(chan error, 1)
			go func() { done <- core.ConnectWithPrompt(context.Background(), "hello") }()
			req := receiveWrite(t, tr)
			assertInitializeRequest(t, req)
			if req["request"].(map[string]any)["required_sandbox"] != true {
				t.Fatal("missing trusted initialize requirement")
			}
			policy, ok := req["request"].(map[string]any)["sandbox_policy"].(map[string]any)
			if !ok {
				t.Fatal("host resource policy missing from initialize")
			}
			fs, ok := policy["filesystem"].(map[string]any)
			if !ok {
				t.Fatal("filesystem policy missing")
			}
			denied, ok := fs["denyWrite"].([]any)
			if !ok || len(denied) != 1 || denied[0] != "/protected" {
				t.Fatalf("host deny lost: %v", fs)
			}

			caps := []string{}
			if supported {
				caps = append(caps, requiredSandboxProtocolCapability)
			}
			tr.pushRead(successfulInitializeResponse(map[string]any{"session_id": "sandbox-session", "protocol_capabilities": caps}))
			if supported {
				user := receiveWrite(t, tr)
				if user["type"] != "user" {
					t.Fatalf("expected prompt: %v", user)
				}
			}
			err := receiveDone(t, done)
			if (err == nil) != supported {
				t.Fatalf("supported=%v error=%v", supported, err)
			}
			if !supported {
				select {
				case write := <-tr.writes:
					if write["type"] == "user" {
						t.Fatal("sent prompt before capability confirmation")
					}
				default:
				}
			}
			if !supported && core.isConnected() {
				t.Fatal("unsupported runtime remained connected")
			}
		})
	}
}

func TestRequiredSandboxConcurrentSendDuringInitialize(t *testing.T) {
	tr := newScriptedTransport()
	core := newSessionCoreWithTransport(Options{Transport: tr, Sandbox: &SandboxSettings{RequireSandbox: true, RequireFileTools: true}, Runtime: RuntimeOptions{Kind: RuntimeNXS, InitializeTimeout: time.Second}}, tr)
	defer func() { _ = core.Disconnect(context.Background()) }()
	done := make(chan error, 1)
	go func() { done <- core.Connect(context.Background()) }()
	assertInitializeRequest(t, receiveWrite(t, tr))
	// transport 已连接但运行时尚未确认能力；所有用户消息路径都必须拒绝。
	if err := core.Query(context.Background(), "too early"); err == nil {
		t.Fatal("Query entered unconfirmed runtime")
	}
	if err := core.SendRawMessage(context.Background(), map[string]any{"type": "user"}, ""); err == nil {
		t.Fatal("raw send bypassed negotiation")
	}
	if err := core.sendInternalRawMessage(map[string]any{"type": "user"}, ""); err == nil {
		t.Fatal("internal continuation bypassed negotiation")
	}
	select {
	case w := <-tr.writes:
		t.Fatalf("message sent before confirmation: %v", w)
	default:
	}
	tr.pushRead(successfulInitializeResponse(map[string]any{"session_id": "ready", "protocol_capabilities": []string{requiredSandboxProtocolCapability, sandboxFileToolsProtocolCapability}}))
	if err := receiveDone(t, done); err != nil {
		t.Fatal(err)
	}
	if err := core.Query(context.Background(), "after confirmation"); err != nil {
		t.Fatal(err)
	}
	if w := receiveWrite(t, tr); w["type"] != "user" {
		t.Fatalf("missing admitted message: %v", w)
	}
}

// resourceSandboxSettings 创建独立资源请求，scratch 的生命周期仍由测试宿主拥有。
func resourceSandboxSettings(t *testing.T) *SandboxSettings {
	t.Helper()
	return &SandboxSettings{RequireSandbox: true, RequireFileTools: true,
		Resources: &SandboxResourcePolicy{Version: 1, WriteScope: SandboxWriteScopeReadOnly, ScratchRoot: t.TempDir()},
	}
}

// TestSandboxResourcesHostAuthority 校验复制、普通 settings 和进程替换边界。
func TestSandboxResourcesHostAuthority(t *testing.T) {
	settings := resourceSandboxSettings(t)
	settings.Extra = map[string]any{"resources": map[string]any{"write_scope": "all"}}
	options := NewOptions().WithSandbox(*settings)
	settings.Resources.WriteScope = SandboxWriteScopeWorkspaceWrite
	if options.Sandbox.Resources.WriteScope != SandboxWriteScopeReadOnly {
		t.Fatal("source mutation changed resource policy")
	}
	for _, encode := range []func() ([]byte, error){
		func() ([]byte, error) { return json.Marshal(options.Sandbox) },
		func() ([]byte, error) { return json.Marshal(sandboxSettingsMap(options.Sandbox)) },
	} {
		encoded, err := encode()
		if err != nil {
			t.Fatal(err)
		}
		var ordinary map[string]any
		if err := json.Unmarshal(encoded, &ordinary); err != nil {
			t.Fatal(err)
		}
		if _, exists := ordinary["resources"]; exists {
			t.Fatal("host resources leaked into ordinary settings")
		}
	}
	next := options
	next.Sandbox = cloneSandboxSettings(options.Sandbox)
	next.Sandbox.Resources.WriteScope = SandboxWriteScopeWorkspaceWrite
	if reason, required := restartReasonForReconfigure(options, next); !required || reason != RestartReasonSandboxPolicyChanged {
		t.Fatal("resource change did not require replacement")
	}
	for _, kind := range []RuntimeKind{RuntimeNXS, RuntimeClaude} {
		core := newSessionCore(Options{Runtime: RuntimeOptions{Kind: kind}})
		core.lifecycle.setInitializeResponse(initializeSnapshot{ProtocolCapabilities: []string{sandboxResourcesProtocolCapability}})
		if core.supports(CapabilitySandboxResources) != (kind == RuntimeNXS) {
			t.Fatal("resource capability attributed to wrong runtime")
		}
	}
}

// TestSandboxResourcesRejectBeforeTransport 阻止无效合同启动传输或进入用户任务。
func TestSandboxResourcesRejectBeforeTransport(t *testing.T) {
	for _, name := range []string{"base", "files", "version", "scope", "scratch", "escape", "write_grant", "claude"} {
		t.Run(name, func(t *testing.T) {
			settings := resourceSandboxSettings(t)
			kind := RuntimeNXS
			switch name {
			case "base":
				settings.RequireSandbox = false
			case "files":
				settings.RequireFileTools = false
			case "version":
				settings.Resources.Version = 2
			case "scope":
				settings.Resources.WriteScope = "full-access"
			case "scratch":
				settings.Resources.ScratchRoot = "relative"
			case "escape":
				yes := true
				settings.AllowUnsandboxedCommands = &yes
			case "write_grant":
				settings.Filesystem = &SandboxFilesystemConfig{AllowWrite: []string{t.TempDir()}}
			case "claude":
				kind = RuntimeClaude
			}
			tr := newScriptedTransport()
			core := newSessionCoreWithTransport(Options{Transport: tr, Sandbox: settings, Runtime: RuntimeOptions{Kind: kind}}, tr)
			if err := core.ConnectWithPrompt(context.Background(), "must not send"); err == nil || core.isConnected() {
				t.Fatal("invalid resource policy admitted")
			}
			select {
			case write := <-tr.writes:
				t.Fatalf("invalid policy reached transport: %v", write)
			default:
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if err := core.Disconnect(ctx); err != nil {
				t.Fatalf("rejected configuration did not finish cleanup: %v", err)
			}
		})
	}
}

// TestSandboxResourcesNegotiationBeforePrompt 资源能力不能替代命令和文件确认。
func TestSandboxResourcesNegotiationBeforePrompt(t *testing.T) {
	for _, tc := range []struct {
		name     string
		caps     []string
		accepted bool
	}{
		{"missing", nil, false},
		{"command_and_file", []string{requiredSandboxProtocolCapability, sandboxFileToolsProtocolCapability}, false},
		{"resources_only", []string{sandboxResourcesProtocolCapability}, false},
		{"all", []string{requiredSandboxProtocolCapability, sandboxFileToolsProtocolCapability, sandboxResourcesProtocolCapability}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := newScriptedTransport()
			core := newSessionCoreWithTransport(Options{Transport: tr, Sandbox: resourceSandboxSettings(t), Runtime: RuntimeOptions{Kind: RuntimeNXS, InitializeTimeout: time.Second}}, tr)
			defer core.Disconnect(context.Background())
			done := make(chan error, 1)
			go func() { done <- core.ConnectWithPrompt(context.Background(), "resource task") }()
			request := receiveWrite(t, tr)
			assertInitializeRequest(t, request)
			body := request["request"].(map[string]any)
			resources, ok := body["required_sandbox_resources"].(map[string]any)
			if !ok || resources["write_scope"] != "read-only" || resources["scratch_root"] != core.options.Sandbox.Resources.ScratchRoot {
				t.Fatalf("missing independent resources: %v", body)
			}
			tr.pushRead(successfulInitializeResponse(map[string]any{"session_id": "resources", "protocol_capabilities": tc.caps}))
			if tc.accepted && receiveWrite(t, tr)["type"] != "user" {
				t.Fatal("accepted request did not send prompt")
			}
			err := receiveDone(t, done)
			if (err == nil) != tc.accepted {
				t.Fatalf("accepted=%v error=%v", tc.accepted, err)
			}
			if !tc.accepted {
				var unsupported *UnsupportedCapabilityError
				if !errors.As(err, &unsupported) || core.isConnected() {
					t.Fatalf("missing typed rejection or still connected: %v", err)
				}
				select {
				case write := <-tr.writes:
					t.Fatalf("task write after rejection: %v", write)
				default:
				}
			}
		})
	}
}

func claudeNativeSandboxOptions() Options {
	enabled := true
	failIfUnavailable := true
	allowUnsandboxed := false
	return NewOptions().
		WithRuntime(RuntimeClaude).
		WithCLIPath("claude").
		WithSandbox(SandboxSettings{
			RequireClaudeNativeSandbox: true,
			Enabled:                    &enabled,
			FailIfUnavailable:          &failIfUnavailable,
			AllowUnsandboxedCommands:   &allowUnsandboxed,
			AutoAllowBashIfSandboxed:   &enabled,
		})
}

func TestClaudeNativeSandboxPreservesBashAndInstallsFailClosedSettings(t *testing.T) {
	options := claudeNativeSandboxOptions()
	resolved, serializedMCP, err := options.resolveForLaunch(true)
	if err != nil {
		t.Fatal(err)
	}
	args := buildProcessTransportArgs(resolved, serializedMCP)
	if countArg(args, "--restricted") != 0 {
		t.Fatalf("native command sandbox unexpectedly removed Claude tools: %v", args)
	}
	settings := buildProcessTransportSettingsValue(resolved)
	for _, expected := range []string{`"enabled":true`, `"failIfUnavailable":true`, `"allowUnsandboxedCommands":false`} {
		if !strings.Contains(settings, expected) {
			t.Fatalf("settings %q missing %s", settings, expected)
		}
	}
	config := options.processConfig()
	if !config.RequireClaudeNativeSandbox || config.RequireClaudeRestricted {
		t.Fatalf("native process contract = %+v", config)
	}
	if !newSessionCore(options).supports(CapabilityClaudeNativeSandbox) {
		t.Fatal("native sandbox capability was not exposed")
	}
}

func TestClaudeNativeSandboxRejectsBypassAndWeakSettings(t *testing.T) {
	tests := []struct {
		name    string
		options Options
		wantErr string
	}{
		{
			name:    "bypass mode",
			options: claudeNativeSandboxOptions().WithPermissionMode(permission.ModeBypassPermissions),
			wantErr: "cannot be combined with bypass permissions",
		},
		{
			name: "disabled",
			options: NewOptions().WithRuntime(RuntimeClaude).WithCLIPath("claude").WithSandbox(SandboxSettings{
				RequireClaudeNativeSandbox: true,
				FailIfUnavailable:          boolPointer(true),
				AllowUnsandboxedCommands:   boolPointer(false),
			}),
			wantErr: "requires sandbox.enabled=true",
		},
		{
			name:    "override settings",
			options: claudeNativeSandboxOptions().WithExtraArgs(map[string]string{"settings": "{}"}),
			wantErr: "cannot be overridden",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := test.options.normalized()
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("error = %v, want %q", err, test.wantErr)
			}
		})
	}
}

func TestClaudeNativeSandboxRejectsOtherRuntimeAndOldRestrictedMode(t *testing.T) {
	for name, options := range map[string]Options{
		"nxs": NewOptions().WithRuntime(RuntimeNXS).WithCLIPath("nxs").WithSandbox(SandboxSettings{
			RequireClaudeNativeSandbox: true,
			Enabled:                    boolPointer(true),
			FailIfUnavailable:          boolPointer(true),
			AllowUnsandboxedCommands:   boolPointer(false),
		}),
		"mixed": claudeNativeSandboxOptions().WithSandbox(SandboxSettings{
			RequireClaudeNativeSandbox: true,
			RequireClaudeRestricted:    true,
			Enabled:                    boolPointer(true),
			FailIfUnavailable:          boolPointer(true),
			AllowUnsandboxedCommands:   boolPointer(false),
		}),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := options.normalized()
			if err == nil {
				t.Fatal("invalid native sandbox contract accepted")
			}
			var unsupported *UnsupportedCapabilityError
			if name == "nxs" && (!errors.As(err, &unsupported) || unsupported.Capability != CapabilityClaudeNativeSandbox) {
				t.Fatalf("error = %v, want native capability rejection", err)
			}
		})
	}
}

func boolPointer(value bool) *bool { return &value }

func claudeRestrictedOptions() Options {
	return NewOptions().
		WithRuntime(RuntimeClaude).
		WithCLIPath("claude").
		WithSandbox(SandboxSettings{RequireClaudeRestricted: true})
}

func TestClaudeRestrictedLaunchContractAddsFlag(t *testing.T) {
	options := claudeRestrictedOptions()
	resolved, serializedMCP, err := options.resolveForLaunch(true)
	if err != nil {
		t.Fatal(err)
	}
	if got := countArg(buildProcessTransportArgs(resolved, serializedMCP), "--restricted"); got != 1 {
		t.Fatalf("Claude args contain --restricted %d times, want once: %v", got, buildProcessTransportArgs(resolved, serializedMCP))
	}
	if _, leaked := sandboxSettingsMap(resolved.Sandbox)["requireClaudeRestricted"]; leaked {
		t.Fatal("typed host requirement leaked into Claude ordinary settings")
	}
	fingerprint, err := options.OptionsFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	without := NewOptions().WithRuntime(RuntimeClaude).WithCLIPath("claude")
	withoutFingerprint, err := without.OptionsFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if fingerprint.SandboxContract == withoutFingerprint.SandboxContract {
		t.Fatal("Claude restricted requirement was omitted from restart-sensitive fingerprint")
	}
	if config := options.processConfig(); !config.RequireClaudeRestricted {
		t.Fatal("Claude restricted process admission did not carry the typed probe requirement")
	}
}

func TestClaudeRestrictedCapabilityIsTypedAndRuntimeScoped(t *testing.T) {
	core := newSessionCore(claudeRestrictedOptions())
	if !core.supports(CapabilityClaudeRestricted) {
		t.Fatal("Claude restricted capability not reported for typed launch contract")
	}
	fullAccess := NewOptions().
		WithRuntime(RuntimeClaude).
		WithCLIPath("claude").
		WithPermissionMode(permission.ModeBypassPermissions)
	fullCore := newSessionCore(fullAccess)
	if fullCore.supports(CapabilityClaudeRestricted) {
		t.Fatal("Full Access unexpectedly claimed Claude restricted capability")
	}
	resolved, serializedMCP, err := fullAccess.resolveForLaunch(true)
	if err != nil {
		t.Fatal(err)
	}
	if countArg(buildProcessTransportArgs(resolved, serializedMCP), "--restricted") != 0 {
		t.Fatal("Full Access unexpectedly received --restricted")
	}
	if config := fullAccess.processConfig(); config.RequireClaudeRestricted {
		t.Fatal("Full Access unexpectedly enabled the Claude restricted probe")
	}
}

func TestClaudeRestrictedRejectsUnsupportedOrConflictingOptions(t *testing.T) {
	tests := []struct {
		name    string
		options Options
		wantCap Capability
		wantErr string
	}{
		{
			name:    "nxs",
			options: NewOptions().WithRuntime(RuntimeNXS).WithCLIPath("nxs").WithSandbox(SandboxSettings{RequireClaudeRestricted: true}),
			wantCap: CapabilityClaudeRestricted,
		},
		{
			name: "bypass",
			options: claudeRestrictedOptions().WithPermissionMode(
				permission.ModeBypassPermissions,
			),
			wantErr: "cannot be combined with bypass permissions",
		},
		{
			name:    "untyped extra",
			options: NewOptions().WithRuntime(RuntimeClaude).WithCLIPath("claude").WithExtraBoolArgs("restricted"),
			wantErr: "must be requested with SandboxSettings.RequireClaudeRestricted",
		},
		{
			name:    "duplicate typed extra",
			options: claudeRestrictedOptions().WithExtraBoolArgs("--restricted"),
			wantErr: "exactly once",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := test.options.normalized()
			if err == nil {
				t.Fatal("invalid Claude restricted options were accepted")
			}
			if test.wantCap != "" {
				var unsupported *UnsupportedCapabilityError
				if !errors.As(err, &unsupported) || unsupported.Capability != test.wantCap {
					t.Fatalf("error = %v, want %s capability rejection", err, test.wantCap)
				}
			}
			if test.wantErr != "" && !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("error = %v, want %q", err, test.wantErr)
			}
		})
	}
}

func TestClaudeRestrictedChangeRequiresRuntimeReplacement(t *testing.T) {
	current := NewOptions().WithRuntime(RuntimeClaude).WithCLIPath("claude")
	next := claudeRestrictedOptions()
	if reason, required := restartReasonForReconfigure(current, next); !required || reason != RestartReasonSandboxPolicyChanged {
		t.Fatalf("restricted launch change = (%s, %v), want sandbox policy restart", reason, required)
	}
}

func TestClaudeRestrictedInvalidOptionFailsBeforeTransport(t *testing.T) {
	transport := newScriptedTransport()
	core := newSessionCoreWithTransport(Options{
		Transport: transport,
		Runtime: RuntimeOptions{
			Kind:           RuntimeClaude,
			PermissionMode: permission.ModeBypassPermissions,
		},
		Sandbox: &SandboxSettings{RequireClaudeRestricted: true},
	}, transport)
	if err := core.Connect(context.Background()); err == nil {
		t.Fatal("bypass and Claude restricted were admitted")
	}
	if core.isConnected() {
		t.Fatal("invalid Claude restricted session remained connected")
	}
	select {
	case write := <-transport.writes:
		t.Fatalf("invalid Claude restricted option reached transport: %v", write)
	default:
	}
}

func countArg(args []string, want string) int {
	count := 0
	for _, arg := range args {
		if arg == want {
			count++
		}
	}
	return count
}
