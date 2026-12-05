package client

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// TestSessionDirOnlyForNXSProcess 数据目录只交给能兑现它的 nxs 进程；其他 runtime 直接拒绝，不静默按 cwd 落盘。
func TestSessionDirOnlyForNXSProcess(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	var unsupported *UnsupportedCapabilityError
	if _, err := (Options{Runtime: RuntimeOptions{Kind: RuntimeClaude}}).WithSessionDir(dataDir).normalized(); !errors.As(err, &unsupported) || unsupported.Capability != CapabilitySessionDir {
		t.Fatalf("claude runtime with session dir error = %v, want unsupported %s", err, CapabilitySessionDir)
	}
	if _, err := (Options{CLIPath: "nxs", Runtime: RuntimeOptions{Kind: RuntimeNXS}}).WithSessionDir("relative").normalized(); err == nil {
		t.Fatal("relative session dir must be rejected")
	}
	normalized, err := (Options{CLIPath: "nxs", Runtime: RuntimeOptions{Kind: RuntimeNXS}}).WithSessionDir(dataDir + "/").normalized()
	if err != nil {
		t.Fatal(err)
	}
	args := buildProcessTransportArgs(normalized, nil)
	index := slices.Index(args, "--session-dir")
	if index < 0 || index+1 >= len(args) || args[index+1] != dataDir {
		t.Fatalf("args = %v, want --session-dir %s", args, dataDir)
	}
}

// TestSessionDirRequiresNegotiatedCapability 旧 nxs 不认 --session-dir 时会按 cwd 落盘，必须在首条消息前停止连接。
func TestSessionDirRequiresNegotiatedCapability(t *testing.T) {
	for _, acknowledged := range []bool{false, true} {
		transport := newScriptedTransport()
		options := Options{Transport: transport, Runtime: RuntimeOptions{Kind: RuntimeNXS, InitializeTimeout: time.Second}}.WithSessionDir(t.TempDir())
		core := newSessionCoreWithTransport(options, transport)
		done := make(chan error, 1)
		go func() { done <- core.Connect(context.Background()) }()
		request := receiveWrite(t, transport)
		requested, _ := request["request"].(map[string]any)["protocol_capabilities"].([]any)
		if !slices.Contains(requested, any(sessionDirProtocolCapability)) {
			t.Fatalf("initialize capabilities = %v, want %s", requested, sessionDirProtocolCapability)
		}
		capabilities := []string{}
		if acknowledged {
			capabilities = append(capabilities, sessionDirProtocolCapability)
		}
		transport.pushRead(successfulInitializeResponse(map[string]any{"session_id": "dir-session", "protocol_capabilities": capabilities}))
		err := receiveDone(t, done)
		if acknowledged && (err != nil || !core.supports(CapabilitySessionDir)) {
			t.Fatalf("acknowledged session dir: err=%v supports=%v", err, core.supports(CapabilitySessionDir))
		}
		var unsupported *UnsupportedCapabilityError
		if !acknowledged && !errors.As(err, &unsupported) {
			t.Fatalf("unacknowledged session dir error = %v, want unsupported capability", err)
		}
		_ = core.Disconnect(context.Background())
	}
}
