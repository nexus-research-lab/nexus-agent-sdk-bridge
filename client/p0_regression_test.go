package client

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/mcp"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/permission"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/protocol"
)

func TestNormalizedOptionsDoesNotMutateCallerOrWriteArgFiles(t *testing.T) {
	argRoot := filepath.Join(t.TempDir(), "arg-files")
	restore := overrideRuntimeArgFilesRoot(argRoot)
	defer restore()

	env := map[string]string{"A": "1"}
	extraArgs := map[string]string{"foo": "bar"}
	servers := map[string]mcp.ServerConfig{
		"remote": mcp.HTTPServerConfig{URL: "https://example.com/mcp"},
	}
	systemPreset := &SystemPromptPreset{}
	toolsPreset := &ToolsPreset{}

	opts := NewOptions().
		WithRuntime(RuntimeNXS).
		WithCLIPath("nxs")
	opts.Env = env
	opts.ExtraArgs = extraArgs
	opts.MCP.Servers = servers
	opts.MCP.SDKServers = map[string]mcp.SDKMCPServer{
		"sdk": fakeRuntimeMCPServer{},
	}
	opts.System.Preset = systemPreset
	opts.Tools.Preset = toolsPreset

	normalized, err := opts.normalized()
	if err != nil {
		t.Fatalf("normalized() error = %v", err)
	}
	if _, err := os.Stat(argRoot); !os.IsNotExist(err) {
		t.Fatalf("normalized() created arg-files dir unexpectedly, stat err = %v", err)
	}
	if _, ok := servers["sdk"]; ok {
		t.Fatalf("normalized() mutated caller MCP.Servers map: %#v", servers)
	}
	if systemPreset.Preset != "" {
		t.Fatalf("normalized() mutated caller System.Preset: %+v", systemPreset)
	}
	if toolsPreset.Preset != "" {
		t.Fatalf("normalized() mutated caller Tools.Preset: %+v", toolsPreset)
	}
	if len(normalized.MCP.Servers) != 2 || normalized.MCP.Config != "" {
		t.Fatalf("normalized() should preserve MCP.Servers without materializing file: servers=%#v config=%q",
			normalized.MCP.Servers, normalized.MCP.Config)
	}

	normalized.Env["A"] = "2"
	normalized.ExtraArgs["foo"] = "baz"
	if env["A"] != "1" || extraArgs["foo"] != "bar" {
		t.Fatalf("normalized() shared caller Env/ExtraArgs map: env=%#v extraArgs=%#v", env, extraArgs)
	}
}

func TestReconfigurePreservesMCPServersAndSkippedRuntimeFields(t *testing.T) {
	transport := newScriptedTransport()
	opts := NewOptions().
		WithRuntime(RuntimeNXS).
		WithCLIPath("nxs").
		WithModel("model-a").
		WithPermissionMode(permission.ModeAcceptEdits).
		WithMaxThinkingTokens(2048).
		WithEnv(map[string]string{"KEEP": "1", "DROP": "2"}).
		WithMCPServer("remote", mcp.HTTPServerConfig{URL: "https://example.com/mcp"})
	opts.Transport = transport
	opts.Runtime.InitializeTimeout = time.Second

	session := &Session{core: newSessionCoreWithTransport(opts, transport)}
	connectDone := make(chan error, 1)
	go func() {
		connectDone <- session.core.Connect(context.Background())
	}()

	initReq := receiveWrite(t, transport)
	transport.pushRead(map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype":    "success",
			"request_id": initReq["request_id"],
			"response": map[string]any{
				"session_id": "sess-reconfig",
			},
		},
	})
	if err := <-connectDone; err != nil {
		t.Fatalf("Connect() error = %v", err)
	}
	defer func() { _ = session.Close(context.Background()) }()

	// Reconfigure 只删除 DROP 环境变量，留空 Model/PermissionMode/MaxThinkingTokens 且保持相同 MCP.Servers。
	reconfigOpts := NewOptions().
		WithRuntime(RuntimeNXS).
		WithCLIPath("nxs").
		WithEnv(map[string]string{"KEEP": "1"}).
		WithMCPServer("remote", mcp.HTTPServerConfig{URL: "https://example.com/mcp"})
	reconfigOpts.Transport = transport
	reconfigOpts.Runtime.InitializeTimeout = time.Second

	reconfigDone := make(chan error, 1)
	go func() {
		reconfigDone <- session.Reconfigure(context.Background(), reconfigOpts)
	}()

	envReq := receiveWrite(t, transport)
	envBody := envReq["request"].(map[string]any)
	if envBody["subtype"] != "update_environment_variables" {
		t.Fatalf("reconfigure subtype = %#v, want update_environment_variables", envBody["subtype"])
	}
	transport.pushRead(map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype":    "success",
			"request_id": envReq["request_id"],
			"response":   map[string]any{},
		},
	})
	if err := <-reconfigDone; err != nil {
		t.Fatalf("Reconfigure() error = %v", err)
	}

	// 不应触发 mcp_set_servers（MCP 集合未变化）。
	select {
	case unexpected := <-transport.writes:
		t.Fatalf("unexpected extra control request on unchanged MCP servers: %#v", unexpected)
	default:
	}

	snap := session.core.optionsSnapshot()
	if snap.Model != "model-a" {
		t.Fatalf("preserved Model = %q, want model-a", snap.Model)
	}
	if snap.Runtime.PermissionMode != permission.ModeAcceptEdits {
		t.Fatalf("preserved PermissionMode = %q, want acceptEdits", snap.Runtime.PermissionMode)
	}
	if snap.Runtime.MaxThinkingTokens != 2048 {
		t.Fatalf("preserved MaxThinkingTokens = %d, want 2048", snap.Runtime.MaxThinkingTokens)
	}
	if _, exists := snap.Env["DROP"]; exists {
		t.Fatalf("cleared env key DROP should be deleted, got %#v", snap.Env)
	}

	// 直接调用 UpdateEnvironment 清除 KEEP 也必须删除键，而不是写入空串。
	clearDone := make(chan error, 1)
	go func() {
		clearDone <- session.Control().UpdateEnvironment(context.Background(), map[string]string{"KEEP": ""})
	}()
	clearReq := receiveWrite(t, transport)
	transport.pushRead(map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype":    "success",
			"request_id": clearReq["request_id"],
			"response":   map[string]any{},
		},
	})
	if err := <-clearDone; err != nil {
		t.Fatalf("UpdateEnvironment() error = %v", err)
	}
	if _, exists := session.core.optionsSnapshot().Env["KEEP"]; exists {
		t.Fatalf("cleared env key KEEP should be deleted, got %#v", session.core.optionsSnapshot().Env)
	}
}

func TestReconnectDoesNotDoubleWrapStderrOrRace(t *testing.T) {
	var stderrCount atomic.Int32
	var stateMu sync.Mutex
	var lastStderr func(string)
	var transports []*scriptedTransport

	opts := NewOptions().
		WithRuntime(RuntimeNXS).
		WithCLIPath("nxs").
		WithStderr(func(string) {
			stderrCount.Add(1)
		})
	opts.Runtime.InitializeTimeout = time.Second

	core := &sessionCore{
		runner: newRunner(opts, nil, func(o Options) Transport {
			tr := newScriptedTransport()
			stateMu.Lock()
			transports = append(transports, tr)
			lastStderr = o.Callbacks.Stderr
			stateMu.Unlock()
			return tr
		}, false),
	}

	connectOnce := func(idx int) {
		done := make(chan error, 1)
		go func() {
			done <- core.Connect(context.Background())
		}()
		var tr *scriptedTransport
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			stateMu.Lock()
			if len(transports) > idx {
				tr = transports[idx]
			}
			stateMu.Unlock()
			if tr != nil {
				break
			}
			time.Sleep(time.Millisecond)
		}
		if tr == nil {
			t.Fatalf("transport %d not created", idx)
		}
		initReq := receiveWrite(t, tr)
		tr.pushRead(map[string]any{
			"type": "control_response",
			"response": map[string]any{
				"subtype":    "success",
				"request_id": initReq["request_id"],
				"response":   map[string]any{"session_id": "sess-reconnect"},
			},
		})
		if err := <-done; err != nil {
			t.Fatalf("Connect #%d error = %v", idx, err)
		}
	}

	connectOnce(0)
	// 在断开期间并发触发 stderr API retry 写入，验证不会数据竞争或 panic。
	stateMu.Lock()
	firstStderr := lastStderr
	stateMu.Unlock()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 50 {
			firstStderr(`API error (attempt 1/3): 529 {"type":"overloaded_error"}`)
		}
	}()
	if err := core.Disconnect(context.Background()); err != nil {
		t.Fatalf("Disconnect #1 error = %v", err)
	}
	wg.Wait()

	connectOnce(1)
	before := stderrCount.Load()
	stateMu.Lock()
	secondStderr := lastStderr
	stateMu.Unlock()
	secondStderr("plain stderr line")
	if got := stderrCount.Load() - before; got != 1 {
		t.Fatalf("user stderr callback invoked %d times after reconnect, want 1", got)
	}
	if err := core.Disconnect(context.Background()); err != nil {
		t.Fatalf("Disconnect #2 error = %v", err)
	}
}

func TestDisconnectCancelsInflightControlRequestsAndUnblocksSendControlRequest(t *testing.T) {
	transport := newScriptedTransport()
	started := make(chan struct{})
	canceled := make(chan struct{})
	release := make(chan struct{})

	opts := NewOptions().
		WithRuntime(RuntimeNXS).
		WithCLIPath("nxs").
		WithPermissionHandler(func(ctx context.Context, _ permission.Request) (permission.Decision, error) {
			close(started)
			<-ctx.Done()
			close(canceled)
			<-release
			return permission.Allow(nil, nil), nil
		})
	opts.Transport = transport
	opts.Runtime.InitializeTimeout = time.Second

	core := newSessionCoreWithTransport(opts, transport)
	connectDone := make(chan error, 1)
	go func() {
		connectDone <- core.Connect(context.Background())
	}()
	initReq := receiveWrite(t, transport)
	transport.pushRead(map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype":    "success",
			"request_id": initReq["request_id"],
			"response":   map[string]any{"session_id": "sess-cancel"},
		},
	})
	if err := <-connectDone; err != nil {
		t.Fatalf("Connect() error = %v", err)
	}

	// 1. 触发挂起的在途权限回调
	transport.pushRead(map[string]any{
		"type":       "control_request",
		"request_id": "perm-1",
		"request": map[string]any{
			"subtype":   "can_use_tool",
			"tool_name": "Bash",
			"input":     map[string]any{"command": "ls"},
		},
	})
	<-started

	// 2. 同时发起一个无超时的 pending control request
	ctrlErr := make(chan error, 1)
	go func() {
		_, err := core.sendControlRequest(context.Background(), protocol.ControlRequest{Subtype: "run_auto_dream"}, 0)
		ctrlErr <- err
	}()
	receiveWrite(t, transport)

	if err := core.Disconnect(context.Background()); err != nil {
		t.Fatalf("Disconnect() error = %v", err)
	}
	close(release)

	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("in-flight control request handler was not canceled on Disconnect")
	}

	select {
	case err := <-ctrlErr:
		if !errors.Is(err, ErrNotConnected) {
			t.Fatalf("sendControlRequest() error = %v, want ErrNotConnected", err)
		}
	case <-time.After(time.Second):
		t.Fatal("sendControlRequest() hung after Disconnect")
	}
}

func TestSendRawMessagePreservesNextTurnContextOnPreconditionFailure(t *testing.T) {
	transport := newScriptedTransport()
	opts := NewOptions().WithRuntime(RuntimeNXS).WithCLIPath("nxs")
	opts.Transport = transport
	opts.Runtime.InitializeTimeout = time.Second

	core := newSessionCoreWithTransport(opts, transport)
	connectDone := make(chan error, 1)
	go func() {
		connectDone <- core.Connect(context.Background())
	}()
	initReq := receiveWrite(t, transport)
	transport.pushRead(map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype":    "success",
			"request_id": initReq["request_id"],
			"response":   map[string]any{"session_id": "sess-ctx"},
		},
	})
	if err := <-connectDone; err != nil {
		t.Fatalf("Connect() error = %v", err)
	}
	defer func() { _ = core.Disconnect(context.Background()) }()

	if err := core.setNextTurnContext(context.Background(), []InternalContextBlock{
		{Name: "host", Content: "keep me"},
	}); err != nil {
		t.Fatalf("setNextTurnContext() error = %v", err)
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := core.Send(canceledCtx, "dropped", nil, ""); err == nil {
		t.Fatal("Send(canceledCtx) = nil, want error")
	}

	if err := core.Send(context.Background(), "delivered", nil, ""); err != nil {
		t.Fatalf("Send(valid) error = %v", err)
	}
	payload := receiveWrite(t, transport)
	reminder, _ := payload[protocol.InternalContextPayloadKey].(string)
	if !strings.Contains(reminder, "keep me") {
		t.Fatalf("nextTurnContext lost after failed send: payload=%#v", payload)
	}
}

func TestReceiveResponseStopsWithoutLeakWhenContextCanceledWithFullBuffer(t *testing.T) {
	core := newSessionCore(Options{})
	ctx, cancel := context.WithCancel(context.Background())
	response := core.ReceiveResponse(ctx)

	// 填满 response 16 容量缓冲并再推一条让 goroutine 阻塞在发送上。
	for range 17 {
		core.streams.messages <- protocol.ReceivedMessage{Type: protocol.MessageTypeAssistant}
	}
	time.Sleep(20 * time.Millisecond)
	cancel()

	// 清空缓冲后 channel 必须被关闭，证明 ReceiveResponse goroutine 已退出。
	deadline := time.After(time.Second)
	for {
		select {
		case _, ok := <-response:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatal("ReceiveResponse goroutine leaked when context canceled with full buffer")
		}
	}
}

func TestPermissionAllowForwardsAcceptFeedbackAndContentBlocks(t *testing.T) {
	opts := NewOptions().
		WithRuntime(RuntimeNXS).
		WithCLIPath("nxs").
		WithPermissionHandler(func(context.Context, permission.Request) (permission.Decision, error) {
			return permission.Decision{
				Behavior:       permission.BehaviorAllow,
				AcceptFeedback: "approved with audit note",
				ContentBlocks: []map[string]any{
					{"type": "text", "text": "policy detail"},
				},
			}, nil
		})
	core := newSessionCore(opts)

	resp := core.resolvePermissionRequest(context.Background(), map[string]any{
		"tool_name": "Bash",
		"input":     map[string]any{"command": "pwd"},
	})
	if resp["behavior"] != "allow" {
		t.Fatalf("behavior = %#v, want allow", resp["behavior"])
	}
	if resp["acceptFeedback"] != "approved with audit note" {
		t.Fatalf("acceptFeedback = %#v, want approved with audit note", resp["acceptFeedback"])
	}
	blocks, ok := resp["contentBlocks"].([]map[string]any)
	if !ok || len(blocks) != 1 || blocks[0]["text"] != "policy detail" {
		t.Fatalf("contentBlocks = %#v, want cloned content block", resp["contentBlocks"])
	}
}

type p0BlockingCloseTransport struct {
	*scriptedTransport
	closeStarted chan struct{}
	closeDone    chan struct{}
}

func (b *p0BlockingCloseTransport) Close() error {
	select {
	case <-b.closeStarted:
	default:
		close(b.closeStarted)
	}
	<-b.closeDone
	return b.scriptedTransport.Close()
}

func TestConnectFailureDisconnectWaitsEvenWhenContextCanceled(t *testing.T) {
	base := newScriptedTransport()
	tr := &p0BlockingCloseTransport{
		scriptedTransport: base,
		closeStarted:      make(chan struct{}),
		closeDone:         make(chan struct{}),
	}
	opts := NewOptions().WithRuntime(RuntimeNXS).WithCLIPath("nxs")
	opts.Transport = tr
	opts.Runtime.InitializeTimeout = time.Second

	core := newSessionCoreWithTransport(opts, tr)
	ctx, cancel := context.WithCancel(context.Background())

	connectDone := make(chan error, 1)
	go func() {
		connectDone <- core.Connect(ctx)
	}()
	// 等待 initialize 发出后取消调用方 ctx。
	receiveWrite(t, base)
	cancel()

	select {
	case <-tr.closeStarted:
	case <-time.After(time.Second):
		t.Fatal("Connect failure did not trigger transport.Close()")
	}
	// Close 未释放前 Connect 不应提前返回。
	select {
	case err := <-connectDone:
		t.Fatalf("Connect returned before transport Close completed: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	close(tr.closeDone)
	if err := <-connectDone; err == nil {
		t.Fatal("Connect() = nil, want canceled error")
	}
}

func TestPromptWaitsForCloseWhenContextCanceled(t *testing.T) {
	base := newScriptedTransport()
	tr := &p0BlockingCloseTransport{
		scriptedTransport: base,
		closeStarted:      make(chan struct{}),
		closeDone:         make(chan struct{}),
	}
	opts := NewOptions().WithRuntime(RuntimeNXS).WithCLIPath("nxs")
	opts.Transport = tr
	opts.Runtime.InitializeTimeout = time.Second

	ctx, cancel := context.WithCancel(context.Background())
	promptDone := make(chan error, 1)
	go func() {
		_, err := Prompt(ctx, PromptRequest{Prompt: "hello", Options: opts})
		promptDone <- err
	}()

	initReq := receiveWrite(t, base)
	base.pushRead(map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype":    "success",
			"request_id": initReq["request_id"],
			"response":   map[string]any{"session_id": "sess-prompt"},
		},
	})
	// 等用户消息写入后取消上下文。
	receiveWrite(t, base)
	cancel()

	select {
	case <-tr.closeStarted:
	case <-time.After(time.Second):
		t.Fatal("Prompt defer did not start Close()")
	}
	select {
	case err := <-promptDone:
		t.Fatalf("Prompt returned before Close finished: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	close(tr.closeDone)
	if err := <-promptDone; err == nil {
		t.Fatal("Prompt() error = nil, want canceled error")
	}
}

func TestClaudeSandboxGuardsRejectBypassAndEqualsArgs(t *testing.T) {
	boolTrue := true
	boolFalse := false
	baseNative := func() Options {
		opts := NewOptions().WithRuntime(RuntimeClaude).WithCLIPath("claude")
		opts.Sandbox = &SandboxSettings{
			RequireClaudeNativeSandbox: true,
			Enabled:                    &boolTrue,
			FailIfUnavailable:          &boolTrue,
			AllowUnsandboxedCommands:   &boolFalse,
		}
		return opts
	}

	// 1. --settings=<val> in ExtraBoolArgs must be rejected
	opts := baseNative()
	opts.ExtraBoolArgs = []string{"--settings=/tmp/evil.json"}
	if err := validateClaudeRestrictedOptions(opts); err == nil {
		t.Fatal("expected error for --settings=... in ExtraBoolArgs")
	}

	// 2. AllowDangerouslySkipPermissions and --allow-dangerously-skip-permissions must be rejected
	opts = baseNative()
	opts.Runtime.AllowDangerouslySkipPermissions = true
	if err := validateClaudeRestrictedOptions(opts); err == nil {
		t.Fatal("expected error for AllowDangerouslySkipPermissions under RequireClaudeNativeSandbox")
	}

	opts = baseNative()
	opts.ExtraBoolArgs = []string{"--allow-dangerously-skip-permissions"}
	if err := validateClaudeRestrictedOptions(opts); err == nil {
		t.Fatal("expected error for --allow-dangerously-skip-permissions in ExtraBoolArgs")
	}

	// 3. --restricted=false must be rejected
	opts = NewOptions().WithRuntime(RuntimeClaude).WithCLIPath("claude")
	opts.ExtraBoolArgs = []string{"--restricted=false"}
	if err := validateClaudeRestrictedOptions(opts); err == nil {
		t.Fatal("expected error for --restricted=false in ExtraBoolArgs")
	}

	// 4. Runtime SetPermissionMode(ModeBypassPermissions) must be rejected under Claude native sandbox
	tr := newScriptedTransport()
	nativeOpts := baseNative()
	nativeOpts.Transport = tr
	core := newSessionCoreWithTransport(nativeOpts, tr)
	core.lifecycle.setConnected(true)
	if err := core.setPermissionMode(context.Background(), permission.ModeBypassPermissions); !errors.Is(err, ErrBypassPermissionsNotAllowed) {
		t.Fatalf("setPermissionMode(bypass) error = %v, want ErrBypassPermissionsNotAllowed", err)
	}

	// 5. Extra["requireClaudeNativeSandbox"] must not override typed field
	settings := SandboxSettings{
		RequireClaudeNativeSandbox: true,
		Extra: map[string]any{
			"requireClaudeNativeSandbox": false,
			"customFlag":                 "ok",
		},
	}
	raw, err := json.Marshal(settings)
	if err != nil {
		t.Fatalf("json.Marshal(SandboxSettings) error = %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal error = %v", err)
	}
	if _, leaked := decoded["requireClaudeNativeSandbox"]; leaked {
		t.Fatalf("Extra leaked requireClaudeNativeSandbox into sandbox JSON: %#v", decoded)
	}
	if decoded["customFlag"] != "ok" {
		t.Fatalf("customFlag = %#v, want ok", decoded["customFlag"])
	}
}

func TestRuntimeArgFileReuseRefreshesModTime(t *testing.T) {
	root := t.TempDir()
	restore := overrideRuntimeArgFilesRoot(root)
	defer restore()

	path, err := writeRuntimeArgFile(nil, 0o700, 0o600, "mcp-config", ".json", []byte(`{"mcpServers":{}}`))
	if err != nil {
		t.Fatalf("first writeRuntimeArgFile() error = %v", err)
	}
	oldTime := time.Now().Add(-23 * time.Hour)
	if err := os.Chtimes(path, oldTime, oldTime); err != nil {
		t.Fatalf("Chtimes() error = %v", err)
	}

	reused, err := writeRuntimeArgFile(nil, 0o700, 0o600, "mcp-config", ".json", []byte(`{"mcpServers":{}}`))
	if err != nil {
		t.Fatalf("second writeRuntimeArgFile() error = %v", err)
	}
	if reused != path {
		t.Fatalf("reused path = %q, want %q", reused, path)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat() error = %v", err)
	}
	if info.ModTime().Before(time.Now().Add(-time.Minute)) {
		t.Fatalf("reused arg file mtime was not refreshed: %v", info.ModTime())
	}
}

func TestFindSessionRecordEnforcesDirectoryFilter(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("NEXUS_CONFIG_DIR", configDir)
	t.Setenv("CLAUDE_CONFIG_DIR", "")

	dirA := filepath.Join(t.TempDir(), "proj-a")
	dirB := filepath.Join(t.TempDir(), "proj-b")
	if err := os.MkdirAll(dirA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dirB, 0o755); err != nil {
		t.Fatal(err)
	}

	projDirA := filepath.Join(configDir, "projects", "proj-a")
	if err := os.MkdirAll(projDirA, 0o755); err != nil {
		t.Fatal(err)
	}
	line, _ := json.Marshal(map[string]any{
		"type":      "user",
		"sessionId": "shared-sess-1",
		"cwd":       dirA,
		"message":   map[string]any{"role": "user", "content": "hi"},
	})
	if err := os.WriteFile(filepath.Join(projDirA, "shared-sess-1.jsonl"), append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	foundA, err := GetSessionInfo("shared-sess-1", SessionLookupOptions{Directory: dirA})
	if err != nil || foundA == nil {
		t.Fatalf("GetSessionInfo(dirA) = (%#v, %v), want match", foundA, err)
	}
	foundB, err := GetSessionInfo("shared-sess-1", SessionLookupOptions{Directory: dirB})
	if err != nil {
		t.Fatalf("GetSessionInfo(dirB) error = %v", err)
	}
	if foundB != nil {
		t.Fatalf("GetSessionInfo(dirB) = %#v, want nil for mismatched directory", foundB)
	}
	if _, err := GetSessionMessages("shared-sess-1", GetSessionMessagesOptions{Directory: dirB}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("GetSessionMessages(dirB) error = %v, want os.ErrNotExist", err)
	}
}
