package hook

import (
	"reflect"
	"testing"
)

func TestOutputToMapDoesNotSerializeOnApplied(t *testing.T) {
	output := Output{
		SystemMessage: "continue",
		OnApplied:     func(AppliedAck) {},
	}
	if got, want := output.ToMap(), map[string]any{"systemMessage": "continue"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Output.ToMap() = %#v, want %#v", got, want)
	}
}

func TestNewInputIsolatesCallerMapAndProjectsFields(t *testing.T) {
	raw := map[string]any{
		"hook_event_name": "PreToolUse",
		"session_id":      "sess-1",
		"tool_name":       "Bash",
		"tool_input": map[string]any{
			"command": "echo hi",
		},
		"requested_schema": map[string]any{
			"type": "object",
		},
		"content": map[string]any{
			"approved": true,
		},
		"globs": []string{"*.go"},
	}

	got := NewInput(raw)
	// 修改原始 map 不应影响已解码的 Input。
	raw["tool_input"].(map[string]any)["command"] = "mutated"
	raw["requested_schema"].(map[string]any)["type"] = "mutated"
	raw["content"].(map[string]any)["approved"] = false

	if got.EventName != EventPreToolUse || got.SessionID != "sess-1" || got.ToolName != "Bash" {
		t.Fatalf("unexpected header fields: %#v", got)
	}
	if toolInput, ok := got.ToolInput.(map[string]any); !ok || toolInput["command"] != "echo hi" {
		t.Fatalf("ToolInput = %#v, want isolated echo hi", got.ToolInput)
	}
	if got.RequestedSchema["type"] != "object" {
		t.Fatalf("RequestedSchema = %#v, want object", got.RequestedSchema)
	}
	if got.Content["approved"] != true {
		t.Fatalf("Content = %#v, want approved=true", got.Content)
	}
	if !reflect.DeepEqual(got.Globs, []string{"*.go"}) {
		t.Fatalf("Globs = %#v, want [*.go]", got.Globs)
	}
}
