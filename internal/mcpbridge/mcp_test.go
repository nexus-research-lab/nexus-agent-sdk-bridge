package mcpbridge

import (
	"context"
	"strings"
	"testing"
)

func TestHandleMessageReturnsJSONRPCErrorForNilToolHandler(t *testing.T) {
	server := NewSimpleServer("test", "", []Tool{{Name: "broken"}})

	response, err := server.HandleMessage(context.Background(), map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "broken",
			"arguments": map[string]any{},
		},
	})
	if err != nil {
		t.Fatalf("HandleMessage() error = %v", err)
	}
	payload := response["error"].(map[string]any)
	if payload["code"] != -32603 {
		t.Fatalf("error code = %#v, want -32603", payload["code"])
	}
	if !strings.Contains(payload["message"].(string), "handler is nil") {
		t.Fatalf("error message = %#v, want nil handler message", payload["message"])
	}
}

func TestJSONSchemaForHandlesRecursiveStructsWithoutStackOverflow(t *testing.T) {
	type Node struct {
		Name     string  `json:"name"`
		Next     *Node   `json:"next,omitempty"`
		Children []*Node `json:"children,omitempty"`
	}
	schema, err := JSONSchemaFor[Node]()
	if err != nil {
		t.Fatalf("JSONSchemaFor[Node]() error = %v", err)
	}
	props := schema["properties"].(map[string]any)
	nextSchema := props["next"].(map[string]any)
	if nextSchema["type"] != "object" {
		t.Fatalf("recursive field schema = %#v, want object", nextSchema)
	}
	childrenSchema := props["children"].(map[string]any)
	if childrenSchema["type"] != "array" {
		t.Fatalf("recursive slice schema = %#v, want array", childrenSchema)
	}
}

func TestHandleMessageNormalizesNilContentToEmptySlice(t *testing.T) {
	server := NewSimpleServer("test", "", []Tool{{
		Name: "empty",
		Handler: func(context.Context, map[string]any) (ToolResult, error) {
			return ToolResult{StructuredContent: map[string]any{"ok": true}}, nil
		},
	}})

	response, err := server.HandleMessage(context.Background(), map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "empty",
			"arguments": map[string]any{},
		},
	})
	if err != nil {
		t.Fatalf("HandleMessage() error = %v", err)
	}
	result := response["result"].(map[string]any)
	content, ok := result["content"].([]map[string]any)
	if !ok || content == nil || len(content) != 0 {
		t.Fatalf("content = %#v, want non-nil empty []map[string]any", result["content"])
	}
}

func TestDecodeStatusResponse(t *testing.T) {
	got := DecodeStatusResponse(map[string]any{
		"mcpServers": []any{
			map[string]any{
				"name":   "github",
				"status": "connected",
				"serverInfo": map[string]any{
					"name":    "github-mcp",
					"version": "1.0.0",
				},
				"tools": []any{
					map[string]any{
						"name":        "search",
						"description": "Search repositories",
						"inputSchema": map[string]any{"type": "object"},
						"annotations": map[string]any{"readOnly": true, "openWorldHint": true},
					},
				},
			},
		},
	})

	if len(got.MCPServers) != 1 {
		t.Fatalf("servers = %#v", got.MCPServers)
	}
	server := got.MCPServers[0]
	if server.Name != "github" || server.ServerInfo == nil || server.ServerInfo.Version != "1.0.0" {
		t.Fatalf("server = %#v", server)
	}
	if len(server.Tools) != 1 || server.Tools[0].Name != "search" {
		t.Fatalf("tools = %#v", server.Tools)
	}
	if server.Tools[0].Annotations == nil || !server.Tools[0].Annotations.ReadOnlyHint {
		t.Fatalf("annotations = %#v", server.Tools[0].Annotations)
	}
}

func TestDecodeSetServersResult(t *testing.T) {
	got := DecodeSetServersResult(map[string]any{
		"added":   []any{"a"},
		"removed": []any{"b"},
		"errors":  map[string]any{"c": "failed", "d": ""},
	})

	if len(got.Added) != 1 || got.Added[0] != "a" {
		t.Fatalf("added = %#v", got.Added)
	}
	if len(got.Removed) != 1 || got.Removed[0] != "b" {
		t.Fatalf("removed = %#v", got.Removed)
	}
	if len(got.Errors) != 1 || got.Errors["c"] != "failed" {
		t.Fatalf("errors = %#v", got.Errors)
	}
}
