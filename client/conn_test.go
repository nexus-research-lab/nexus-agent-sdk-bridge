package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/mcp"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/permission"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/protocol"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/supervision"
)

func TestConnectWithPromptAllowsClaudePromptBeforeSystemInit(t *testing.T) {
	transport := newScriptedTransport()
	core := newSessionCoreWithTransport(
		Options{
			Transport: transport,
			Runtime:   RuntimeOptions{Kind: RuntimeClaude, InitializeTimeout: time.Second},
		},
		transport,
	)

	done := make(chan error, 1)
	go func() {
		done <- core.ConnectWithPrompt(context.Background(), "hello")
	}()
	defer func() {
		_ = core.Disconnect(context.Background())
	}()

	assertInitializeRequest(t, receiveWrite(t, transport))
	transport.pushRead(successfulInitializeResponse(map[string]any{}))

	userWrite := receiveWrite(t, transport)
	if userWrite["type"] != "user" || userWrite["session_id"] != "default" {
		t.Fatalf("user write = %#v, want default session before system init", userWrite)
	}
	if err := receiveDone(t, done); err != nil {
		t.Fatalf("ConnectWithPrompt() error = %v", err)
	}

	transport.pushRead(map[string]any{
		"type":       "system",
		"subtype":    "init",
		"session_id": "session-from-init",
	})
	if got := waitForSessionID(t, core, "session-from-init"); got != "session-from-init" {
		t.Fatalf("session ID after system init = %q, want session-from-init", got)
	}
}

func TestConnectWithPromptDefaultRuntimeWaitsForNXSSystemInitSession(t *testing.T) {
	transport := newScriptedTransport()
	options := Options{
		Transport: transport,
		Runtime: RuntimeOptions{
			InitializeTimeout: time.Second,
		},
	}
	core := newSessionCoreWithTransport(options, transport)

	done := make(chan error, 1)
	go func() {
		done <- core.ConnectWithPrompt(context.Background(), "hello")
	}()
	defer func() {
		_ = core.Disconnect(context.Background())
	}()

	assertInitializeRequest(t, receiveWrite(t, transport))
	transport.pushRead(successfulInitializeResponse(map[string]any{}))

	select {
	case err := <-done:
		t.Fatalf("ConnectWithPrompt() returned before system init: %v", err)
	case write := <-transport.writes:
		t.Fatalf("unexpected write before system init: %#v", write)
	case <-time.After(50 * time.Millisecond):
	}

	transport.pushRead(map[string]any{
		"type":       "system",
		"subtype":    "init",
		"session_id": "session-from-init",
	})

	userWrite := receiveWrite(t, transport)
	if userWrite["type"] != "user" || userWrite["session_id"] != "session-from-init" {
		t.Fatalf("user write = %#v, want session-from-init", userWrite)
	}
	if err := receiveDone(t, done); err != nil {
		t.Fatalf("ConnectWithPrompt() error = %v", err)
	}
}

func TestConnectIncludesRuntimeStartupDiagnosticsOnInitialSessionTimeout(t *testing.T) {
	transport := newScriptedTransport()
	transport.stderrTail = `API error (attempt 1/11): 529 {"type":"overloaded_error","message":"[1305] 当前访问量过大，请稍后再试"}`
	core := newSessionCoreWithTransport(
		Options{
			Transport: transport,
			Runtime:   RuntimeOptions{InitializeTimeout: 20 * time.Millisecond},
		},
		transport,
	)

	done := make(chan error, 1)
	go func() {
		done <- core.Connect(context.Background())
	}()
	defer func() {
		_ = core.Disconnect(context.Background())
	}()

	assertInitializeRequest(t, receiveWrite(t, transport))
	transport.pushRead(successfulInitializeResponse(map[string]any{}))

	err := receiveDone(t, done)
	if err == nil {
		t.Fatal("Connect() error = nil, want timeout")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Connect() error = %v, want context deadline exceeded", err)
	}
	message := err.Error()
	for _, want := range []string{"provider_error=server_overload", "overloaded_error", "context deadline exceeded"} {
		if !strings.Contains(message, want) {
			t.Fatalf("Connect() error = %q, want %q", message, want)
		}
	}
}

func TestConnectWithPromptUsesInitializeResponseSession(t *testing.T) {
	transport := newScriptedTransport()
	core := newSessionCoreWithTransport(
		Options{
			Transport: transport,
			Runtime:   RuntimeOptions{InitializeTimeout: time.Second},
		},
		transport,
	)

	done := make(chan error, 1)
	go func() {
		done <- core.ConnectWithPrompt(context.Background(), "hello")
	}()
	defer func() {
		_ = core.Disconnect(context.Background())
	}()

	assertInitializeRequest(t, receiveWrite(t, transport))
	transport.pushRead(successfulInitializeResponse(map[string]any{
		"session_id": "session-from-control",
	}))

	userWrite := receiveWrite(t, transport)
	if userWrite["type"] != "user" || userWrite["session_id"] != "session-from-control" {
		t.Fatalf("user write = %#v, want session-from-control", userWrite)
	}
	if err := receiveDone(t, done); err != nil {
		t.Fatalf("ConnectWithPrompt() error = %v", err)
	}
}

func TestSendUsesExplicitSessionIDOption(t *testing.T) {
	transport := &capturingTransport{}
	core := newSessionCoreWithTransport(NewOptions().WithSessionID("explicit-session"), transport)
	core.lifecycle.setConnected(true)

	if err := core.Send(context.Background(), "hello", nil, ""); err != nil {
		t.Fatalf("Send() error = %v", err)
	}
	if got := transport.writes[0]["session_id"]; got != "explicit-session" {
		t.Fatalf("session_id = %#v, want explicit-session", got)
	}
}

func TestSendSlashCommandUsesNormalUserMessage(t *testing.T) {
	transport := &capturingTransport{}
	core := newSessionCoreWithTransport(NewOptions().WithSessionID("session-slash"), transport)
	core.lifecycle.setConnected(true)

	if err := core.Send(context.Background(), "/review target", nil, ""); err != nil {
		t.Fatalf("Send() error = %v", err)
	}
	if len(transport.writes) != 1 {
		t.Fatalf("writes = %#v, want one user message", transport.writes)
	}
	payload := transport.writes[0]
	if payload["type"] != "user" || payload["session_id"] != "session-slash" {
		t.Fatalf("payload = %#v, want normal user envelope", payload)
	}
	message, ok := payload["message"].(map[string]any)
	if !ok || message["role"] != "user" || message["content"] != "/review target" {
		t.Fatalf("message = %#v, want slash text as ordinary user content", payload["message"])
	}
	if _, hasControlSubtype := payload["subtype"]; hasControlSubtype {
		t.Fatalf("payload = %#v, slash commands must not use control subtype", payload)
	}
}

func TestReadLoopEmitsMessageStopDiagnostics(t *testing.T) {
	transport := newScriptedTransport()
	events := make(chan DiagnosticEvent, 4)
	core := newSessionCoreWithTransport(
		Options{
			Transport: transport,
			Runtime:   RuntimeOptions{InitializeTimeout: time.Second},
			Callbacks: CallbackOptions{
				Diagnostics: func(event DiagnosticEvent) {
					events <- event
				},
			},
		},
		transport,
	)

	done := make(chan error, 1)
	go func() {
		done <- core.Connect(context.Background())
	}()
	defer func() {
		_ = core.Disconnect(context.Background())
	}()

	assertInitializeRequest(t, receiveWrite(t, transport))
	transport.pushRead(successfulInitializeResponse(map[string]any{"session_id": "session-1"}))
	if err := receiveDone(t, done); err != nil {
		t.Fatalf("Connect() error = %v", err)
	}

	transport.pushRead(map[string]any{
		"type":       "stream_event",
		"session_id": "session-1",
		"event": map[string]any{
			"type": "message_start",
			"message": map[string]any{
				"id":    "assistant-1",
				"model": "kimi-k2.6",
			},
		},
	})
	transport.pushRead(map[string]any{
		"type":       "stream_event",
		"session_id": "session-1",
		"event": map[string]any{
			"type": "message_delta",
			"delta": map[string]any{
				"stop_reason": "tool_use",
			},
		},
	})
	transport.pushRead(map[string]any{
		"type":       "stream_event",
		"session_id": "session-1",
		"event": map[string]any{
			"type": "message_stop",
		},
	})

	select {
	case event := <-events:
		if event.Component != "bridge.stream" || event.Event != "message_stop" {
			t.Fatalf("diagnostic event = %+v, want bridge.stream/message_stop", event)
		}
		if event.Attributes["stop_reason"] != "tool_use" ||
			event.Attributes["session_id"] != "session-1" ||
			event.Attributes["message_id"] != "assistant-1" ||
			event.Attributes["model"] != "kimi-k2.6" {
			t.Fatalf("diagnostic attrs = %+v, want stream stop context", event.Attributes)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for bridge.stream message_stop diagnostic")
	}
}

func TestDisconnectUnblocksReadLoopWhenMessageBufferIsFull(t *testing.T) {
	transport := newObservedReadTransport()
	core := newSessionCoreWithTransport(
		Options{
			Transport: transport,
			Runtime:   RuntimeOptions{InitializeTimeout: time.Second},
		},
		transport,
	)
	connectDone := make(chan error, 1)
	go func() { connectDone <- core.Connect(context.Background()) }()
	assertInitializeRequest(t, receiveWrite(t, transport.scriptedTransport))
	transport.pushRead(successfulInitializeResponse(map[string]any{"session_id": "session-full-buffer"}))
	if err := receiveDone(t, connectDone); err != nil {
		t.Fatalf("Connect() error = %v", err)
	}

	streams := core.streams
	for len(streams.messages) < cap(streams.messages) {
		streams.messages <- protocol.ReceivedMessage{}
	}
	transport.pushRead(map[string]any{
		"type":       "assistant",
		"session_id": "session-full-buffer",
		"message": map[string]any{
			"role":    "assistant",
			"content": []any{},
		},
	})
	select {
	case <-transport.assistantRead:
	case <-time.After(time.Second):
		t.Fatal("readLoop 未读取用于填塞 emit 的消息")
	}

	disconnectDone := make(chan error, 1)
	go func() { disconnectDone <- core.Disconnect(context.Background()) }()
	select {
	case err := <-disconnectDone:
		if err != nil {
			t.Fatalf("Disconnect() error = %v", err)
		}
	case <-time.After(time.Second):
		// 给旧实现释放一个槽位，避免失败测试遗留永久阻塞的 goroutine。
		<-streams.messages
		t.Fatal("Disconnect() blocked behind the full message buffer")
	}
}

func TestDisconnectReadLoopWaitHonorsContext(t *testing.T) {
	transport := &nonClosingScriptedTransport{scriptedTransport: newScriptedTransport()}
	core := newSessionCoreWithTransport(
		Options{
			Transport: transport,
			Runtime:   RuntimeOptions{InitializeTimeout: time.Second},
		},
		transport,
	)
	connectDone := make(chan error, 1)
	go func() { connectDone <- core.Connect(context.Background()) }()
	assertInitializeRequest(t, receiveWrite(t, transport.scriptedTransport))
	transport.pushRead(successfulInitializeResponse(map[string]any{"session_id": "session-context-close"}))
	if err := receiveDone(t, connectDone); err != nil {
		t.Fatalf("Connect() error = %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := core.Disconnect(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Disconnect() error = %v, want context deadline exceeded", err)
	}
	_ = transport.scriptedTransport.Close()
	select {
	case <-core.streams.readDone:
	case <-time.After(time.Second):
		t.Fatal("测试 transport 释放后 readLoop 未结束")
	}
}

func TestDisconnectTransportCloseHonorsContext(t *testing.T) {
	transport := newBlockingCloseTransport()
	core := newSessionCoreWithTransport(
		Options{
			Transport: transport,
			Runtime:   RuntimeOptions{InitializeTimeout: time.Second},
		},
		transport,
	)
	connectDone := make(chan error, 1)
	go func() { connectDone <- core.Connect(context.Background()) }()
	assertInitializeRequest(t, receiveWrite(t, transport.scriptedTransport))
	transport.pushRead(successfulInitializeResponse(map[string]any{"session_id": "session-blocking-close"}))
	if err := receiveDone(t, connectDone); err != nil {
		t.Fatalf("Connect() error = %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	disconnectDone := make(chan error, 1)
	go func() { disconnectDone <- core.Disconnect(ctx) }()
	select {
	case <-transport.closeStarted:
	case <-time.After(time.Second):
		t.Fatal("transport Close 未启动")
	}
	select {
	case err := <-disconnectDone:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Disconnect() error = %v, want context deadline exceeded", err)
		}
	case <-time.After(250 * time.Millisecond):
		close(transport.closeRelease)
		t.Fatal("Disconnect() blocked inside transport Close")
	}
	closeState := core.streams.closeState
	if closeState == nil {
		close(transport.closeRelease)
		t.Fatal("Disconnect() 未发布本代 close state")
	}

	close(transport.closeRelease)
	select {
	case <-closeState.done:
	case <-time.After(time.Second):
		t.Fatal("释放 transport 后 Close 未结束")
	}
	select {
	case <-core.streams.readDone:
	case <-time.After(time.Second):
		t.Fatal("释放 transport 后 readLoop 未结束")
	}
}

func TestConnectWaitsForPreviousCloseGenerationWithoutBlockingReadLoop(t *testing.T) {
	firstTransport := newBlockingCloseTransport()
	secondTransport := newScriptedTransport()
	transportQueue := make(chan Transport, 2)
	transportQueue <- firstTransport
	transportQueue <- secondTransport
	factoryCalls := make(chan Transport, 2)
	core := &sessionCore{runner: newRunner(
		Options{
			Transport: firstTransport,
			Runtime:   RuntimeOptions{InitializeTimeout: time.Second},
		},
		nil,
		func(Options) Transport {
			transport := <-transportQueue
			factoryCalls <- transport
			return transport
		},
		false,
	)}

	firstConnectDone := make(chan error, 1)
	go func() { firstConnectDone <- core.Connect(context.Background()) }()
	select {
	case transport := <-factoryCalls:
		if transport != firstTransport {
			t.Fatalf("首次 transport = %T, want firstTransport", transport)
		}
	case <-time.After(time.Second):
		t.Fatal("首次 Connect 未创建 transport")
	}
	assertInitializeRequest(t, receiveWrite(t, firstTransport.scriptedTransport))
	firstTransport.pushRead(successfulInitializeResponse(map[string]any{"session_id": "session-first"}))
	if err := receiveDone(t, firstConnectDone); err != nil {
		t.Fatalf("首次 Connect() error = %v", err)
	}

	oldStreams := core.streams
	oldReadDone := oldStreams.readDone
	releasedFirstClose := false
	defer func() {
		if !releasedFirstClose {
			close(firstTransport.closeRelease)
		}
		_ = secondTransport.Close()
	}()
	disconnectCtx, cancelDisconnect := context.WithCancel(context.Background())
	disconnectDone := make(chan error, 1)
	go func() { disconnectDone <- core.Disconnect(disconnectCtx) }()
	select {
	case <-firstTransport.closeStarted:
	case <-time.After(time.Second):
		t.Fatal("旧 transport Close 未启动")
	}
	oldCloseState := oldStreams.closeState
	if oldCloseState == nil {
		t.Fatal("Disconnect() 未发布旧代 close state")
	}
	cancelDisconnect()
	if err := receiveDone(t, disconnectDone); !errors.Is(err, context.Canceled) {
		t.Fatalf("超时前代 Disconnect() error = %v, want context canceled", err)
	}

	reconnectParent, cancelReconnect := context.WithCancel(context.Background())
	defer cancelReconnect()
	waitContext := newObservedDoneContext(reconnectParent)
	reconnectDone := make(chan error, 1)
	go func() { reconnectDone <- core.Connect(waitContext) }()
	select {
	case <-waitContext.observed:
	case <-time.After(time.Second):
		t.Fatal("Connect 未进入前代 close 等待")
	}
	select {
	case transport := <-factoryCalls:
		t.Fatalf("前代 close 完成前创建了新 transport: %T", transport)
	default:
	}
	select {
	case payload := <-firstTransport.writes:
		t.Fatalf("前代 close 完成前向旧 transport 写入: %#v", payload)
	default:
	}

	// 先让旧 readLoop 退出；若 Connect 持有 connectedMu 等待 Close，这里会死锁。
	_ = firstTransport.scriptedTransport.Close()
	select {
	case <-oldReadDone:
	case <-time.After(time.Second):
		t.Fatal("等待前代 close 的 Connect 阻塞了旧 readLoop 退出")
	}
	close(firstTransport.closeRelease)
	releasedFirstClose = true
	select {
	case <-oldCloseState.done:
	case <-time.After(time.Second):
		t.Fatal("旧代 close state 未完成")
	}

	select {
	case transport := <-factoryCalls:
		if transport != secondTransport {
			t.Fatalf("重连 transport = %T, want secondTransport", transport)
		}
	case <-time.After(time.Second):
		t.Fatal("前代 close 完成后未创建新 transport")
	}
	assertInitializeRequestWithID(t, receiveWrite(t, secondTransport), "req_2")
	secondTransport.pushRead(successfulInitializeResponseWithID(
		"req_2",
		map[string]any{"session_id": "session-second"},
	))
	if err := receiveDone(t, reconnectDone); err != nil {
		t.Fatalf("前代 close 完成后 Connect() error = %v", err)
	}
	if core.streams.closeState != nil {
		t.Fatal("新 generation 不应继承旧 close state")
	}

	if err := core.Disconnect(context.Background()); err != nil {
		t.Fatalf("新 generation Disconnect() error = %v", err)
	}
	newCloseState := core.streams.closeState
	if newCloseState == nil || newCloseState == oldCloseState {
		t.Fatal("新 generation 应持有独立 close state")
	}
}

func TestDisconnectAfterTransportStartFailureCompletes(t *testing.T) {
	startErr := errors.New("transport start failed")
	transport := &startFailTransport{
		scriptedTransport: newScriptedTransport(),
		startErr:          startErr,
		closeCalled:       make(chan struct{}, 1),
	}
	core := newSessionCoreWithTransport(
		Options{
			Transport: transport,
			Runtime:   RuntimeOptions{InitializeTimeout: time.Second},
		},
		transport,
	)
	if err := core.Connect(context.Background()); !errors.Is(err, startErr) {
		t.Fatalf("Connect() error = %v, want start error", err)
	}
	if err := core.Disconnect(context.Background()); err != nil {
		t.Fatalf("Start 失败后的 Disconnect() error = %v", err)
	}
	select {
	case <-transport.closeCalled:
	default:
		t.Fatal("Start 失败后的 transport 未关闭")
	}
}

type observedReadTransport struct {
	*scriptedTransport
	assistantRead chan struct{}
	readOnce      sync.Once
}

func newObservedReadTransport() *observedReadTransport {
	return &observedReadTransport{
		scriptedTransport: newScriptedTransport(),
		assistantRead:     make(chan struct{}),
	}
}

func (t *observedReadTransport) ReadJSON() (map[string]any, error) {
	payload, err := t.scriptedTransport.ReadJSON()
	if err == nil && payload["type"] == "assistant" {
		t.readOnce.Do(func() { close(t.assistantRead) })
	}
	return payload, err
}

type nonClosingScriptedTransport struct {
	*scriptedTransport
}

func (t *nonClosingScriptedTransport) Close() error { return nil }

type blockingCloseTransport struct {
	*scriptedTransport
	closeStarted chan struct{}
	closeRelease chan struct{}
}

type observedDoneContext struct {
	context.Context
	observed chan struct{}
	once     sync.Once
}

func newObservedDoneContext(parent context.Context) *observedDoneContext {
	return &observedDoneContext{
		Context:  parent,
		observed: make(chan struct{}),
	}
}

func (c *observedDoneContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.observed) })
	return c.Context.Done()
}

func newBlockingCloseTransport() *blockingCloseTransport {
	return &blockingCloseTransport{
		scriptedTransport: newScriptedTransport(),
		closeStarted:      make(chan struct{}),
		closeRelease:      make(chan struct{}),
	}
}

func (t *blockingCloseTransport) Close() error {
	close(t.closeStarted)
	<-t.closeRelease
	return t.scriptedTransport.Close()
}

type startFailTransport struct {
	*scriptedTransport
	startErr    error
	closeCalled chan struct{}
}

func (t *startFailTransport) Start(context.Context) error {
	return t.startErr
}

func (t *startFailTransport) Close() error {
	t.closeCalled <- struct{}{}
	return t.scriptedTransport.Close()
}

type scriptedTransport struct {
	reads      chan map[string]any
	writes     chan map[string]any
	closed     chan struct{}
	once       sync.Once
	stderrTail string
}

func newScriptedTransport() *scriptedTransport {
	return &scriptedTransport{
		reads:  make(chan map[string]any, 8),
		writes: make(chan map[string]any, 8),
		closed: make(chan struct{}),
	}
}

func (t *scriptedTransport) Start(context.Context) error {
	return nil
}

func (t *scriptedTransport) ReadJSON() (map[string]any, error) {
	select {
	case payload, ok := <-t.reads:
		if !ok {
			return nil, io.EOF
		}
		return payload, nil
	case <-t.closed:
		return nil, io.EOF
	}
}

func (t *scriptedTransport) WriteJSON(payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	var message map[string]any
	if err := json.Unmarshal(raw, &message); err != nil {
		return errors.New("payload cannot be decoded as a map")
	}
	t.writes <- message
	return nil
}

func (t *scriptedTransport) EndInput() error {
	return nil
}

func (t *scriptedTransport) Interrupt() error {
	return nil
}

func (t *scriptedTransport) Wait() error {
	return nil
}

func (t *scriptedTransport) Close() error {
	t.once.Do(func() {
		close(t.closed)
	})
	return nil
}

func (t *scriptedTransport) StderrTail() string {
	return t.stderrTail
}

func (t *scriptedTransport) pushRead(payload map[string]any) {
	t.reads <- payload
}

func successfulInitializeResponse(response map[string]any) map[string]any {
	return successfulInitializeResponseWithID("req_1", response)
}

func successfulInitializeResponseWithID(requestID string, response map[string]any) map[string]any {
	return map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype":    "success",
			"request_id": requestID,
			"response":   response,
		},
	}
}

func assertInitializeRequest(t *testing.T, payload map[string]any) {
	assertInitializeRequestWithID(t, payload, "req_1")
}

func assertInitializeRequestWithID(t *testing.T, payload map[string]any, requestID string) {
	t.Helper()
	if payload["type"] != "control_request" || payload["request_id"] != requestID {
		t.Fatalf("initialize request envelope = %#v", payload)
	}
	request, ok := payload["request"].(map[string]any)
	if !ok || request["subtype"] != "initialize" {
		t.Fatalf("initialize request = %#v", payload["request"])
	}
}

func receiveWrite(t *testing.T, transport *scriptedTransport) map[string]any {
	t.Helper()
	select {
	case payload := <-transport.writes:
		return payload
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for transport write")
	}
	return nil
}

func receiveDone(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for ConnectWithPrompt")
	}
	return nil
}

func waitForSessionID(t *testing.T, core *sessionCore, want string) string {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if got := core.SessionID(); got == want {
			return got
		}
		time.Sleep(5 * time.Millisecond)
	}
	return core.SessionID()
}

// A closed message stream does not prove that its command process has exited.
type deferredExitTransport struct {
	*scriptedTransport
	exit        chan struct{}
	waitStarted chan struct{}
	waitOnce    sync.Once
	closeErr    error
	exitErr     error
}

// TestDisconnectSeparatesExecutionFailureFromCleanup 验证退出和断流诊断不占用已清理的会话。
func TestDisconnectSeparatesExecutionFailureFromCleanup(t *testing.T) {
	exitErr := &exec.ExitError{}
	cleanupErr := &ProcessCleanupError{Err: exitErr}
	unknownErr := errors.New("exit observation failed")
	for _, test := range []struct {
		name     string
		closeErr error
		waitErr  error
		want     error
	}{
		{"cleanup helper exit", fmt.Errorf("cleanup helper exit: %w", exitErr), nil, exitErr},
		{"cleanup failure", nil, errors.Join(exitErr, cleanupErr), cleanupErr},
		{"unknown failure", nil, errors.Join(exitErr, unknownErr), unknownErr},
	} {
		t.Run(test.name, func(t *testing.T) {
			tr := &deferredExitTransport{scriptedTransport: newScriptedTransport(), exit: make(chan struct{}), waitStarted: make(chan struct{}), closeErr: test.closeErr, exitErr: test.waitErr}
			close(tr.exit)
			core := newSessionCoreWithTransport(Options{Transport: tr, Runtime: RuntimeOptions{InitializeTimeout: time.Second}}, tr)
			connected := make(chan error, 1)
			go func() { connected <- core.Connect(context.Background()) }()
			assertInitializeRequest(t, receiveWrite(t, tr.scriptedTransport))
			tr.pushRead(successfulInitializeResponse(map[string]any{"session_id": "cleanup-result"}))
			if err := receiveDone(t, connected); err != nil {
				t.Fatal(err)
			}
			core.setReadError(io.ErrUnexpectedEOF)
			for range 2 {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				err := core.Disconnect(ctx)
				cancel()
				if !errors.Is(err, test.want) {
					t.Fatalf("Disconnect = %v, want %v", err, test.want)
				}
			}
			if err := core.Wait(); (test.waitErr != nil && !errors.Is(err, exitErr)) || !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("Wait 丢失执行诊断: %v", err)
			}
		})
	}
}

func (t *deferredExitTransport) Close() error {
	_ = t.scriptedTransport.Close()
	return t.closeErr
}
func (t *deferredExitTransport) Wait() error {
	t.waitOnce.Do(func() { close(t.waitStarted) })
	<-t.exit
	return t.exitErr
}

func TestDisconnectWaitsForExitAfterCloseError(t *testing.T) {
	closeErr, exitErr := errors.New("termination attempt failed"), errors.New("process exited unsuccessfully")
	tr := &deferredExitTransport{scriptedTransport: newScriptedTransport(), exit: make(chan struct{}), waitStarted: make(chan struct{}), closeErr: closeErr, exitErr: exitErr}
	var release sync.Once
	defer release.Do(func() { close(tr.exit) })
	core := newSessionCoreWithTransport(Options{Transport: tr, Runtime: RuntimeOptions{InitializeTimeout: time.Second}}, tr)
	connected := make(chan error, 1)
	go func() { connected <- core.Connect(context.Background()) }()
	assertInitializeRequest(t, receiveWrite(t, tr.scriptedTransport))
	tr.pushRead(successfulInitializeResponse(map[string]any{"session_id": "exit-confirmation"}))
	if err := receiveDone(t, connected); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := core.Disconnect(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Disconnect released exit fence prematurely: %v", err)
	}
	select {
	case <-tr.waitStarted:
	default:
		t.Fatal("Disconnect never requested process exit confirmation")
	}
	select {
	case <-core.streams.closeState.done:
		t.Fatal("cleanup completed while process is still alive")
	default:
	}
	// A second waiter must join the same cleanup, not regard a closed stream as done.
	ctx2, cancel2 := context.WithCancel(context.Background())
	cancel2()
	if err := core.Disconnect(ctx2); !errors.Is(err, context.Canceled) {
		t.Fatalf("second waiter: %v", err)
	}
	release.Do(func() { close(tr.exit) })
	finished, finishCancel := context.WithTimeout(context.Background(), time.Second)
	defer finishCancel()
	err := core.Disconnect(finished)
	if !errors.Is(err, closeErr) || !errors.Is(err, exitErr) {
		t.Fatalf("lost close or exit diagnostics: %v", err)
	}
}

func TestAPIRetryMessageFromStderr(t *testing.T) {
	message, ok := apiRetryMessageFromStderr(
		`API error (attempt 4/11): 529 {"type":"overloaded_error","message":"busy"}`,
		"session-1",
	)
	if !ok {
		t.Fatal("apiRetryMessageFromStderr() ok = false, want true")
	}
	if message.Type != protocol.MessageTypeSystem || message.Subtype != "api_retry" {
		t.Fatalf("message type = %s/%s, want system/api_retry", message.Type, message.Subtype)
	}
	if message.SessionID != "session-1" {
		t.Fatalf("session_id = %q, want session-1", message.SessionID)
	}
	if got := message.System.Data["attempt"]; got != 4 {
		t.Fatalf("attempt = %#v, want 4", got)
	}
	if got := message.System.Data["max_retries"]; got != 11 {
		t.Fatalf("max_retries = %#v, want 11", got)
	}
	if got := message.System.Data["error"]; got != "rate_limit" {
		t.Fatalf("error = %#v, want rate_limit", got)
	}
	if got := message.System.Data["error_status"]; got != "529" {
		t.Fatalf("error_status = %#v, want 529", got)
	}
}

func TestNormalizeSystemAPIErrorMessage(t *testing.T) {
	message := normalizeAPIRetrySystemMessage(protocol.ReceivedMessage{
		Type:    protocol.MessageTypeSystem,
		Subtype: "api_error",
		System: &protocol.SystemMessage{
			Subtype: "api_error",
			Data: map[string]any{
				"retryAttempt": 7,
				"maxRetries":   11,
				"retryInMs":    3000,
				"error": map[string]any{
					"status": 529,
					"type":   "overloaded_error",
				},
			},
		},
	})

	if message.Subtype != "api_retry" || message.System.Subtype != "api_retry" {
		t.Fatalf("subtype = %s/%s, want api_retry", message.Subtype, message.System.Subtype)
	}
	for key, want := range map[string]any{
		"attempt":        7,
		"max_retries":    11,
		"retry_delay_ms": 3000,
		"error_status":   529,
		"error":          "rate_limit",
	} {
		if got := message.System.Data[key]; got != want {
			t.Fatalf("%s = %#v, want %#v", key, got, want)
		}
	}
}

func TestRunningInputRequiresNegotiation(t *testing.T) {
	transport := &capturingTransport{}
	core := newSessionCoreWithTransport(NewOptions().WithRuntime(RuntimeNXS).WithSessionID("session-running"), transport)
	core.lifecycle.setConnected(true)
	session := &Session{core: core}

	err := session.SendRunningInput(context.Background(), "input-1", protocol.UserTextMessage{Text: "补充"})
	if !errors.Is(err, ErrUnsupportedCapability) {
		t.Fatalf("SendRunningInput() before negotiation error = %v, want unsupported capability", err)
	}
	if len(transport.writes) != 0 {
		t.Fatalf("writes = %#v, want none before negotiation", transport.writes)
	}
}

func TestRunningInputCarriesInputIDWithoutNextTurnContext(t *testing.T) {
	transport := &capturingTransport{}
	core := newSessionCoreWithTransport(NewOptions().WithRuntime(RuntimeNXS).WithSessionID("session-running"), transport)
	core.lifecycle.setConnected(true)
	core.lifecycle.setInitializeResponse(initializeSnapshot{ProtocolCapabilities: []string{runningInputProtocolCapability}})
	session := &Session{core: core}
	if err := session.Control().SetNextTurnContext(context.Background(), []InternalContextBlock{{Name: "next", Content: "只属于下一轮"}}); err != nil {
		t.Fatal(err)
	}

	if err := session.SendRunningInput(context.Background(), "input-1", protocol.UserTextMessage{Text: "补充"}); err != nil {
		t.Fatalf("SendRunningInput() error = %v", err)
	}
	payload := transport.writes[len(transport.writes)-1]
	if payload["type"] != "user" || payload["input_id"] != "input-1" || payload["session_id"] != "session-running" {
		t.Fatalf("payload = %#v, want user message with input_id", payload)
	}
	if _, ok := payload[protocol.InternalContextPayloadKey]; ok {
		t.Fatalf("running input carried next turn context: %#v", payload)
	}
	if err := core.Send(context.Background(), "下一轮", nil, ""); err != nil {
		t.Fatal(err)
	}
	if _, ok := transport.writes[len(transport.writes)-1][protocol.InternalContextPayloadKey]; !ok {
		t.Fatal("next turn context was consumed by running input")
	}

	if err := session.SendRunningInput(context.Background(), " ", protocol.UserTextMessage{Text: "补充"}); err == nil {
		t.Fatal("SendRunningInput() accepted empty input_id")
	}
}

func TestDecodeInputConsumedSystemMessage(t *testing.T) {
	message, err := protocol.DecodeMessage(map[string]any{
		"type":       "system",
		"subtype":    protocol.SystemSubtypeInputConsumed,
		"session_id": "session-running",
		"input_ids":  []any{"input-1", "input-2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if message.System == nil || message.System.InputConsumed == nil ||
		!slices.Equal(message.System.InputConsumed.InputIDs, []string{"input-1", "input-2"}) {
		t.Fatalf("system = %#v, want input_consumed ids", message.System)
	}
}

func TestProcessSupervisionOptions(t *testing.T) {
	factory := supervision.Factory(func(context.Context, supervision.Purpose) (supervision.Config, error) {
		return supervision.Config{}, nil
	})
	base := Options{CLIPath: "/bin/sh", ProcessSupervision: factory}
	normalized, err := base.normalized()
	if err != nil {
		t.Fatal(err)
	}
	if normalized.processConfig().Supervision == nil {
		t.Fatal("supervision lost during resolution")
	}
	for _, mutate := range []func(*Options){
		func(o *Options) { o.User = "someone" },
		func(o *Options) { o.DirectConnect = &DirectConnectOptions{URL: "http://localhost"} },
		func(o *Options) { o.Callbacks.ProcessSignalHandler = func(int, ProcessSignal) error { return nil } },
		func(o *Options) { o.Transport = fakeTransport{} },
	} {
		o := base
		mutate(&o)
		if _, err := o.normalized(); err == nil {
			t.Fatal("incompatible option accepted")
		}
	}
}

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
