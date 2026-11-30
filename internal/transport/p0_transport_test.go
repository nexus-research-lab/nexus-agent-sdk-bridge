package transport

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/internal/processscope"
)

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
	if err := supervisedWaitCleanupError(processscope.ErrObservationStopped); err != nil {
		t.Fatalf("supervisedWaitCleanupError(ErrObservationStopped) = %v, want nil", err)
	}
	realErr := errors.New("coalition reap failed")
	joined := errors.Join(processscope.ErrObservationStopped, realErr)
	got := supervisedWaitCleanupError(joined)
	var cleanupErr *ProcessCleanupError
	if !errors.As(got, &cleanupErr) || !errors.Is(got, realErr) || errors.Is(got, processscope.ErrObservationStopped) {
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
