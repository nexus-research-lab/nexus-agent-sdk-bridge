package mcp

import "context"

// ServerConfig 表示 SDK 可接入的 MCP server 配置。
type ServerConfig interface {
	serverConfig()
}

// StdioServerConfig 表示 stdio MCP server。
type StdioServerConfig struct {
	Command string
	Args    []string
	Env     map[string]string
}

func (StdioServerConfig) serverConfig() {}

// OAuthConfig 表示 HTTP/SSE MCP server 的 OAuth 元数据。
type OAuthConfig struct {
	ClientID              string
	CallbackPort          int
	AuthServerMetadataURL string
	XAA                   *bool
}

// SSEServerConfig 表示 SSE MCP server。
type SSEServerConfig struct {
	URL           string
	Headers       map[string]string
	HeadersHelper string
	OAuth         *OAuthConfig
}

func (SSEServerConfig) serverConfig() {}

// HTTPServerConfig 表示 HTTP MCP server。
type HTTPServerConfig struct {
	URL           string
	Headers       map[string]string
	HeadersHelper string
	OAuth         *OAuthConfig
}

func (HTTPServerConfig) serverConfig() {}

// SDKServerConfig 表示进程内 SDK MCP server。
type SDKServerConfig struct {
	Name     string
	Instance SDKMCPServer
}

func (SDKServerConfig) serverConfig() {}

// SDKMCPServer 表示由 SDK 进程托管的 MCP server。
type SDKMCPServer interface {
	HandleMessage(context.Context, map[string]any) (map[string]any, error)
}

// ToolStatusAnnotations 表示 MCP status 中的工具注解。
type ToolStatusAnnotations struct {
	ReadOnlyHint    bool `json:"readOnlyHint,omitempty"`
	DestructiveHint bool `json:"destructiveHint,omitempty"`
	IdempotentHint  bool `json:"idempotentHint,omitempty"`
	OpenWorldHint   bool `json:"openWorldHint,omitempty"`
	ReadOnly        bool `json:"readOnly,omitempty"`
	Destructive     bool `json:"destructive,omitempty"`
	OpenWorld       bool `json:"openWorld,omitempty"`
}

// ToolInfo 表示 MCP status 中的工具信息。
type ToolInfo struct {
	Name        string                 `json:"name,omitempty"`
	Description string                 `json:"description,omitempty"`
	InputSchema map[string]any         `json:"inputSchema,omitempty"`
	Meta        map[string]any         `json:"_meta,omitempty"`
	Annotations *ToolStatusAnnotations `json:"annotations,omitempty"`
}

// ServerInfo 表示 MCP 服务器信息。
type ServerInfo struct {
	Name    string `json:"name,omitempty"`
	Version string `json:"version,omitempty"`
}

// ServerStatus 表示 MCP 连接状态。
type ServerStatus struct {
	Name       string         `json:"name,omitempty"`
	Status     string         `json:"status,omitempty"`
	ServerInfo *ServerInfo    `json:"serverInfo,omitempty"`
	Error      string         `json:"error,omitempty"`
	Config     map[string]any `json:"config,omitempty"`
	Scope      string         `json:"scope,omitempty"`
	Tools      []ToolInfo     `json:"tools,omitempty"`
	Raw        map[string]any `json:"raw,omitempty"`
}

// StatusResponse 表示 MCP 状态响应。
type StatusResponse struct {
	MCPServers []ServerStatus `json:"mcpServers,omitempty"`
	Raw        map[string]any `json:"raw,omitempty"`
}

// SetServersResult 表示动态替换 MCP 服务的结果。
type SetServersResult struct {
	Added   []string          `json:"added,omitempty"`
	Removed []string          `json:"removed,omitempty"`
	Errors  map[string]string `json:"errors,omitempty"`
	Raw     map[string]any    `json:"raw,omitempty"`
}
