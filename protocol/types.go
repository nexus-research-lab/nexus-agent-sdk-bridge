package protocol

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/internal/jsonvalue"
)

// JSONDecodeError 表示 JSON 反序列化失败。
type JSONDecodeError struct {
	Message string
	Raw     string
	Cause   error
}

// Error 返回错误文本。
func (e *JSONDecodeError) Error() string {
	message := e.Message
	if e.Raw != "" {
		rawSnippet := e.Raw
		if len(rawSnippet) > 160 {
			rawSnippet = rawSnippet[:160] + "..."
		}
		message = fmt.Sprintf("%s (raw: %s)", message, rawSnippet)
	}
	if e.Cause != nil {
		message += ": " + e.Cause.Error()
	}
	return message
}

// Unwrap 返回底层错误。
func (e *JSONDecodeError) Unwrap() error {
	return e.Cause
}

// Is 用于 errors.Is 比较。
func (e *JSONDecodeError) Is(target error) bool {
	_, ok := target.(*JSONDecodeError)
	return ok
}

// NewJSONDecodeErrorWithCause 创建 JSON 反序列化错误。
func NewJSONDecodeErrorWithCause(message string, raw string, cause error) *JSONDecodeError {
	return &JSONDecodeError{
		Message: message,
		Raw:     raw,
		Cause:   cause,
	}
}

// MessageParseError 表示消息结构解析失败。
type MessageParseError struct {
	Message     string
	MessageType string
	Cause       error
}

// Error 返回错误文本。
func (e *MessageParseError) Error() string {
	message := e.Message
	if e.MessageType != "" {
		message = fmt.Sprintf("%s (type: %s)", message, e.MessageType)
	}
	if e.Cause != nil {
		message += ": " + e.Cause.Error()
	}
	return message
}

// Unwrap 返回底层错误。
func (e *MessageParseError) Unwrap() error {
	return e.Cause
}

// Is 用于 errors.Is 比较。
func (e *MessageParseError) Is(target error) bool {
	_, ok := target.(*MessageParseError)
	return ok
}

// NewMessageParseError 创建消息解析错误。
func NewMessageParseError(message string) *MessageParseError {
	return &MessageParseError{Message: message}
}

// TerminalCategory 表示运行时终止结果的跨 provider 分类。
type TerminalCategory string

const (
	TerminalCategorySuccess     TerminalCategory = "success"
	TerminalCategoryInterrupted TerminalCategory = "interrupted"
	TerminalCategoryLimit       TerminalCategory = "limit"
	TerminalCategoryError       TerminalCategory = "error"
	TerminalCategoryCancelled   TerminalCategory = "cancelled"
	TerminalCategoryUnknown     TerminalCategory = "unknown"
)

// ClassifyTerminal 将底层 subtype / terminal reason 归类为稳定终止类型。
func ClassifyTerminal(subtype string, terminalReason string) TerminalCategory {
	candidates := []string{normalizeTerminalText(subtype), normalizeTerminalText(terminalReason)}
	for _, candidate := range candidates {
		if strings.HasPrefix(candidate, "error_") {
			switch candidate {
			case "error_max_turns", "error_max_budget_usd":
				return TerminalCategoryLimit
			default:
				return TerminalCategoryError
			}
		}
		switch candidate {
		case "success", "completed", "complete", "end_turn", "stop":
			return TerminalCategorySuccess
		case "interrupted", "interrupt", "user_interrupt", "user_interrupted", "cancelled_by_user", "canceled_by_user":
			return TerminalCategoryInterrupted
		case "max_turns", "max_tokens", "max_output_tokens", "context_limit", "context_length", "token_limit", "limit":
			return TerminalCategoryLimit
		case "cancelled", "canceled", "abort", "aborted":
			return TerminalCategoryCancelled
		case "error", "failed", "failure", "api_error":
			return TerminalCategoryError
		}
	}
	return TerminalCategoryUnknown
}

// IsRetryable 判断终止类型是否通常值得自动重试。
func (c TerminalCategory) IsRetryable() bool {
	return c == TerminalCategoryError || c == TerminalCategoryLimit || c == TerminalCategoryUnknown
}

// IsUserInterrupted 判断终止类型是否来自用户显式中断。
func (c TerminalCategory) IsUserInterrupted() bool {
	return c == TerminalCategoryInterrupted || c == TerminalCategoryCancelled
}

// TerminalCategory 返回 result 的归一化终止分类。
func (m ResultMessage) TerminalCategory() TerminalCategory {
	category := ClassifyTerminal(m.Subtype, m.TerminalReason)
	if m.IsError && (category == TerminalCategoryUnknown || category == TerminalCategorySuccess) {
		return TerminalCategoryError
	}
	return category
}

func normalizeTerminalText(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

// SandboxWriteScope 表达工作区默认写入范围，独立于批准方式。
type SandboxWriteScope string

const (
	SandboxWriteScopeReadOnly       SandboxWriteScope = "read-only"
	SandboxWriteScopeWorkspaceWrite SandboxWriteScope = "workspace-write"
)

// SandboxResourcePolicy 由宿主准备 scratch；Bridge 不创建、清理或承诺全进程隔离。
type SandboxResourcePolicy struct {
	Version     int               `json:"version"`
	WriteScope  SandboxWriteScope `json:"write_scope"`
	ScratchRoot string            `json:"scratch_root"`
}

// Validate 只校验公开语法；目标目录与平台事实由 nxs 验证。
func (p SandboxResourcePolicy) Validate() error {
	if p.Version != 1 {
		return fmt.Errorf("unsupported sandbox resource policy version %d", p.Version)
	}
	if p.WriteScope != SandboxWriteScopeReadOnly && p.WriteScope != SandboxWriteScopeWorkspaceWrite {
		return fmt.Errorf("unsupported sandbox write scope %q", p.WriteScope)
	}
	if !filepath.IsAbs(p.ScratchRoot) || filepath.Clean(p.ScratchRoot) != p.ScratchRoot || strings.ContainsAny(p.ScratchRoot, "\x00*?[]") || filepath.Dir(p.ScratchRoot) == p.ScratchRoot {
		return fmt.Errorf("sandbox scratch root must be an explicit absolute directory")
	}
	return nil
}

// TokenUsage 表示跨 provider 归一化后的 token 使用量。
type TokenUsage struct {
	InputTokens              int64          `json:"input_tokens,omitempty"`
	OutputTokens             int64          `json:"output_tokens,omitempty"`
	CacheCreationInputTokens int64          `json:"cache_creation_input_tokens,omitempty"`
	CacheReadInputTokens     int64          `json:"cache_read_input_tokens,omitempty"`
	ReasoningTokens          int64          `json:"reasoning_tokens,omitempty"`
	TotalTokens              int64          `json:"total_tokens,omitempty"`
	Raw                      map[string]any `json:"raw,omitempty"`
}

// ParseTokenUsage 将动态 usage JSON 解析为稳定的 token 结构。
func ParseTokenUsage(raw any) (TokenUsage, bool) {
	payload := jsonvalue.MapValue(raw)
	if len(payload) == 0 {
		return TokenUsage{}, false
	}

	usage := TokenUsage{Raw: jsonvalue.CloneMap(payload)}
	var matched bool
	read := func(keys ...string) int64 {
		for _, key := range keys {
			if value, ok := jsonvalue.Int64Value(payload[key]); ok {
				matched = true
				return value
			}
		}
		return 0
	}

	usage.InputTokens = read("input_tokens", "prompt_tokens")
	usage.OutputTokens = read("output_tokens", "completion_tokens")
	usage.CacheCreationInputTokens = read("cache_creation_input_tokens", "cache_creation_tokens")
	usage.CacheReadInputTokens = read("cache_read_input_tokens", "cache_read_tokens")
	usage.ReasoningTokens = read("reasoning_tokens", "reasoning_output_tokens")
	usage.TotalTokens = read("total_tokens")
	if usage.TotalTokens == 0 {
		usage.TotalTokens = usage.InputTokens + usage.OutputTokens + usage.CacheCreationInputTokens + usage.CacheReadInputTokens + usage.ReasoningTokens
	}
	return usage, matched
}

// TokenUsageFromResult 从 result message 中提取 usage；优先使用顶层 usage，缺失时聚合 model_usage。
func TokenUsageFromResult(result ResultMessage) (TokenUsage, bool) {
	if usage, ok := ParseTokenUsage(result.Usage); ok {
		return usage, true
	}

	modelUsage := jsonvalue.MapValue(result.ModelUsage)
	if len(modelUsage) == 0 {
		return TokenUsage{}, false
	}
	total := TokenUsage{Raw: jsonvalue.CloneMap(modelUsage)}
	var matched bool
	for _, raw := range modelUsage {
		usage, ok := ParseTokenUsage(raw)
		if !ok {
			continue
		}
		total = total.Add(usage)
		matched = true
	}
	return total, matched
}

// Add 合并两段 usage。
func (u TokenUsage) Add(other TokenUsage) TokenUsage {
	u.InputTokens += other.InputTokens
	u.OutputTokens += other.OutputTokens
	u.CacheCreationInputTokens += other.CacheCreationInputTokens
	u.CacheReadInputTokens += other.CacheReadInputTokens
	u.ReasoningTokens += other.ReasoningTokens
	u.TotalTokens += other.TotalTokens
	if u.Raw == nil && other.Raw != nil {
		u.Raw = jsonvalue.CloneMap(other.Raw)
	}
	return u
}

// IsZero 判断 usage 是否为空。
func (u TokenUsage) IsZero() bool {
	return u.InputTokens == 0 &&
		u.OutputTokens == 0 &&
		u.CacheCreationInputTokens == 0 &&
		u.CacheReadInputTokens == 0 &&
		u.ReasoningTokens == 0 &&
		u.TotalTokens == 0
}

// TokenUsage 返回 result 的归一化 token usage。
func (m ResultMessage) TokenUsage() (TokenUsage, bool) {
	return TokenUsageFromResult(m)
}
