package tools

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestHostCommandToolListsAndCallsThroughMCP(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test")
	}
	script := writeHostCommandScript(t, `#!/bin/sh
payload=$(cat)
case "$payload" in
  *'"message":"hello"'*) ;;
  *) echo "missing message" >&2; exit 1 ;;
esac
printf '{"content":[{"type":"text","text":"delivered"}],"structuredContent":{"ok":true}}'
`)
	tool, err := NewHostCommandTool(HostCommandOptions{
		Name:        "host_send_user_message",
		Description: "Send a visible user message through the host bridge.",
		Command:     script,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"message": map[string]any{"type": "string"},
			},
		},
	})
	if err != nil {
		t.Fatalf("NewHostCommandTool() error = %v", err)
	}
	server := CreateSDKMCPServer(SDKMCPServerOptions{Name: "host", Tools: []Tool{tool}})

	listResponse, err := server.HandleMessage(context.Background(), map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/list",
	})
	if err != nil {
		t.Fatalf("tools/list error = %v", err)
	}
	tools := listResponse["result"].(map[string]any)["tools"].([]map[string]any)
	if len(tools) != 1 || tools[0]["name"] != "host_send_user_message" {
		t.Fatalf("tools/list = %#v, want host tool", tools)
	}

	callResponse, err := server.HandleMessage(context.Background(), map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "host_send_user_message",
			"arguments": map[string]any{"message": "hello"},
		},
	})
	if err != nil {
		t.Fatalf("tools/call error = %v", err)
	}
	result := callResponse["result"].(map[string]any)
	content := result["content"].([]map[string]any)
	if content[0]["text"] != "delivered" {
		t.Fatalf("content = %#v, want delivered", content)
	}
	if result["structuredContent"].(map[string]any)["ok"] != true {
		t.Fatalf("structuredContent = %#v, want ok=true", result["structuredContent"])
	}
}

func TestHostCommandToolFailureReturnsMCPErrorResult(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test")
	}
	script := writeHostCommandScript(t, `#!/bin/sh
echo "host failed" >&2
exit 2
`)
	tool, err := NewHostCommandTool(HostCommandOptions{Name: "host_fail", Command: script})
	if err != nil {
		t.Fatalf("NewHostCommandTool() error = %v", err)
	}
	server := CreateSDKMCPServer(SDKMCPServerOptions{Name: "host", Tools: []Tool{tool}})

	response, err := server.HandleMessage(context.Background(), map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "host_fail",
			"arguments": map[string]any{},
		},
	})
	if err != nil {
		t.Fatalf("tools/call error = %v", err)
	}
	result := response["result"].(map[string]any)
	if result["isError"] != true {
		t.Fatalf("result = %#v, want MCP isError", result)
	}
	content := result["content"].([]map[string]any)
	if content[0]["text"] != "host failed" {
		t.Fatalf("content = %#v, want host failed", content)
	}
}

func TestHostCommandToolTimeoutReturnsMCPErrorResult(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test")
	}
	script := writeHostCommandScript(t, `#!/bin/sh
sleep 1
`)
	tool, err := NewHostCommandTool(HostCommandOptions{
		Name:    "host_timeout",
		Command: script,
		Timeout: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewHostCommandTool() error = %v", err)
	}
	server := CreateSDKMCPServer(SDKMCPServerOptions{Name: "host", Tools: []Tool{tool}})

	response, err := server.HandleMessage(context.Background(), map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "host_timeout",
			"arguments": map[string]any{},
		},
	})
	if err != nil {
		t.Fatalf("tools/call error = %v", err)
	}
	result := response["result"].(map[string]any)
	if result["isError"] != true {
		t.Fatalf("result = %#v, want MCP isError", result)
	}
	content := result["content"].([]map[string]any)
	if !strings.Contains(content[0]["text"].(string), "timed out") {
		t.Fatalf("content = %#v, want timeout message", content)
	}
}

func TestNewTypedNilHandlerReturnsErrorWithoutPanic(t *testing.T) {
	type input struct {
		Name string `json:"name"`
	}
	def, err := NewTyped[input]("nil_typed", "desc", nil)
	if err != nil {
		t.Fatalf("NewTyped() error = %v", err)
	}
	if _, err := def.Call(context.Background(), map[string]any{"name": "x"}, nil); err == nil || !strings.Contains(err.Error(), "handler is nil") {
		t.Fatalf("Call() error = %v, want handler is nil error", err)
	}
}

func TestHostCommandToolClonesEnvAndHandlesParentDeadlineAndSubprocessCleanup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test")
	}
	env := map[string]string{"CUSTOM_MARKER": "original"}
	script := writeHostCommandScript(t, `#!/bin/sh
printf '%s' "$CUSTOM_MARKER"
`)
	tool, err := NewHostCommandTool(HostCommandOptions{
		Name:    "env_echo",
		Command: script,
		Env:     env,
	})
	if err != nil {
		t.Fatalf("NewHostCommandTool() error = %v", err)
	}
	env["CUSTOM_MARKER"] = "mutated"

	result, err := tool.Call(context.Background(), map[string]any{}, nil)
	if err != nil {
		t.Fatalf("Call() error = %v", err)
	}
	if got := result.Content[0]["text"]; got != "original" {
		t.Fatalf("env value = %#v, want original", got)
	}

	// 父 ctx 超时且 Timeout==0 时不得输出 "after 0s"，且后台子进程不应阻塞返回。
	sleepScript := writeHostCommandScript(t, `#!/bin/sh
sleep 30 &
wait
`)
	sleepTool, err := NewHostCommandTool(HostCommandOptions{
		Name:    "sleep_parent_deadline",
		Command: sleepScript,
	})
	if err != nil {
		t.Fatalf("NewHostCommandTool(sleep) error = %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	timeoutRes, err := sleepTool.Call(ctx, map[string]any{}, nil)
	if err != nil {
		t.Fatalf("Call(timeout) error = %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("host command hung waiting for child process after cancel: %v", time.Since(start))
	}
	text, _ := timeoutRes.Content[0]["text"].(string)
	if !timeoutRes.IsError || !strings.Contains(text, "timed out") || strings.Contains(text, "0s") {
		t.Fatalf("timeout result = %#v, want timed out without 0s", timeoutRes)
	}
}

func TestLimitedCommandBufferCapsOutput(t *testing.T) {
	buf := limitedCommandBuffer{limit: 16}
	n, err := buf.Write([]byte("0123456789"))
	if err != nil || n != 10 {
		t.Fatalf("first Write = (%d, %v), want (10, nil)", n, err)
	}
	n, err = buf.Write([]byte("abcdefghijkl"))
	if err != nil || n != 12 {
		t.Fatalf("second Write = (%d, %v), want (12, nil)", n, err)
	}
	n, err = buf.Write([]byte("overflow"))
	if err != nil || n != 8 {
		t.Fatalf("third Write = (%d, %v), want (8, nil)", n, err)
	}
	if got := buf.String(); got != "0123456789abcdef" {
		t.Fatalf("buf.String() = %q, want 16-byte prefix", got)
	}
}

func writeHostCommandScript(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "host-tool.sh")
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatalf("WriteFile(script) error = %v", err)
	}
	return path
}
