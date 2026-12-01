package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// HostCommandOptions 描述 bridge 侧 MCP host tool 的 shell 适配入口。
type HostCommandOptions struct {
	Name             string
	Description      string
	Command          string
	InputSchema      map[string]any
	Env              map[string]string
	WorkingDirectory string
	Timeout          time.Duration
}

// NewHostCommandTool 创建一个 bridge-owned MCP tool，用 JSON stdin 调用宿主命令。
func NewHostCommandTool(options HostCommandOptions, toolOptions ...ToolOption) (Definition, error) {
	name := strings.TrimSpace(options.Name)
	if name == "" {
		return Definition{}, fmt.Errorf("tools: host command tool name is required")
	}
	command := strings.TrimSpace(options.Command)
	if command == "" {
		return Definition{}, fmt.Errorf("tools: host command for %q is required", name)
	}
	schema := options.InputSchema
	if schema == nil {
		schema = map[string]any{"type": "object", "properties": map[string]any{}}
	}
	envCopy := maps.Clone(options.Env)
	timeout := options.Timeout
	return New(name, options.Description, schema, func(ctx context.Context, input map[string]any, _ *Context) (Result, error) {
		return runHostCommandTool(ctx, hostCommandRunOptions{
			Command:          command,
			Env:              envCopy,
			Input:            input,
			Timeout:          timeout,
			WorkingDirectory: options.WorkingDirectory,
		})
	}, toolOptions...), nil
}

type hostCommandRunOptions struct {
	Command          string
	Env              map[string]string
	Input            map[string]any
	Timeout          time.Duration
	WorkingDirectory string
}

const (
	maxHostCommandStdoutBytes = 4 << 20
	maxHostCommandStderrBytes = 256 << 10
)

type limitedCommandBuffer struct {
	bytes.Buffer
	limit int
}

func (b *limitedCommandBuffer) Write(p []byte) (int, error) {
	remaining := b.limit - b.Len()
	if remaining <= 0 {
		return len(p), nil
	}
	if len(p) > remaining {
		_, _ = b.Buffer.Write(p[:remaining])
		return len(p), nil
	}
	return b.Buffer.Write(p)
}

func runHostCommandTool(ctx context.Context, options hostCommandRunOptions) (Result, error) {
	if options.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, options.Timeout)
		defer cancel()
	}
	payload, err := json.Marshal(options.Input)
	if err != nil {
		return Result{}, err
	}
	cmd := hostCommand(ctx, options.Command)
	if strings.TrimSpace(options.WorkingDirectory) != "" {
		cmd.Dir = options.WorkingDirectory
	}
	cmd.Env = os.Environ()
	for key, value := range options.Env {
		if strings.TrimSpace(key) != "" {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	cmd.Stdin = bytes.NewReader(payload)
	stdout := limitedCommandBuffer{limit: maxHostCommandStdoutBytes}
	stderr := limitedCommandBuffer{limit: maxHostCommandStderrBytes}
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		message := strings.TrimSpace(stderr.String())
		switch {
		case ctx.Err() == context.DeadlineExceeded:
			if options.Timeout > 0 {
				message = fmt.Sprintf("host command timed out after %s", options.Timeout)
			} else {
				message = "host command timed out"
			}
		case message == "":
			message = err.Error()
		}
		return Error(message), nil
	}
	return parseHostCommandResult(stdout.Bytes()), nil
}

func hostCommand(ctx context.Context, command string) *exec.Cmd {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, "cmd", "/C", command)
	} else {
		cmd = exec.CommandContext(ctx, "sh", "-c", command)
	}
	configureHostCommand(cmd)
	return cmd
}

func parseHostCommandResult(output []byte) Result {
	trimmed := bytes.TrimSpace(output)
	if len(trimmed) == 0 {
		return Text("")
	}
	var mcpResult struct {
		Content           []map[string]any `json:"content"`
		StructuredContent map[string]any   `json:"structuredContent"`
		Meta              map[string]any   `json:"_meta"`
		IsError           bool             `json:"isError"`
	}
	if err := json.Unmarshal(trimmed, &mcpResult); err == nil && (len(mcpResult.Content) > 0 || len(mcpResult.StructuredContent) > 0 || len(mcpResult.Meta) > 0 || mcpResult.IsError) {
		return Result{
			Content:           mcpResult.Content,
			StructuredContent: mcpResult.StructuredContent,
			Meta:              mcpResult.Meta,
			IsError:           mcpResult.IsError,
		}
	}
	var object map[string]any
	if err := json.Unmarshal(trimmed, &object); err == nil {
		return Result{
			Content:           []map[string]any{{"type": "text", "text": string(trimmed)}},
			StructuredContent: object,
		}
	}
	return Text(string(trimmed))
}
