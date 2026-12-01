package protocol

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestEncodeOutboundMessages(t *testing.T) {
	message := NewUserBlocksMessage(
		NewTextContent("hello"),
		NewToolResultContent("tool-1", "done", true).WithErrorCode("permission_request_timeout"),
		NewImageContent("ZmFrZS1pbWFnZQ==", "image/png"),
		NewDocumentContent(map[string]any{"type": "base64", "data": "JVBERi0x"}, "application/pdf", "spec"),
		NewSearchResultContent("tool result", "Spec", "https://example.com/spec", "demo"),
		NewResourceLinkContent("设计文档", "file:///tmp/spec.md", "调试输出"),
	).WithParentToolUseID("tool-parent")

	payload := EncodeOutboundMessage(message, "session-1")
	if payload["type"] != "user" {
		t.Fatalf("payload[type] = %#v, want user", payload["type"])
	}
	if payload["session_id"] != "session-1" {
		t.Fatalf("payload[session_id] = %#v, want session-1", payload["session_id"])
	}
	messagePayload := payload["message"].(map[string]any)
	content := messagePayload["content"].([]map[string]any)
	if len(content) != 6 {
		t.Fatalf("len(content) = %d, want 6", len(content))
	}
	if content[0]["type"] != "text" || content[1]["tool_use_id"] != "tool-1" {
		t.Fatalf("content prefix = %#v, want text + tool_result", content[:2])
	}
	if content[1]["error_code"] != "permission_request_timeout" {
		t.Fatalf("tool result error_code = %#v, want permission timeout", content[1]["error_code"])
	}
	if content[2]["type"] != "image" || content[3]["type"] != "document" || content[4]["type"] != "search_result" || content[5]["type"] != "resource_link" {
		t.Fatalf("content suffix = %#v, want image/document/search_result/resource_link", content[2:])
	}
}

func TestDecodeToolResultErrorCode(t *testing.T) {
	message, err := ParseMessage([]byte(`{
		"type":"user",
		"message":{"role":"user","content":[{
			"type":"tool_result",
			"tool_use_id":"tool-1",
			"content":"等待用户确认超时",
			"is_error":true,
			"error_code":"permission_request_timeout"
		}]}
	}`))
	if err != nil {
		t.Fatalf("ParseMessage(tool result) error = %v", err)
	}
	if message.User == nil || len(message.User.Message.Content) != 1 {
		t.Fatalf("tool result message = %#v, want one content block", message)
	}
	block, ok := AsToolResultBlock(message.User.Message.Content[0])
	if !ok {
		t.Fatalf("content block = %#v, want tool result", message.User.Message.Content[0])
	}
	if block.ErrorCode != "permission_request_timeout" {
		t.Fatalf("ErrorCode = %q, want permission timeout", block.ErrorCode)
	}
	if block.RawPayload()["error_code"] != "permission_request_timeout" {
		t.Fatalf("raw payload = %#v, want error_code", block.RawPayload())
	}
}

func TestEncodeOutboundMessageWithOptions(t *testing.T) {
	message := NewUserTextMessageWithOptions("continue", OutboundMessageOptions{
		MessageUUID:     " message-1 ",
		Meta:            true,
		HiddenFromUser:  true,
		RecallQuery:     "original user intent",
		Purpose:         "host_continuation",
		Priority:        "internal",
		ToolAccess:      "none",
		MaxOutputTokens: 400,
		SkipAutoMemory:  true,
		Metadata:        map[string]string{"task_id": "task-1"},
	})

	payload := EncodeOutboundMessage(message, "session-1")
	if payload["uuid"] != "message-1" {
		t.Fatalf("payload uuid = %#v, want message-1", payload["uuid"])
	}
	if payload["is_meta"] != true || payload["is_synthetic"] != true || payload["hidden_from_user"] != true {
		t.Fatalf("payload options = %#v, want meta/synthetic/hidden", payload)
	}
	if payload["purpose"] != "host_continuation" || payload["priority"] != "internal" {
		t.Fatalf("payload purpose/priority = %#v, want host continuation", payload)
	}
	if payload["tool_access"] != "none" {
		t.Fatalf("payload tool_access = %#v, want none", payload["tool_access"])
	}
	if payload["max_output_tokens"] != 400 {
		t.Fatalf("payload max_output_tokens = %#v, want 400", payload["max_output_tokens"])
	}
	if payload["skip_auto_memory"] != true {
		t.Fatalf("payload skip_auto_memory = %#v, want true", payload["skip_auto_memory"])
	}
	if payload["recall_query"] != "original user intent" {
		t.Fatalf("payload recall_query = %#v, want original user intent", payload["recall_query"])
	}
	metadata := payload["metadata"].(map[string]string)
	if metadata["task_id"] != "task-1" {
		t.Fatalf("metadata = %#v, want task_id", metadata)
	}
}

func TestDecodeAssistantMessageDoesNotInventError(t *testing.T) {
	message, err := DecodeMessage(map[string]any{
		"type":       "assistant",
		"session_id": "session-1",
		"message": map[string]any{
			"role":  "assistant",
			"model": "model-1",
			"content": []any{
				map[string]any{"type": "text", "text": "done"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if message.Assistant == nil {
		t.Fatal("Assistant = nil")
	}
	if message.Assistant.Error != "" {
		t.Fatalf("Assistant.Error = %q, want empty", message.Assistant.Error)
	}
}

func TestParseResultMessage(t *testing.T) {
	resultMessage, err := ParseMessage([]byte(`{
		"type":"result",
		"subtype":"success",
		"session_id":"session-1",
		"uuid":"uuid-result",
		"duration_ms":100,
		"duration_api_ms":90,
		"is_error":false,
		"num_turns":1,
		"result":"done",
		"terminal_reason":"completed",
		"total_cost_usd":1.25,
		"fast_mode_state":"on",
		"model_usage":{"nexus-sonnet":{"input_tokens":10,"output_tokens":20}},
		"permission_denials":[{"tool_name":"Bash","tool_use_id":"tool-1","tool_input":{"command":"rm -rf /"}}]
	}`))
	if err != nil {
		t.Fatalf("ParseMessage(result) error = %v", err)
	}
	if resultMessage.Result == nil {
		t.Fatal("resultMessage.Result is nil")
	}
	if resultMessage.Result.Result != "done" {
		t.Fatalf("result = %q, want done", resultMessage.Result.Result)
	}
	if resultMessage.Result.TerminalReason != "completed" {
		t.Fatalf("terminal reason = %q, want completed", resultMessage.Result.TerminalReason)
	}
	if resultMessage.Result.TotalCostUSD != 1.25 {
		t.Fatalf("total cost = %v, want 1.25", resultMessage.Result.TotalCostUSD)
	}
	if resultMessage.Result.FastModeState != "on" {
		t.Fatalf("fast mode state = %q, want on", resultMessage.Result.FastModeState)
	}
	modelUsage := resultMessage.Result.ModelUsage["nexus-sonnet"].(map[string]any)
	if got := modelUsage["input_tokens"]; got != float64(10) {
		t.Fatalf("input_tokens = %#v, want 10", got)
	}
	if len(resultMessage.Result.PermissionDenials) != 1 {
		t.Fatalf("len(permission denials) = %d, want 1", len(resultMessage.Result.PermissionDenials))
	}
}

func TestParseResultMessageAcceptsClaudeCodeModelUsage(t *testing.T) {
	resultMessage, err := ParseMessage([]byte(`{
		"type":"result",
		"subtype":"success",
		"session_id":"session-1",
		"uuid":"uuid-result-cc",
		"modelUsage":{"nexus-sonnet":{"input_tokens":10}}
	}`))
	if err != nil {
		t.Fatalf("ParseMessage(result Claude Code wire) error = %v", err)
	}
	if resultMessage.Result == nil {
		t.Fatal("resultMessage.Result is nil")
	}
	usage, _ := resultMessage.Result.ModelUsage["nexus-sonnet"].(map[string]any)
	if usage["input_tokens"] != float64(10) {
		t.Fatalf("ModelUsage = %#v, want Claude Code modelUsage decoded", resultMessage.Result.ModelUsage)
	}
}

func TestParseClaudeCodePublicMessageFields(t *testing.T) {
	initMessage, err := ParseMessage([]byte(`{
		"type":"system",
		"subtype":"init",
		"apiKeySource":"ANTHROPIC_API_KEY",
		"claude_code_version":"2.1.88",
		"permissionMode":"acceptEdits",
		"plugins":[{"name":"demo","path":"/tmp/demo","source":"demo@inline"}],
		"fast_mode_state":"on"
	}`))
	if err != nil {
		t.Fatalf("ParseMessage(init) error = %v", err)
	}
	init := initMessage.System.Init
	if init.APIKeySource != "ANTHROPIC_API_KEY" || init.PermissionMode != "acceptEdits" {
		t.Fatalf("init CC fields = %#v", init)
	}
	if init.ClaudeCodeVersion != "2.1.88" || init.RuntimeVersion != "2.1.88" || init.FastModeState != "on" {
		t.Fatalf("init version/state = %#v", init)
	}
	if len(init.Plugins) != 1 || init.Plugins[0].Source != "demo@inline" {
		t.Fatalf("init plugins = %#v", init.Plugins)
	}

	userMessage, err := ParseMessage([]byte(`{
		"type":"user",
		"isReplay":true,
		"isSynthetic":true,
		"message":{"role":"user","content":"resume"}
	}`))
	if err != nil {
		t.Fatalf("ParseMessage(user) error = %v", err)
	}
	if !userMessage.User.IsReplay || !userMessage.User.IsSynthetic {
		t.Fatalf("user CC fields = %#v", userMessage.User)
	}
}

func TestParseTaskProgressMessage(t *testing.T) {
	message, err := ParseMessage([]byte(`{
		"type":"task_progress",
		"session_id":"session-1",
		"task_id":"task-1",
		"tool_use_id":"tool-1",
		"agent_id":"agent-1",
		"agent_type":"worker",
		"child_session_id":"child-1",
		"description":"运行子任务",
		"task_type":"local_agent",
		"last_tool_name":"Read",
		"parent_task_id":"parent-1",
		"summary":"已读取文件",
		"usage":{"total_tokens":123,"tool_uses":2,"duration_ms":456}
	}`))
	if err != nil {
		t.Fatalf("ParseMessage(task_progress) error = %v", err)
	}
	if message.Type != MessageTypeTaskProgress {
		t.Fatalf("Type = %q, want task_progress", message.Type)
	}
	if message.TaskProgress == nil {
		t.Fatal("TaskProgress = nil")
	}
	if message.TaskProgress.TaskID != "task-1" {
		t.Fatalf("TaskID = %q, want task-1", message.TaskProgress.TaskID)
	}
	if message.TaskProgress.AgentID != "agent-1" || message.TaskProgress.AgentType != "worker" {
		t.Fatalf("Agent fields = %#v, want agent-1/worker", message.TaskProgress)
	}
	if message.TaskProgress.ChildSessionID != "child-1" || message.TaskProgress.TaskType != "local_agent" {
		t.Fatalf("Thread fields = %#v, want child-1/local_agent", message.TaskProgress)
	}
	if message.TaskProgress.ParentTaskID != "parent-1" {
		t.Fatalf("ParentTaskID = %q, want parent-1", message.TaskProgress.ParentTaskID)
	}
	if message.TaskProgress.Usage.TotalTokens != 123 {
		t.Fatalf("TotalTokens = %d, want 123", message.TaskProgress.Usage.TotalTokens)
	}
}

func TestParseStructuredOutputAttachmentMessage(t *testing.T) {
	message, err := ParseMessage([]byte(`{
		"type":"attachment",
		"session_id":"session-1",
		"uuid":"attachment-1",
		"attachment":{
			"type":"structured_output",
			"data":{
				"agentId":"agent-child-1",
				"agentType":"Explore",
				"description":"调研产品规格",
				"status":"completed",
				"toolUseId":"call-agent"
			}
		}
	}`))
	if err != nil {
		t.Fatalf("ParseMessage(attachment) error = %v", err)
	}
	if message.Type != MessageTypeAttachment || message.Attachment == nil {
		t.Fatalf("attachment message = %#v", message)
	}
	if message.Attachment.Type != "structured_output" {
		t.Fatalf("Attachment.Type = %q, want structured_output", message.Attachment.Type)
	}
	data, ok := message.Attachment.Data.(map[string]any)
	if !ok || data["agentId"] != "agent-child-1" || data["toolUseId"] != "call-agent" {
		t.Fatalf("Attachment.Data = %#v", message.Attachment.Data)
	}
	if message.Attachment.Additional["data"] == nil {
		t.Fatalf("Attachment.Additional = %#v, want raw data", message.Attachment.Additional)
	}
}

func TestParseTaskStartedMessage(t *testing.T) {
	message, err := ParseMessage([]byte(`{
		"type":"task_started",
		"session_id":"session-1",
		"task_id":"task-1",
		"tool_use_id":"tool-1",
		"agent_id":"agent-1",
		"agent_type":"worker",
		"child_session_id":"child-1",
		"description":"运行子任务",
		"output_file":"/tmp/task.out",
		"parent_task_id":"parent-1",
		"prompt":"inspect code"
	}`))
	if err != nil {
		t.Fatalf("ParseMessage(task_started) error = %v", err)
	}
	if message.Type != MessageTypeTaskStarted {
		t.Fatalf("Type = %q, want task_started", message.Type)
	}
	if message.TaskStarted == nil {
		t.Fatal("TaskStarted = nil")
	}
	if message.TaskStarted.AgentID != "agent-1" || message.TaskStarted.AgentType != "worker" {
		t.Fatalf("Agent fields = %#v, want agent-1/worker", message.TaskStarted)
	}
	if message.TaskStarted.ChildSessionID != "child-1" {
		t.Fatalf("ChildSessionID = %q, want child-1", message.TaskStarted.ChildSessionID)
	}
	if message.TaskStarted.OutputFile != "/tmp/task.out" || message.TaskStarted.ParentTaskID != "parent-1" {
		t.Fatalf("TaskStarted = %#v, want output file and parent task id", message.TaskStarted)
	}
}

func TestParseSystemTaskNotificationMessage(t *testing.T) {
	message, err := ParseMessage([]byte(`{
		"type":"system",
		"subtype":"task_notification",
		"session_id":"session-1",
		"task_id":"task-1",
		"run_generation":3,
		"tool_use_id":"tool-1",
		"agent_id":"agent-1",
		"agent_type":"worker",
		"child_session_id":"child-1",
		"parent_task_id":"parent-1",
		"status":"completed",
		"output_file":"/tmp/task.out",
		"transcript_path":"/tmp/subagent.jsonl",
		"usage":{"total_tokens":123,"tool_uses":2,"duration_ms":456},
		"summary":"完成"
	}`))
	if err != nil {
		t.Fatalf("ParseMessage(system task_notification) error = %v", err)
	}
	if message.System == nil || message.System.TaskNotification == nil {
		t.Fatal("System.TaskNotification = nil")
	}
	if message.System.TaskNotification.Status != "completed" {
		t.Fatalf("Status = %q, want completed", message.System.TaskNotification.Status)
	}
	if message.System.TaskNotification.RunGeneration != 3 {
		t.Fatalf("RunGeneration = %d, want 3", message.System.TaskNotification.RunGeneration)
	}
	if message.System.TaskNotification.AgentID != "agent-1" || message.System.TaskNotification.AgentType != "worker" {
		t.Fatalf("Agent fields = %#v, want agent-1/worker", message.System.TaskNotification)
	}
	if message.System.TaskNotification.ChildSessionID != "child-1" {
		t.Fatalf("ChildSessionID = %q, want child-1", message.System.TaskNotification.ChildSessionID)
	}
	if message.System.TaskNotification.ParentTaskID != "parent-1" {
		t.Fatalf("ParentTaskID = %q, want parent-1", message.System.TaskNotification.ParentTaskID)
	}
	if message.System.TaskNotification.TranscriptPath != "/tmp/subagent.jsonl" {
		t.Fatalf("TranscriptPath = %q, want transcript path", message.System.TaskNotification.TranscriptPath)
	}
	if message.System.TaskNotification.Usage.ToolUses != 2 {
		t.Fatalf("Usage = %#v, want tool uses", message.System.TaskNotification.Usage)
	}
}

func TestParseTopLevelTaskNotificationMessage(t *testing.T) {
	message, err := ParseMessage([]byte(`{
		"type":"task_notification",
		"session_id":"session-1",
		"task_id":"task-1",
		"agent_id":"agent-1",
		"agent_type":"worker",
		"status":"failed",
		"output_file":"/tmp/task.out",
		"transcript_path":"/tmp/subagent.jsonl",
		"summary":"失败"
	}`))
	if err != nil {
		t.Fatalf("ParseMessage(task_notification) error = %v", err)
	}
	if message.Type != MessageTypeTaskNotification {
		t.Fatalf("Type = %q, want task_notification", message.Type)
	}
	if message.TaskNotification == nil {
		t.Fatal("TaskNotification = nil")
	}
	if message.TaskNotification.AgentID != "agent-1" || message.TaskNotification.AgentType != "worker" {
		t.Fatalf("Agent fields = %#v, want agent-1/worker", message.TaskNotification)
	}
	if message.TaskNotification.TranscriptPath != "/tmp/subagent.jsonl" {
		t.Fatalf("TranscriptPath = %q, want transcript path", message.TaskNotification.TranscriptPath)
	}
}

func TestParseSystemTaskUpdatedMessage(t *testing.T) {
	message, err := ParseMessage([]byte(`{
		"type":"system",
		"subtype":"task_updated",
		"session_id":"session-1",
		"task_id":"task-1",
		"patch":{
			"status":"killed",
			"description":"停止子任务",
			"end_time":1710000000000,
			"total_paused_ms":42,
			"error":"user stopped",
			"is_backgrounded":true
		}
	}`))
	if err != nil {
		t.Fatalf("ParseMessage(system task_updated) error = %v", err)
	}
	if message.Type != MessageTypeSystem {
		t.Fatalf("Type = %q, want system", message.Type)
	}
	if message.System == nil || message.System.TaskUpdated == nil {
		t.Fatal("System.TaskUpdated = nil")
	}
	if message.System.TaskUpdated.TaskID != "task-1" {
		t.Fatalf("TaskID = %q, want task-1", message.System.TaskUpdated.TaskID)
	}
	if message.System.TaskUpdated.Status != "killed" {
		t.Fatalf("Status = %q, want killed", message.System.TaskUpdated.Status)
	}
	if message.System.TaskUpdated.Patch.TotalPausedMS != 42 {
		t.Fatalf("TotalPausedMS = %d, want 42", message.System.TaskUpdated.Patch.TotalPausedMS)
	}
	if !message.System.TaskUpdated.Patch.IsBackgrounded {
		t.Fatal("IsBackgrounded = false, want true")
	}
}

func TestParseSystemMemorySavedMessage(t *testing.T) {
	message, err := ParseMessage([]byte(`{
		"type":"system",
		"subtype":"memory_saved",
		"session_id":"session-1",
		"verb":"Improved",
		"written_paths":["/memory/project.md"]
	}`))
	if err != nil {
		t.Fatalf("ParseMessage(system memory_saved) error = %v", err)
	}
	if message.Type != MessageTypeSystem || message.System == nil || message.System.MemorySaved == nil {
		t.Fatalf("message = %#v, want typed memory_saved", message)
	}
	if message.System.MemorySaved.Verb != "Improved" || len(message.System.MemorySaved.WrittenPaths) != 1 || message.System.MemorySaved.WrittenPaths[0] != "/memory/project.md" {
		t.Fatalf("MemorySaved = %#v", message.System.MemorySaved)
	}
}

func TestParseUnknownMessagePreservesWireType(t *testing.T) {
	message, err := ParseMessage([]byte(`{
		"type":"thinking_tokens",
		"session_id":"session-1",
		"estimated_tokens":128
	}`))
	if err != nil {
		t.Fatalf("ParseMessage(thinking_tokens) error = %v", err)
	}
	if message.Type != MessageType("thinking_tokens") {
		t.Fatalf("Type = %q, want thinking_tokens", message.Type)
	}
	if message.Raw["estimated_tokens"] != float64(128) {
		t.Fatalf("Raw estimated_tokens = %#v, want 128", message.Raw["estimated_tokens"])
	}
}

func TestParseToolProgressMessage(t *testing.T) {
	message, err := ParseMessage([]byte(`{
		"type":"tool_progress",
		"session_id":"session-1",
		"tool_use_id":"agent-msg-1",
		"parent_tool_use_id":"call-agent",
		"tool_name":"Agent",
		"elapsed_time_seconds":3.5,
		"task_id":"agent-1",
		"data":{"type":"agent_progress","agent_id":"agent-1"}
	}`))
	if err != nil {
		t.Fatalf("ParseMessage(tool_progress) error = %v", err)
	}
	if message.Type != MessageTypeToolProgress {
		t.Fatalf("Type = %q, want tool_progress", message.Type)
	}
	if message.ToolProgress == nil {
		t.Fatal("ToolProgress = nil")
	}
	if message.ToolProgress.ToolUseID != "agent-msg-1" || message.ToolProgress.ToolName != "Agent" {
		t.Fatalf("ToolProgress = %#v, want tool id/name", message.ToolProgress)
	}
	if message.ToolProgress.ParentToolUseID == nil || *message.ToolProgress.ParentToolUseID != "call-agent" {
		t.Fatalf("ParentToolUseID = %#v, want call-agent", message.ToolProgress.ParentToolUseID)
	}
	if message.ToolProgress.TaskID != "agent-1" || message.ToolProgress.ElapsedTimeSeconds != 3.5 {
		t.Fatalf("ToolProgress = %#v, want task id and elapsed", message.ToolProgress)
	}
	if message.ToolProgress.Additional["data"] == nil {
		t.Fatalf("Additional = %#v, want raw data", message.ToolProgress.Additional)
	}
}

func TestParsePassiveSDKMessages(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want MessageType
	}{
		{
			name: "stream request start",
			raw:  `{"type":"stream_request_start","session_id":"session-1"}`,
			want: MessageTypeStreamRequestStart,
		},
		{
			name: "tool use summary",
			raw:  `{"type":"tool_use_summary","session_id":"session-1","summary":"Read x2","preceding_tool_use_ids":["tool-1","tool-2"]}`,
			want: MessageTypeToolUseSummary,
		},
		{
			name: "prompt suggestion",
			raw:  `{"type":"prompt_suggestion","session_id":"session-1","suggestion":"继续检查测试"}`,
			want: MessageTypePromptSuggestion,
		},
		{
			name: "auth status",
			raw:  `{"type":"auth_status","session_id":"session-1","isAuthenticating":true,"output":["登录中"],"error":"需要授权"}`,
			want: MessageTypeAuthStatus,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			message, err := ParseMessage([]byte(tt.raw))
			if err != nil {
				t.Fatalf("ParseMessage() error = %v", err)
			}
			if message.Type != tt.want || message.Raw["type"] == nil {
				t.Fatalf("Type = %q Raw = %#v, want %q", message.Type, message.Raw, tt.want)
			}
		})
	}
}

func decodeToolResultBlock(t testing.TB, content any) ToolResultBlock {
	t.Helper()
	block := map[string]any{"type": "tool_result", "tool_use_id": "t1"}
	if content != nil {
		block["content"] = content
	}
	message, err := DecodeMessage(map[string]any{
		"type":    "user",
		"message": map[string]any{"role": "user", "content": []any{block}},
	})
	if err != nil {
		t.Fatal(err)
	}
	result, ok := AsToolResultBlock(message.User.Message.Content[0])
	if !ok {
		t.Fatalf("block = %#v, want tool_result", message.User.Message.Content[0])
	}
	return result
}

// TestToolResultBlockContentAccessors 对照解码值访问器与原先预编码 JSON 的读取语义。
func TestToolResultBlockContentAccessors(t *testing.T) {
	cases := map[string]struct {
		content    any
		wantString string
		wantOK     bool
	}{
		"string":  {"<b>\"quoted\"</b>", "<b>\"quoted\"</b>", true},
		"empty":   {"", "", true},
		"array":   {[]any{map[string]any{"type": "text", "text": "hi"}}, "", false},
		"object":  {map[string]any{"a": 1.0}, "", false},
		"missing": {nil, "", false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			block := decodeToolResultBlock(t, tc.content)
			if !reflect.DeepEqual(block.Content, tc.content) {
				t.Fatalf("Content = %#v, want decoded %#v", block.Content, tc.content)
			}
			assertToolResultReads(t, block, tc.content, tc.wantString, tc.wantOK)
		})
	}
}

// TestToolResultBlockAcceptsRawMessageContent 保持手工构造块时 json.RawMessage 的读取语义。
func TestToolResultBlockAcceptsRawMessageContent(t *testing.T) {
	assertToolResultReads(t, ToolResultBlock{Content: json.RawMessage(`"ok"`)}, "ok", "ok", true)
	assertToolResultReads(t, ToolResultBlock{Content: json.RawMessage(`[1,2]`)}, []any{1.0, 2.0}, "", false)
	assertToolResultReads(t, ToolResultBlock{Content: json.RawMessage(nil)}, nil, "", false)
}

func assertToolResultReads(t *testing.T, block ToolResultBlock, decoded any, wantString string, wantOK bool) {
	t.Helper()
	var wantJSON json.RawMessage
	if decoded != nil {
		wantJSON, _ = json.Marshal(decoded)
	}
	if got := block.ContentJSON(); string(got) != string(wantJSON) {
		t.Fatalf("ContentJSON = %s, want %s", got, wantJSON)
	}
	if got, ok := block.ContentString(); got != wantString || ok != wantOK {
		t.Fatalf("ContentString = %q, %t; want %q, %t", got, ok, wantString, wantOK)
	}
	var got any
	if err := block.DecodeContent(&got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, decoded) {
		t.Fatalf("DecodeContent = %#v, want %#v", got, decoded)
	}
}

func TestClassifyTerminal(t *testing.T) {
	cases := []struct {
		name           string
		subtype        string
		terminalReason string
		want           TerminalCategory
	}{
		{name: "success subtype", subtype: "success", want: TerminalCategorySuccess},
		{name: "completed reason", terminalReason: "completed", want: TerminalCategorySuccess},
		{name: "interrupted", terminalReason: "user_interrupt", want: TerminalCategoryInterrupted},
		{name: "limit", terminalReason: "max_output_tokens", want: TerminalCategoryLimit},
		{name: "cancelled", subtype: "cancelled", want: TerminalCategoryCancelled},
		{name: "error", subtype: "error", want: TerminalCategoryError},
		{name: "CC execution error", subtype: "error_during_execution", want: TerminalCategoryError},
		{name: "CC turn limit", subtype: "error_max_turns", want: TerminalCategoryLimit},
		{name: "unknown", subtype: "mystery", want: TerminalCategoryUnknown},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyTerminal(tc.subtype, tc.terminalReason); got != tc.want {
				t.Fatalf("ClassifyTerminal() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestResultMessageTerminalCategoryUsesIsErrorFallback(t *testing.T) {
	result := ResultMessage{Subtype: "mystery", IsError: true}
	if got := result.TerminalCategory(); got != TerminalCategoryError {
		t.Fatalf("TerminalCategory() = %q, want error", got)
	}
	result = ResultMessage{Subtype: "success", IsError: true}
	if got := result.TerminalCategory(); got != TerminalCategoryError {
		t.Fatalf("TerminalCategory(success + is_error) = %q, want error", got)
	}
	if !TerminalCategoryInterrupted.IsUserInterrupted() {
		t.Fatal("interrupted IsUserInterrupted() = false, want true")
	}
	if !TerminalCategoryError.IsRetryable() {
		t.Fatal("error IsRetryable() = false, want true")
	}
}

func TestParseTokenUsage(t *testing.T) {
	raw := map[string]any{
		"input_tokens":                json.Number("10"),
		"output_tokens":               float64(20),
		"cache_creation_input_tokens": int64(3),
		"cache_read_input_tokens":     4,
		"reasoning_tokens":            5,
		"provider_field":              "kept",
	}

	usage, ok := ParseTokenUsage(raw)
	if !ok {
		t.Fatal("ParseTokenUsage() ok = false, want true")
	}
	if usage.InputTokens != 10 || usage.OutputTokens != 20 || usage.CacheCreationInputTokens != 3 || usage.CacheReadInputTokens != 4 || usage.ReasoningTokens != 5 {
		t.Fatalf("usage = %#v, want parsed token fields", usage)
	}
	if usage.TotalTokens != 42 {
		t.Fatalf("TotalTokens = %d, want 42", usage.TotalTokens)
	}
	if usage.Raw["provider_field"] != "kept" {
		t.Fatalf("Raw = %#v, want provider field preserved", usage.Raw)
	}
}

func TestTokenUsageFromResultFallsBackToModelUsage(t *testing.T) {
	result := ResultMessage{
		ModelUsage: map[string]any{
			"model-a": map[string]any{"input_tokens": 10, "output_tokens": 20},
			"model-b": map[string]any{"input_tokens": 3, "output_tokens": 4},
		},
	}

	usage, ok := result.TokenUsage()
	if !ok {
		t.Fatal("TokenUsage() ok = false, want true")
	}
	if usage.InputTokens != 13 || usage.OutputTokens != 24 || usage.TotalTokens != 37 {
		t.Fatalf("usage = %#v, want aggregated model usage", usage)
	}
}
