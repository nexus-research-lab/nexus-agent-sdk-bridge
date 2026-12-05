package hook

import (
	"context"
	"time"

	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/internal/jsonvalue"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/permission"
)

// Event 表示 SDK 支持的 hook 事件名。
type Event string

const (
	EventPreToolUse         Event = "PreToolUse"
	EventPostToolUse        Event = "PostToolUse"
	EventPostToolUseFailure Event = "PostToolUseFailure"
	EventNotification       Event = "Notification"
	EventUserPromptSubmit   Event = "UserPromptSubmit"
	EventSessionStart       Event = "SessionStart"
	EventSessionEnd         Event = "SessionEnd"
	EventStop               Event = "Stop"
	EventStopFailure        Event = "StopFailure"
	EventSubagentStart      Event = "SubagentStart"
	EventSubagentStop       Event = "SubagentStop"
	EventPreCompact         Event = "PreCompact"
	EventPostCompact        Event = "PostCompact"
	EventPermissionRequest  Event = "PermissionRequest"
	EventSetup              Event = "Setup"
	EventTaskCreated        Event = "TaskCreated"
	EventTaskCompleted      Event = "TaskCompleted"
	EventElicitation        Event = "Elicitation"
	EventElicitationResult  Event = "ElicitationResult"
	EventConfigChange       Event = "ConfigChange"
	EventWorktreeCreate     Event = "WorktreeCreate"
	EventWorktreeRemove     Event = "WorktreeRemove"
	EventInstructionsLoaded Event = "InstructionsLoaded"
	EventCwdChanged         Event = "CwdChanged"
	EventFileChanged        Event = "FileChanged"
)

// Input 表示 hook 输入。
type Input struct {
	EventName            Event          `json:"hook_event_name,omitempty"`
	SessionID            string         `json:"session_id,omitempty"`
	TranscriptPath       string         `json:"transcript_path,omitempty"`
	CWD                  string         `json:"cwd,omitempty"`
	PermissionMode       string         `json:"permission_mode,omitempty"`
	AgentID              string         `json:"agent_id,omitempty"`
	AgentType            string         `json:"agent_type,omitempty"`
	ToolName             string         `json:"tool_name,omitempty"`
	ToolInput            any            `json:"tool_input,omitempty"`
	ToolResponse         any            `json:"tool_response,omitempty"`
	ToolUseID            string         `json:"tool_use_id,omitempty"`
	Error                string         `json:"error,omitempty"`
	ErrorDetails         string         `json:"error_details,omitempty"`
	IsInterrupt          bool           `json:"is_interrupt,omitempty"`
	Reason               string         `json:"reason,omitempty"`
	Message              string         `json:"message,omitempty"`
	Title                string         `json:"title,omitempty"`
	NotificationType     string         `json:"notification_type,omitempty"`
	Prompt               string         `json:"prompt,omitempty"`
	Source               string         `json:"source,omitempty"`
	Model                string         `json:"model,omitempty"`
	Trigger              string         `json:"trigger,omitempty"`
	StopHookActive       *bool          `json:"stop_hook_active,omitempty"`
	LastAssistantMessage string         `json:"last_assistant_message,omitempty"`
	AgentTranscriptPath  string         `json:"agent_transcript_path,omitempty"`
	CustomInstructions   any            `json:"custom_instructions,omitempty"`
	CompactSummary       string         `json:"compact_summary,omitempty"`
	TaskID               string         `json:"task_id,omitempty"`
	TaskSubject          string         `json:"task_subject,omitempty"`
	TaskDescription      string         `json:"task_description,omitempty"`
	MCPServerName        string         `json:"mcp_server_name,omitempty"`
	Mode                 string         `json:"mode,omitempty"`
	URL                  string         `json:"url,omitempty"`
	ElicitationID        string         `json:"elicitation_id,omitempty"`
	RequestedSchema      map[string]any `json:"requested_schema,omitempty"`
	Action               string         `json:"action,omitempty"`
	Content              map[string]any `json:"content,omitempty"`
	FilePath             string         `json:"file_path,omitempty"`
	MemoryType           string         `json:"memory_type,omitempty"`
	LoadReason           string         `json:"load_reason,omitempty"`
	Globs                []string       `json:"globs,omitempty"`
	TriggerFilePath      string         `json:"trigger_file_path,omitempty"`
	ParentFilePath       string         `json:"parent_file_path,omitempty"`
	Name                 string         `json:"name,omitempty"`
	WorktreePath         string         `json:"worktree_path,omitempty"`
	OldCWD               string         `json:"old_cwd,omitempty"`
	NewCWD               string         `json:"new_cwd,omitempty"`
	FileEvent            string         `json:"event,omitempty"`
	Data                 map[string]any `json:"data,omitempty"`
}

// AppliedAck 表示 runtime 已将一次 hook 响应合并进执行上下文。
type AppliedAck struct {
	RequestID     string
	HookEventName Event
	ToolUseID     string
	SessionID     string
}

// Output 表示 hook 输出。
type Output struct {
	Async             *bool            `json:"async,omitempty"`
	AsyncTimeout      time.Duration    `json:"-"`
	Continue          *bool            `json:"continue,omitempty"`
	SuppressOutput    *bool            `json:"suppressOutput,omitempty"`
	StopReason        string           `json:"stopReason,omitempty"`
	Decision          string           `json:"decision,omitempty"`
	SystemMessage     string           `json:"systemMessage,omitempty"`
	Reason            string           `json:"reason,omitempty"`
	SpecificOutput    *SpecificOutput  `json:"-"`
	RawSpecificOutput map[string]any   `json:"hookSpecificOutput,omitempty"`
	OnApplied         func(AppliedAck) `json:"-"`
}

// ToMap 将 Output 转换为控制协议所需的 map。
func (o Output) ToMap() map[string]any {
	result := map[string]any{}
	if o.Async != nil {
		result["async"] = *o.Async
		if o.AsyncTimeout > 0 {
			result["asyncTimeout"] = o.AsyncTimeout.Milliseconds()
		}
	}
	if o.Continue != nil {
		result["continue"] = *o.Continue
	}
	if o.SuppressOutput != nil {
		result["suppressOutput"] = *o.SuppressOutput
	}
	if o.StopReason != "" {
		result["stopReason"] = o.StopReason
	}
	if o.Decision != "" {
		result["decision"] = o.Decision
	}
	if o.SystemMessage != "" {
		result["systemMessage"] = o.SystemMessage
	}
	if o.Reason != "" {
		result["reason"] = o.Reason
	}
	if len(o.RawSpecificOutput) > 0 {
		result["hookSpecificOutput"] = o.RawSpecificOutput
	} else if o.SpecificOutput != nil {
		result["hookSpecificOutput"] = o.SpecificOutput.ToMap()
	}
	return result
}

// SpecificOutput 表示 hook_specific_output 的常用强类型变体，同时保留开放扩展。
type SpecificOutput struct {
	HookEventName             Event
	PermissionDecision        permission.Behavior
	PermissionDecisionReason  string
	UpdatedInput              map[string]any
	AdditionalContext         string
	InitialUserMessage        string
	WatchPaths                []string
	UpdatedMCPToolOutput      any
	Retry                     *bool
	PermissionRequestDecision *permission.Decision
	Action                    string
	Content                   map[string]any
	WorktreePath              string
	Extra                     map[string]any
}

// ToMap 将强类型 hook-specific output 转换为 JSON 形状。
func (o SpecificOutput) ToMap() map[string]any {
	result := jsonvalue.CloneMapPreserveTypedSlices(o.Extra)
	if result == nil {
		result = map[string]any{}
	}
	if o.HookEventName != "" {
		result["hookEventName"] = string(o.HookEventName)
	}
	if o.PermissionDecision != "" {
		result["permissionDecision"] = string(o.PermissionDecision)
	}
	if o.PermissionDecisionReason != "" {
		result["permissionDecisionReason"] = o.PermissionDecisionReason
	}
	if len(o.UpdatedInput) > 0 {
		result["updatedInput"] = jsonvalue.CloneMapPreserveTypedSlices(o.UpdatedInput)
	}
	if o.AdditionalContext != "" {
		result["additionalContext"] = o.AdditionalContext
	}
	if o.InitialUserMessage != "" {
		result["initialUserMessage"] = o.InitialUserMessage
	}
	if len(o.WatchPaths) > 0 {
		result["watchPaths"] = append([]string(nil), o.WatchPaths...)
	}
	if o.UpdatedMCPToolOutput != nil {
		result["updatedMCPToolOutput"] = jsonvalue.CloneValuePreserveTypedSlices(o.UpdatedMCPToolOutput)
	}
	if o.Retry != nil {
		result["retry"] = *o.Retry
	}
	if o.PermissionRequestDecision != nil {
		result["decision"] = o.PermissionRequestDecision.ToMap()
	}
	if o.Action != "" {
		result["action"] = o.Action
	}
	if len(o.Content) > 0 {
		result["content"] = jsonvalue.CloneMapPreserveTypedSlices(o.Content)
	}
	if o.WorktreePath != "" {
		result["worktreePath"] = o.WorktreePath
	}
	return result
}

// NewInput 将 hook callback 输入 map 解码为强类型 Input。
func NewInput(input map[string]any) Input {
	// 只深拷贝一次输入 map，解码标量头字段时跳过大载荷键以避免重复序列化。
	data := jsonvalue.CloneMapPreserveTypedSlices(input)
	var out Input
	if len(data) > 0 {
		headers := make(map[string]any, len(data))
		for key, value := range data {
			switch key {
			case "tool_input", "tool_response", "custom_instructions", "requested_schema", "content":
				continue
			}
			headers[key] = value
		}
		out = jsonvalue.DecodeMapInto[Input](headers)
	}
	out.ToolInput = data["tool_input"]
	out.ToolResponse = data["tool_response"]
	out.CustomInstructions = data["custom_instructions"]
	out.RequestedSchema = optionalAnyMap(data["requested_schema"])
	out.Content = optionalAnyMap(data["content"])
	out.Data = data
	return out
}

func optionalAnyMap(value any) map[string]any {
	out, ok := jsonvalue.AnyMap(value)
	if !ok || len(out) == 0 {
		return nil
	}
	return out
}

// Callback 表示 hook 回调。
type Callback func(context.Context, Input, string) (Output, error)

// Matcher 表示 hook 匹配器。
type Matcher struct {
	Matcher string
	Hooks   []Callback
	Timeout time.Duration
}
