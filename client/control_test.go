package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/hook"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/permission"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/protocol"
)

type failingControlTransport struct {
	writeErr error
	writes   int
}

func (t *failingControlTransport) Start(context.Context) error { return nil }

func (t *failingControlTransport) ReadJSON() (map[string]any, error) {
	return nil, errors.New("not implemented")
}

func (t *failingControlTransport) WriteJSON(any) error {
	t.writes++
	return t.writeErr
}

func (t *failingControlTransport) EndInput() error  { return nil }
func (t *failingControlTransport) Interrupt() error { return nil }
func (t *failingControlTransport) Wait() error      { return nil }
func (t *failingControlTransport) Close() error     { return nil }

func TestHandleControlRequestMarksTransportFailedWhenResponseWriteFails(t *testing.T) {
	transport := &failingControlTransport{
		writeErr: errors.New("process: write payload failed: Stream closed"),
	}
	core := newSessionCoreWithTransport(Options{}, transport)
	core.lifecycle.setConnected(true)

	core.handleControlRequest(map[string]any{
		"request_id": "request-hook",
		"request": map[string]any{
			"subtype": "unsupported",
		},
	})

	if transport.writes != 1 {
		t.Fatalf("WriteJSON calls = %d, want 1", transport.writes)
	}
	if core.isConnected() {
		t.Fatal("session should be marked disconnected after control response write failure")
	}
	readErr := core.lifecycle.readError()
	if readErr == nil || !strings.Contains(readErr.Error(), "send control response failed") ||
		!strings.Contains(readErr.Error(), "Stream closed") {
		t.Fatalf("read error missing control response failure detail: %v", readErr)
	}
}

func TestBuildInitializeRequestCarriesBaseSystemPromptForNXSOnly(t *testing.T) {
	options := Options{}.WithBaseSystemPrompt(" front desk ")
	if got := newSessionCore(options).buildInitializeRequest().BaseSystemPrompt; got != "front desk" {
		t.Fatalf("nxs baseSystemPrompt = %q", got)
	}
	if got := newSessionCore(options.WithSystemPrompt("full")).buildInitializeRequest().BaseSystemPrompt; got != "" {
		t.Fatalf("full system prompt must win over base, got %q", got)
	}
	options.Runtime.Kind = RuntimeClaude
	if got := newSessionCore(options).buildInitializeRequest().BaseSystemPrompt; got != "" {
		t.Fatalf("claude runtime must not receive baseSystemPrompt, got %q", got)
	}
}

func TestBuildInitializeRequestAdvertisesNXSProtocolCapabilities(t *testing.T) {
	nxsRequest := newSessionCore(Options{}).buildInitializeRequest()
	if !reflect.DeepEqual(nxsRequest.ProtocolCapabilities, []string{
		hookResponseAckProtocolCapability,
		subagentControlProtocolCapability,
		messageExecutionPolicyProtocolCapability,
		runningInputProtocolCapability,
		runtimeConfigProtocolCapability,
		autoReviewProtocolCapability,
		baseSystemPromptProtocolCapability,
		sessionDirProtocolCapability,
		requiredSandboxProtocolCapability,
		sandboxFileToolsProtocolCapability,
		sandboxSearchToolsProtocolCapability,
		sandboxMediaFilesProtocolCapability,
		sandboxMediaNetworkProtocolCapability,
		sandboxMCPNetworkProtocolCapability,
		sandboxMCPHelpersProtocolCapability, sandboxMCPStdioProtocolCapability,
		sandboxNotebookFilesProtocolCapability,
		sandboxSkillFilesProtocolCapability,
		sandboxContextFilesProtocolCapability,
		sandboxProjectFilesProtocolCapability,
		sandboxManagedPolicyProtocolCapability,
		sandboxSettingsFilesProtocolCapability,
		sandboxSettingsWritesProtocolCapability,
		sandboxResourcesProtocolCapability,
	}) {
		t.Fatalf("nxs protocol capabilities = %#v", nxsRequest.ProtocolCapabilities)
	}

	claudeRequest := newSessionCore(Options{Runtime: RuntimeOptions{Kind: RuntimeClaude}}).buildInitializeRequest()
	if len(claudeRequest.ProtocolCapabilities) != 0 {
		t.Fatalf("claude protocol capabilities = %#v, want none", claudeRequest.ProtocolCapabilities)
	}
}

func TestBuildInitializeRequestIncludesRuntimeConfigAndSupports(t *testing.T) {
	window := 200000
	enabled := true
	opts := NewOptions().WithRuntime(RuntimeNXS).WithCLIPath("nxs").WithRuntimeConfig(&RuntimeConfig{
		ModelMetadata: &RuntimeModelMetadataConfig{
			ContextWindow:  &window,
			SupportsVision: &enabled,
		},
	})
	core := newSessionCore(opts)
	request := core.buildInitializeRequest()
	if request.RuntimeConfig == nil || request.RuntimeConfig.Version != 1 {
		t.Fatalf("runtime_config = %#v, want version=1", request.RuntimeConfig)
	}
	if request.RuntimeConfig.ModelMetadata == nil || *request.RuntimeConfig.ModelMetadata.ContextWindow != 200000 {
		t.Fatalf("model_metadata = %#v", request.RuntimeConfig.ModelMetadata)
	}
	if core.supports(CapabilityRuntimeConfig) {
		t.Fatal("CapabilityRuntimeConfig should be false before initialize ack")
	}
	core.lifecycle.setInitializeResponse(initializeSnapshot{
		ProtocolCapabilities: []string{runtimeConfigProtocolCapability},
	})
	if !core.supports(CapabilityRuntimeConfig) {
		t.Fatal("CapabilityRuntimeConfig should be true after initialize ack")
	}
}

func TestPermissionErrorCodeFlowsThroughNXSAndClaudeMessages(t *testing.T) {
	handler := func(context.Context, permission.Request) (permission.Decision, error) {
		return permission.DenyWithErrorCode(
			"等待用户确认超时",
			permission.ErrorCodeRequestTimeout,
			true,
		), nil
	}
	request := map[string]any{
		"tool_name":   "AskUserQuestion",
		"tool_use_id": "tool-question",
	}

	nxsCore := newSessionCore(Options{
		Runtime:   RuntimeOptions{Kind: RuntimeNXS},
		Callbacks: CallbackOptions{PermissionHandler: handler},
	})
	nxsResponse := nxsCore.resolvePermissionRequest(context.Background(), request)
	if nxsResponse["errorCode"] != string(permission.ErrorCodeRequestTimeout) {
		t.Fatalf("nxs response = %#v, want structured errorCode", nxsResponse)
	}

	claudeCore := newSessionCore(Options{
		Runtime:   RuntimeOptions{Kind: RuntimeClaude},
		Callbacks: CallbackOptions{PermissionHandler: handler},
	})
	claudeResponse := claudeCore.resolvePermissionRequest(context.Background(), request)
	if _, exists := claudeResponse["errorCode"]; exists {
		t.Fatalf("Claude response = %#v, want no unsupported extension field", claudeResponse)
	}
	message, err := protocol.DecodeMessage(map[string]any{
		"type": "user",
		"message": map[string]any{
			"role": "user",
			"content": []any{map[string]any{
				"type":        "tool_result",
				"tool_use_id": "tool-question",
				"content":     "等待用户确认超时",
				"is_error":    true,
			}},
		},
	})
	if err != nil {
		t.Fatalf("DecodeMessage() error = %v", err)
	}
	message = claudeCore.attachPermissionErrorCodes(message)
	toolResult, ok := protocol.AsToolResultBlock(message.User.Message.Content[0])
	if !ok || toolResult.ErrorCode != string(permission.ErrorCodeRequestTimeout) {
		t.Fatalf("Claude tool result = %#v, want bridged error_code", toolResult)
	}
	if toolResult.RawPayload()["error_code"] != string(permission.ErrorCodeRequestTimeout) {
		t.Fatalf("Claude raw tool result = %#v, want bridged error_code", toolResult.RawPayload())
	}
	rawEnvelope := message.Raw["message"].(map[string]any)
	rawContent := rawEnvelope["content"].([]any)
	rawToolResult := rawContent[0].(map[string]any)
	if rawToolResult["error_code"] != string(permission.ErrorCodeRequestTimeout) {
		t.Fatalf("ReceivedMessage.Raw = %#v, want bridged error_code", message.Raw)
	}
}

func TestBuildInitializeRequestCarriesSelectedSkills(t *testing.T) {
	request := newSessionCore(
		NewOptions().
			WithSkills("imagegen", "ima-skill").
			WithDisabledSkills("workspace-review"),
	).buildInitializeRequest()
	if request.Skills == nil {
		t.Fatal("selected Skill filter should be present in initialize request")
	}
	if len(*request.Skills) != 2 || (*request.Skills)[0] != "imagegen" || (*request.Skills)[1] != "ima-skill" {
		t.Fatalf("initialize skills = %#v, want selected names", request.Skills)
	}
	if len(request.DisabledSkills) != 1 || request.DisabledSkills[0] != "workspace-review" {
		t.Fatalf("initialize disabled skills = %#v, want explicit disabled name", request.DisabledSkills)
	}
}

func TestBuildInitializeRequestSendsEmptySkillFilterWhenDisabled(t *testing.T) {
	request := newSessionCore(NewOptions().WithoutSkills()).buildInitializeRequest()
	if request.Skills == nil {
		t.Fatal("disabled Skill filter should be present as an empty list")
	}
	if len(*request.Skills) != 0 {
		t.Fatalf("initialize skills = %#v, want empty list", request.Skills)
	}
}

func TestBuildInitializeRequestOmitsSkillFilterForAll(t *testing.T) {
	request := newSessionCore(NewOptions().WithAllSkills()).buildInitializeRequest()
	if request.Skills != nil {
		t.Fatalf("initialize skills = %#v, want omitted for all", request.Skills)
	}
}

func TestBuildInitializeRequestCarriesPromptPartsOnlyToNXS(t *testing.T) {
	nxsRequest := newSessionCore(Options{
		System: SystemOptions{
			AppendStatic:  "stable Room rules",
			AppendDynamic: "dynamic Agent context",
		},
	}).buildInitializeRequest()
	if nxsRequest.AppendSystemPromptStatic != "stable Room rules" || nxsRequest.AppendSystemPromptDynamic != "dynamic Agent context" {
		t.Fatalf("nxs prompt parts = %#v, want stable/dynamic fields", nxsRequest)
	}
	if nxsRequest.AppendSystemPrompt != "stable Room rules\n\ndynamic Agent context" {
		t.Fatalf("nxs compatibility prompt = %q, want flattened prompt", nxsRequest.AppendSystemPrompt)
	}

	claudeRequest := newSessionCore(Options{
		Runtime: RuntimeOptions{Kind: RuntimeClaude},
		System:  SystemOptions{AppendStatic: "stable Room rules", AppendDynamic: "dynamic Agent context"},
	}).buildInitializeRequest()
	if claudeRequest.AppendSystemPrompt != "stable Room rules\n\ndynamic Agent context" {
		t.Fatalf("claude compatibility prompt = %q, want flattened prompt", claudeRequest.AppendSystemPrompt)
	}
	if claudeRequest.AppendSystemPromptStatic != "" || claudeRequest.AppendSystemPromptDynamic != "" {
		t.Fatalf("claude prompt parts = %#v, want no nxs-only fields", claudeRequest)
	}
}

func TestHookResponseAppliedAckInvokesCallbackExactlyOnce(t *testing.T) {
	transport := newScriptedTransport()
	core := newSessionCoreWithTransport(Options{}, transport)
	core.lifecycle.setConnected(true)
	core.lifecycle.setInitializeResponse(initializeSnapshot{
		ProtocolCapabilities: []string{hookResponseAckProtocolCapability},
	})

	applied := make(chan hook.AppliedAck, 1)
	callbackID := core.hookCallbacks.register(func(context.Context, hook.Input, string) (hook.Output, error) {
		return hook.Output{
			SystemMessage: "continue",
			OnApplied: func(ack hook.AppliedAck) {
				applied <- ack
			},
		}, nil
	})
	core.handleControlRequest(map[string]any{
		"request_id": "request-hook",
		"request": map[string]any{
			"subtype":     "hook_callback",
			"callback_id": callbackID,
			"tool_use_id": "tool-1",
			"input":       map[string]any{"hook_event_name": "PostToolUse"},
		},
	})
	receiveWrite(t, transport)

	ack := map[string]any{
		"type":            "control_ack",
		"request_id":      "request-hook",
		"request_subtype": "hook_callback",
		"stage":           "applied",
		"hook_event_name": "PostToolUse",
		"tool_use_id":     "tool-1",
		"session_id":      "session-1",
	}
	core.handleControlAck(ack)
	core.handleControlAck(ack)

	got := <-applied
	if got.RequestID != "request-hook" || got.HookEventName != hook.EventPostToolUse ||
		got.ToolUseID != "tool-1" || got.SessionID != "session-1" {
		t.Fatalf("applied ack = %#v", got)
	}
	select {
	case duplicate := <-applied:
		t.Fatalf("duplicate applied callback = %#v", duplicate)
	default:
	}
}

func TestHookResponseAppliedAckIsClearedWhenResponseWriteFails(t *testing.T) {
	transport := &failingControlTransport{writeErr: errors.New("write failed")}
	core := newSessionCoreWithTransport(Options{}, transport)
	core.lifecycle.setConnected(true)
	core.lifecycle.setInitializeResponse(initializeSnapshot{
		ProtocolCapabilities: []string{hookResponseAckProtocolCapability},
	})

	called := false
	callbackID := core.hookCallbacks.register(func(context.Context, hook.Input, string) (hook.Output, error) {
		return hook.Output{OnApplied: func(hook.AppliedAck) { called = true }}, nil
	})
	core.handleControlRequest(map[string]any{
		"request_id": "request-hook",
		"request": map[string]any{
			"subtype":     "hook_callback",
			"callback_id": callbackID,
		},
	})
	core.handleControlAck(map[string]any{
		"type":            "control_ack",
		"request_id":      "request-hook",
		"request_subtype": "hook_callback",
		"stage":           "applied",
	})

	if called {
		t.Fatal("OnApplied called after response write failure")
	}
}

func TestSessionCoreRemoveMessagesSendsControlRequest(t *testing.T) {
	transport := newScriptedTransport()
	core := newSessionCoreWithTransport(
		Options{
			Transport: transport,
			Runtime:   RuntimeOptions{InitializeTimeout: time.Second},
		},
		transport,
	)

	connectDone := make(chan error, 1)
	go func() {
		connectDone <- core.Connect(context.Background())
	}()
	assertInitializeRequest(t, receiveWrite(t, transport))
	transport.pushRead(successfulInitializeResponse(map[string]any{
		"session_id": "session-1",
	}))
	if err := receiveDone(t, connectDone); err != nil {
		t.Fatalf("Connect() error = %v", err)
	}
	defer func() {
		_ = core.Disconnect(context.Background())
	}()

	removeDone := make(chan error, 1)
	go func() {
		removeDone <- core.removeMessages(context.Background(), []string{" msg-1 ", "msg-2", "msg-1"})
	}()

	payload := receiveWrite(t, transport)
	if payload["type"] != "control_request" {
		t.Fatalf("remove_messages envelope = %#v", payload)
	}
	request, ok := payload["request"].(map[string]any)
	if !ok {
		t.Fatalf("remove_messages request = %#v", payload["request"])
	}
	if request["subtype"] != "remove_messages" {
		t.Fatalf("remove_messages subtype = %#v", request["subtype"])
	}
	if got := request["message_uuids"]; !reflect.DeepEqual(got, []any{"msg-1", "msg-2"}) {
		t.Fatalf("message_uuids = %#v, want msg-1/msg-2", got)
	}
	requestID, _ := payload["request_id"].(string)
	transport.pushRead(map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype":    "success",
			"request_id": requestID,
			"response":   map[string]any{"removed": 2},
		},
	})
	if err := receiveDone(t, removeDone); err != nil {
		t.Fatalf("removeMessages() error = %v", err)
	}
}

func TestDecodeContextUsageResponse(t *testing.T) {
	payload := map[string]any{
		"categories": []any{
			map[string]any{"name": "system", "tokens": 120, "color": "blue", "isDeferred": true},
		},
		"totalTokens":          500,
		"maxTokens":            1000,
		"rawMaxTokens":         1200,
		"percentage":           50.5,
		"model":                "model-a",
		"isAutoCompactEnabled": true,
		"memoryFiles": []any{
			map[string]any{"path": "summary.md", "type": "User", "tokens": 42},
		},
		"gridRows": []any{
			[]any{map[string]any{"categoryName": "system", "isFilled": true, "color": "blue", "tokens": 7}},
		},
		"slashCommands": map[string]any{
			"totalCommands": 4, "includedCommands": 2, "tokens": 8,
		},
		"apiUsage": map[string]any{
			"input_tokens":                10,
			"output_tokens":               11,
			"cache_creation_input_tokens": 12,
			"cache_read_input_tokens":     13,
		},
	}

	got := decodeContextUsageResponse(payload)
	if got.TotalTokens != 500 || got.MaxTokens != 1000 || got.RawMaxTokens != 1200 {
		t.Fatalf("token totals = %#v", got)
	}
	if len(got.Categories) != 1 || got.Categories[0].Name != "system" || !got.Categories[0].IsDeferred {
		t.Fatalf("categories = %#v", got.Categories)
	}
	if len(got.MemoryFiles) != 1 || got.MemoryFiles[0].Path != "summary.md" || got.MemoryFiles[0].Type != "User" {
		t.Fatalf("memory files = %#v", got.MemoryFiles)
	}
	if len(got.GridRows) != 1 || len(got.GridRows[0]) != 1 || got.GridRows[0][0].CategoryName != "system" {
		t.Fatalf("grid rows = %#v", got.GridRows)
	}
	if got.SlashCommands.TotalCommands != 4 || got.SlashCommands.IncludedCommands != 2 {
		t.Fatalf("slash commands = %#v", got.SlashCommands)
	}
	if got.APIUsage.CacheReadInputTokens != 13 {
		t.Fatalf("api usage = %#v", got.APIUsage)
	}
	if got.Raw["model"] != "model-a" {
		t.Fatalf("raw payload not preserved: %#v", got.Raw)
	}
}

func TestDecodeRewindFilesResult(t *testing.T) {
	got := decodeRewindFilesResult(map[string]any{
		"canRewind":    true,
		"filesChanged": []any{"a.go", "b.go"},
		"insertions":   3,
		"deletions":    4,
	})

	if !got.CanRewind || got.Insertions != 3 || got.Deletions != 4 {
		t.Fatalf("rewind result = %#v", got)
	}
	if len(got.FilesChanged) != 2 || got.FilesChanged[1] != "b.go" {
		t.Fatalf("files changed = %#v", got.FilesChanged)
	}
}

func TestDecodeSettingsResponse(t *testing.T) {
	got := decodeSettingsResponse(map[string]any{
		"effective": map[string]any{
			"model":             "glm-5.1",
			"permissionMode":    "acceptEdits",
			"maxThinkingTokens": 512,
		},
		"sources": []any{
			map[string]any{
				"source":   "project",
				"settings": map[string]any{"theme": "compact"},
			},
		},
		"applied": map[string]any{
			"model":  "glm-5.1",
			"effort": "medium",
		},
	})

	if got.Effective["model"] != "glm-5.1" || got.Effective["permissionMode"] != "acceptEdits" {
		t.Fatalf("effective = %#v, want decoded settings", got.Effective)
	}
	if len(got.Sources) != 1 || got.Sources[0].Source != "project" || got.Sources[0].Settings["theme"] != "compact" {
		t.Fatalf("sources = %#v, want project source", got.Sources)
	}
	if got.Applied.Model != "glm-5.1" || got.Applied.Effort == nil || *got.Applied.Effort != "medium" {
		t.Fatalf("applied = %#v, want model and effort", got.Applied)
	}
	if got.Raw["effective"] == nil {
		t.Fatalf("raw payload not preserved: %#v", got.Raw)
	}
}

func TestDecodeAutoDreamResult(t *testing.T) {
	payload := map[string]any{
		"status":            "completed",
		"reason":            "ready",
		"sessions_reviewed": 6,
		"next_check_at_ms":  int64(1_783_651_200_000),
		"summary":           "Consolidated durable memories.",
		"written_paths":     []any{"/memory/user_preferences.md"},
	}

	got := decodeAutoDreamResult(payload)
	if got.Status != AutoDreamStatusCompleted || got.Reason != "ready" {
		t.Fatalf("auto dream result = %#v, want completed/ready", got)
	}
	if got.SessionsReviewed != 6 || got.NextCheckAtMS != 1_783_651_200_000 {
		t.Fatalf("auto dream schedule fields = %#v", got)
	}
	if got.Summary != "Consolidated durable memories." || len(got.WrittenPaths) != 1 || got.WrittenPaths[0] != "/memory/user_preferences.md" || got.Raw["status"] != "completed" {
		t.Fatalf("auto dream summary/raw = %#v", got)
	}
}

func TestDecodeAndCloneInitializeSnapshot(t *testing.T) {
	snapshot := decodeInitializeSnapshot(map[string]any{
		"session_id":            "session-1",
		"protocol_capabilities": []any{"hook_response_ack_v1"},
		"commands": []any{
			map[string]any{
				"name":          "visible",
				"description":   "Run visible command",
				"argumentHint":  "<target>",
				"userInvocable": "true",
			},
			map[string]any{
				"name":          "hidden",
				"description":   "Hidden",
				"userInvocable": false,
			},
			map[string]any{
				"name": "   ",
			},
		},
		"agents": []any{
			map[string]any{"name": "reviewer", "description": "Review code", "prompt": "review", "model": "glm-5.1"},
		},
		"models": []any{
			map[string]any{"value": "glm-5.1", "displayName": "GLM 5.1", "description": "zhipu"},
		},
		"account": map[string]any{
			"email":            "dev@example.com",
			"organization":     "Nexus",
			"subscriptionType": "pro",
			"apiProvider":      "anthropic",
			"tokenSource":      "oauth",
		},
		"output_style":            "default",
		"available_output_styles": []any{"default", "concise"},
		"fast_mode_state":         "enabled",
	})

	if snapshot.SessionID != "session-1" {
		t.Fatalf("session_id = %q, want session-1", snapshot.SessionID)
	}
	if len(snapshot.ProtocolCapabilities) != 1 || snapshot.ProtocolCapabilities[0] != "hook_response_ack_v1" {
		t.Fatalf("protocol capabilities = %#v", snapshot.ProtocolCapabilities)
	}

	got := cloneInitializationResult(snapshot)
	if len(got.Commands) != 1 || got.Commands[0].Name != "visible" {
		t.Fatalf("commands = %#v, want only user-invocable command", got.Commands)
	}
	if got.Commands[0].Description != "Run visible command" ||
		got.Commands[0].ArgumentHint != "<target>" {
		t.Fatalf("command = %#v, want Claude SDK public fields", got.Commands[0])
	}
	if len(got.Agents) != 1 || got.Agents[0].Name != "reviewer" {
		t.Fatalf("agents = %#v, want reviewer", got.Agents)
	}
	if len(got.Models) != 1 || got.Models[0].ID != "glm-5.1" {
		t.Fatalf("models = %#v, want glm-5.1", got.Models)
	}
	if got.Account.Email != "dev@example.com" || got.Account.Organization != "Nexus" {
		t.Fatalf("account = %#v, want mapped account", got.Account)
	}
	if got.Account.APIProvider != "anthropic" || got.Account.TokenSource != "oauth" {
		t.Fatalf("account sources = %#v, want provider/token source", got.Account)
	}
	if got.FastModeState != "enabled" || got.OutputStyle != "default" || len(got.AvailableOutputStyles) != 2 {
		t.Fatalf("output/fast_mode = %#v", got)
	}
	if got.Raw["fast_mode_state"] != "enabled" {
		t.Fatalf("raw payload = %#v, want preserved raw", got.Raw)
	}
}

func TestAutoReviewRequiresNegotiatedCapability(t *testing.T) {
	core := newSessionCore(Options{})
	if core.supports(CapabilityAutoReview) {
		t.Fatal("unnegotiated runtime supports auto review")
	}
	core.lifecycle.setInitializeResponse(initializeSnapshot{ProtocolCapabilities: []string{autoReviewProtocolCapability}})
	if !core.supports(CapabilityAutoReview) {
		t.Fatal("negotiated capability missing")
	}
}

func TestAutoReviewPermissionRequestPreservesHumanReason(t *testing.T) {
	called := false
	core := newSessionCore(Options{Callbacks: CallbackOptions{PermissionHandler: func(_ context.Context, request permission.Request) (permission.Decision, error) {
		called = true
		if !request.RequiresHuman || request.Review == nil || request.Review.Rationale != "需要确认" || request.DecisionReason != "自动审核：需要确认" {
			t.Fatalf("request=%+v", request)
		}
		return permission.Allow(nil, nil), nil
	}}})
	result := core.resolvePermissionRequest(context.Background(), map[string]any{"tool_name": "Write", "requires_human": true, "decision_reason": "自动审核：需要确认", "review": map[string]any{"status": "needs_approval", "risk": "high", "authorization": "unknown", "rationale": "需要确认"}})
	if !called || result["behavior"] != "allow" {
		t.Fatalf("result=%v", result)
	}
}

func TestAutoReviewModeRejectsUnsupportedRuntime(t *testing.T) {
	core := newSessionCore(Options{})
	core.lifecycle.setConnected(true)
	if err := core.setPermissionMode(context.Background(), permission.ModeAuto); err == nil {
		t.Fatal("unsupported runtime accepted automatic review")
	}
}

// TestClaudeAutoModeConfirmation 验证启动和运行中切换都使用 Claude 原生确认，拒绝时不伪装成功。
func TestClaudeAutoModeConfirmation(t *testing.T) {
	for _, startup := range []bool{false, true} {
		for _, outcome := range []string{"auto", "default", "error"} {
			t.Run(fmt.Sprintf("startup=%v/%s", startup, outcome), func(t *testing.T) {
				transport := newScriptedTransport()
				mode := permission.ModeDefault
				if startup {
					mode = permission.ModeAuto
				}
				core := newSessionCoreWithTransport(Options{Transport: transport, Runtime: RuntimeOptions{Kind: RuntimeClaude, PermissionMode: mode, InitializeTimeout: time.Second}}, transport)
				defer func() { _ = core.Disconnect(context.Background()) }()
				done := make(chan error, 1)
				go func() { done <- core.Connect(context.Background()) }()
				assertInitializeRequest(t, receiveWrite(t, transport))
				transport.pushRead(successfulInitializeResponse(map[string]any{"current_permission_mode": "default"}))
				if !startup {
					if err := receiveDone(t, done); err != nil {
						t.Fatal(err)
					}
					go func() { done <- core.setPermissionMode(context.Background(), permission.ModeAuto) }()
				}
				request := receiveWrite(t, transport)
				assertControlRequest(t, request, "set_permission_mode")
				if request["request"].(map[string]any)["mode"] != "auto" {
					t.Fatalf("request=%v", request)
				}
				if outcome == "error" {
					transport.pushRead(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "error", "request_id": request["request_id"], "error": "auto mode unavailable"}})
				} else {
					transport.pushRead(successfulControlResponse(request["request_id"].(string), map[string]any{"mode": outcome}))
				}
				err := receiveDone(t, done)
				if (err == nil) != (outcome == "auto") {
					t.Fatalf("outcome=%s error=%v", outcome, err)
				}
				if !startup && outcome != "auto" && core.options.Runtime.PermissionMode != permission.ModeDefault {
					t.Fatal("failed switch changed saved mode")
				}
				if startup && outcome != "auto" && core.isConnected() {
					t.Fatal("failed startup remained connected")
				}
			})
		}
	}
}

type subagentWireTransport struct {
	failingControlTransport
	payload map[string]any
}

func (t *subagentWireTransport) WriteJSON(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if err = json.Unmarshal(data, &t.payload); err != nil {
		return err
	}
	return errors.New("stop before dispatch")
}
func TestSubagentControlWireKeepsCallerAtRequestRoot(t *testing.T) {
	transport := &subagentWireTransport{}
	core := newSessionCoreWithTransport(Options{}, transport)
	core.lifecycle.setConnected(true)
	core.lifecycle.setInitializeResponse(initializeSnapshot{ProtocolCapabilities: []string{subagentControlProtocolCapability}})
	session := &Session{core: core}
	_, err := session.Control().ControlSubagent(context.Background(), "mcp-original", "spawn", map[string]any{"prompt": "evidence"})
	if err == nil {
		t.Fatal("expected stopped transport")
	}
	request, ok := transport.payload["request"].(map[string]any)
	if !ok {
		t.Fatalf("request not sent: %#v %v", transport.payload, err)
	}
	if request["tool_use_id"] != "mcp-original" || request["operation"] != "spawn" || request["subtype"] != "subagent_control" {
		t.Fatalf("wire fields misplaced: %#v", request)
	}
	if request["input"].(map[string]any)["prompt"] != "evidence" || request["payload"] != nil {
		t.Fatalf("unexpected nesting: %#v", request)
	}
}

func TestSetNextTurnContextAttachesSystemReminderForNXS(t *testing.T) {
	transport := &capturingTransport{}
	core := newSessionCoreWithTransport(Options{}, transport)
	core.lifecycle.setConnected(true)

	err := core.setNextTurnContext(context.Background(), []InternalContextBlock{{
		Name:    "goal",
		Content: "Compare the current state against the goal and continue if needed.",
		Metadata: map[string]string{
			"goal_id": "goal-1",
		},
	}})
	if err != nil {
		t.Fatalf("setNextTurnContext() error = %v", err)
	}
	err = core.SendWithOptions(context.Background(), "Continue.", nil, "session-1", protocol.OutboundMessageOptions{
		Synthetic:      true,
		HiddenFromUser: true,
		Purpose:        "goal_continuation",
		Priority:       "internal",
	})
	if err != nil {
		t.Fatalf("SendWithOptions() error = %v", err)
	}
	if len(transport.writes) != 1 {
		t.Fatalf("writes = %d, want 1", len(transport.writes))
	}
	payload := transport.writes[0]
	if payload["hidden_from_user"] != true || payload["is_synthetic"] != true {
		t.Fatalf("payload options = %#v, want hidden synthetic", payload)
	}
	message := payload["message"].(map[string]any)
	if content := message["content"].(string); content != "Continue." {
		t.Fatalf("content = %q, want original user message", content)
	}
	reminder := payload[protocol.InternalContextPayloadKey].(string)
	for _, want := range []string{
		"<system-reminder>",
		`<internal_context source="goal">`,
		"Compare the current state against the goal",
	} {
		if !strings.Contains(reminder, want) {
			t.Fatalf("reminder missing %q:\n%s", want, reminder)
		}
	}
}

func TestSetNextTurnContextUsesClaudeUserPromptSubmitHook(t *testing.T) {
	transport := &capturingTransport{}
	core := newSessionCoreWithTransport(Options{Runtime: RuntimeOptions{Kind: RuntimeClaude}}, transport)
	core.lifecycle.setConnected(true)
	request := core.buildInitializeRequest()

	if err := core.setNextTurnContext(context.Background(), []InternalContextBlock{{Name: "goal", Content: "Claude context"}}); err != nil {
		t.Fatalf("setNextTurnContext() error = %v", err)
	}
	if err := core.Send(context.Background(), "visible", nil, "session-1"); err != nil {
		t.Fatalf("Send() error = %v", err)
	}
	payload := transport.writes[0]
	if _, exists := payload[protocol.InternalContextPayloadKey]; exists {
		t.Fatalf("payload = %#v, Claude stdin must not receive nxs-only context field", payload)
	}
	content := payload["message"].(map[string]any)["content"].(string)
	if content != "visible" {
		t.Fatalf("content = %q, want untouched user text", content)
	}

	matchers := request.Hooks[string(hook.EventUserPromptSubmit)].([]map[string]any)
	callbackIDs := matchers[len(matchers)-1]["hookCallbackIds"].([]string)
	response, _, err := core.resolveHookCallback(context.Background(), map[string]any{
		"callback_id": callbackIDs[0],
		"input":       map[string]any{"hook_event_name": string(hook.EventUserPromptSubmit)},
	})
	if err != nil {
		t.Fatalf("resolveHookCallback() error = %v", err)
	}
	specific := response["hookSpecificOutput"].(map[string]any)
	additionalContext := specific["additionalContext"].(string)
	if !strings.Contains(additionalContext, "Claude context") || strings.Contains(additionalContext, "<system-reminder>") {
		t.Fatalf("additionalContext = %q, want raw CC hook context", additionalContext)
	}
}

func TestNextTurnContextBindsOnlyToNextMessage(t *testing.T) {
	transport := &capturingTransport{}
	core := newSessionCoreWithTransport(Options{}, transport)
	core.lifecycle.setConnected(true)

	if err := core.setNextTurnContext(context.Background(), []InternalContextBlock{{Name: "goal", Content: "bound context"}}); err != nil {
		t.Fatalf("setNextTurnContext() error = %v", err)
	}
	if err := core.Send(context.Background(), "first", nil, "session-1"); err != nil {
		t.Fatalf("first Send() error = %v", err)
	}
	if err := core.Send(context.Background(), "second", nil, "session-1"); err != nil {
		t.Fatalf("second Send() error = %v", err)
	}
	if len(transport.writes) != 2 {
		t.Fatalf("writes = %d, want 2", len(transport.writes))
	}
	firstContext := transport.writes[0][protocol.InternalContextPayloadKey].(string)
	if !strings.Contains(firstContext, "bound context") {
		t.Fatalf("first context = %q, want attached context", firstContext)
	}
	if _, exists := transport.writes[1][protocol.InternalContextPayloadKey]; exists {
		t.Fatalf("second payload = %#v, want no duplicate binding", transport.writes[1])
	}
}

func TestNextTurnContextPrependsStructuredContentBlock(t *testing.T) {
	transport := &capturingTransport{}
	core := newSessionCoreWithTransport(Options{}, transport)
	core.lifecycle.setConnected(true)

	if err := core.setNextTurnContext(context.Background(), []InternalContextBlock{{Name: "goal", Content: "structured context"}}); err != nil {
		t.Fatalf("setNextTurnContext() error = %v", err)
	}
	message := protocol.NewUserBlocksMessage(protocol.NewTextContent("visible content"))
	if err := core.SendMessage(context.Background(), message, "session-1"); err != nil {
		t.Fatalf("SendMessage() error = %v", err)
	}
	content := transport.writes[0]["message"].(map[string]any)["content"].([]any)
	if len(content) != 1 {
		t.Fatalf("len(content) = %d, want original block only", len(content))
	}
	if content[0].(map[string]any)["text"] != "visible content" {
		t.Fatalf("content = %#v, want original content", content)
	}
	if reminder := transport.writes[0][protocol.InternalContextPayloadKey].(string); !strings.Contains(reminder, "structured context") {
		t.Fatalf("reminder = %q, want structured context", reminder)
	}
}

func TestClearNextTurnContextKeepsAtomicUserInputUntouched(t *testing.T) {
	transport := &capturingTransport{}
	core := newSessionCoreWithTransport(Options{}, transport)
	core.lifecycle.setConnected(true)

	if err := core.setNextTurnContext(context.Background(), []InternalContextBlock{{
		Name:    "goal",
		Content: "must not reach the command",
	}}); err != nil {
		t.Fatalf("setNextTurnContext() error = %v", err)
	}
	if err := core.clearNextTurnContext(context.Background()); err != nil {
		t.Fatalf("clearNextTurnContext() error = %v", err)
	}
	if err := core.Send(context.Background(), "/model sonnet", nil, "session-1"); err != nil {
		t.Fatalf("Send() error = %v", err)
	}

	content := transport.writes[0]["message"].(map[string]any)["content"].(string)
	if content != "/model sonnet" {
		t.Fatalf("atomic command content = %q, want unchanged slash input", content)
	}
}

func TestSessionControlSetEffortSendsControlRequestAndUpdatesOptions(t *testing.T) {
	transport := newScriptedTransport()
	session := &Session{
		core: newSessionCoreWithTransport(
			Options{
				Transport: transport,
				Runtime:   RuntimeOptions{InitializeTimeout: time.Second, Effort: EffortLevelLow},
			},
			transport,
		),
	}

	connectDone := make(chan error, 1)
	go func() {
		connectDone <- session.core.Connect(context.Background())
	}()
	assertInitializeRequest(t, receiveWrite(t, transport))
	transport.pushRead(successfulInitializeResponse(map[string]any{"session_id": "session-1"}))
	if err := receiveDone(t, connectDone); err != nil {
		t.Fatalf("Connect() error = %v", err)
	}
	defer func() {
		_ = session.Close(context.Background())
	}()

	// 1. 设置具体强度（带大小写与空白）：规范化后下发并写回 options。
	setDone := make(chan error, 1)
	go func() {
		setDone <- session.Control().SetEffort(context.Background(), EffortLevel(" XHigh "))
	}()
	written := receiveWrite(t, transport)
	request := written["request"].(map[string]any)
	if request["subtype"] != "set_effort" || request["effort"] != "xhigh" {
		t.Fatalf("set_effort payload = %#v, want subtype=set_effort effort=xhigh", request)
	}
	transport.pushRead(successfulControlResponse(written["request_id"].(string), map[string]any{"effort": "xhigh"}))
	if err := receiveDone(t, setDone); err != nil {
		t.Fatalf("SetEffort(XHigh) error = %v", err)
	}
	if got := session.core.optionsSnapshot().Runtime.Effort; got != EffortLevelXHigh {
		t.Fatalf("options.Runtime.Effort = %q, want %q", got, EffortLevelXHigh)
	}

	// 2. 空串恢复默认：wire 必须显式包含 "effort": ""，且 options 同步清空。
	resetDone := make(chan error, 1)
	go func() {
		resetDone <- session.Control().SetEffort(context.Background(), "")
	}()
	written = receiveWrite(t, transport)
	request = written["request"].(map[string]any)
	effortVal, hasEffort := request["effort"]
	if request["subtype"] != "set_effort" || !hasEffort || effortVal != "" {
		t.Fatalf("reset set_effort payload = %#v, want explicit empty effort", request)
	}
	transport.pushRead(successfulControlResponse(written["request_id"].(string), map[string]any{"effort": nil}))
	if err := receiveDone(t, resetDone); err != nil {
		t.Fatalf("SetEffort(\"\") error = %v", err)
	}
	if got := session.core.optionsSnapshot().Runtime.Effort; got != "" {
		t.Fatalf("options.Runtime.Effort = %q, want empty", got)
	}

	// 3. 非法取值在发送前被本地拒绝，不触达 runtime，也不改写 options。
	session.core.updateOptions(func(o *Options) { o.Runtime.Effort = EffortLevelMedium })
	if err := session.Control().SetEffort(context.Background(), EffortLevel("extreme")); err == nil || !strings.Contains(err.Error(), "unsupported effort level") {
		t.Fatalf("SetEffort(extreme) error = %v, want unsupported effort level", err)
	}
	select {
	case unexpected := <-transport.writes:
		t.Fatalf("invalid SetEffort should not write control request: %#v", unexpected)
	default:
	}
	if got := session.core.optionsSnapshot().Runtime.Effort; got != EffortLevelMedium {
		t.Fatalf("options.Runtime.Effort mutated on invalid input: %q", got)
	}

	// 4. 运行时不支持 set_effort 时返回错误，不吞错且不改写 options。
	errDone := make(chan error, 1)
	go func() {
		errDone <- session.Control().SetEffort(context.Background(), EffortLevelMax)
	}()
	written = receiveWrite(t, transport)
	transport.pushRead(map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype":    "error",
			"request_id": written["request_id"].(string),
			"error":      "unsupported control request subtype: set_effort",
		},
	})
	err := receiveDone(t, errDone)
	if err == nil || !strings.Contains(err.Error(), "unsupported control request subtype: set_effort") {
		t.Fatalf("SetEffort unsupported error = %v, want runtime error propagated", err)
	}
	if got := session.core.optionsSnapshot().Runtime.Effort; got != EffortLevelMedium {
		t.Fatalf("options.Runtime.Effort mutated on runtime error: %q, want %q", got, EffortLevelMedium)
	}
}

func TestSessionControlSetEffortRequiresConnection(t *testing.T) {
	session := &Session{core: newSessionCore(Options{})}
	if err := session.Control().SetEffort(context.Background(), EffortLevelHigh); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("SetEffort() error = %v, want ErrNotConnected", err)
	}
}

type capturingTransport struct {
	writes []map[string]any
}

func (t *capturingTransport) Start(context.Context) error { return nil }

func (t *capturingTransport) ReadJSON() (map[string]any, error) {
	return nil, errors.New("not implemented")
}

func (t *capturingTransport) WriteJSON(payload any) error {
	if message, ok := payload.(map[string]any); ok {
		t.writes = append(t.writes, message)
		return nil
	}
	return errors.New("payload is not a map")
}

func (t *capturingTransport) EndInput() error  { return nil }
func (t *capturingTransport) Interrupt() error { return nil }
func (t *capturingTransport) Wait() error      { return nil }
func (t *capturingTransport) Close() error     { return nil }
