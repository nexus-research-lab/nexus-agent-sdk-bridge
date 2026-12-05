package client

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/internal/jsonvalue"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/internal/mcpbridge"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/internal/transport"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/mcp"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/permission"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/protocol"
)

const defaultInterruptControlTimeout = 5 * time.Second

// callControl 使用会话默认初始化超时发送控制请求，连接状态检查统一在 sendControlRequest 内完成。
func (c *sessionCore) callControl(ctx context.Context, request protocol.ControlRequest) (map[string]any, error) {
	return c.sendControlRequest(ctx, request, c.optionsSnapshot().Runtime.InitializeTimeout)
}

func (c *sessionCore) callControlVoid(ctx context.Context, request protocol.ControlRequest) error {
	_, err := c.callControl(ctx, request)
	return err
}

func (c *sessionCore) interrupt(ctx context.Context) error {
	return c.interruptWithReason(ctx, "")
}

func (c *sessionCore) interruptWithReason(ctx context.Context, reason string) error {
	if !c.isConnected() {
		return ErrNotConnected
	}
	activeTransport := c.currentTransport()
	if activeTransport == nil {
		return ErrNotConnected
	}
	reason = strings.TrimSpace(reason)
	if reason != "" {
		return c.sendInterruptControlRequest(ctx, reason)
	}
	if err := activeTransport.Interrupt(); err != nil {
		if !errors.Is(err, transport.ErrInterruptUnsupported) {
			return err
		}
		return c.sendInterruptControlRequest(ctx, "")
	}
	return nil
}

func (c *sessionCore) sendInterruptControlRequest(ctx context.Context, reason string) error {
	_, err := c.sendControlRequest(
		ctx,
		protocol.ControlRequest{Subtype: "interrupt", Reason: strings.TrimSpace(reason)},
		interruptControlTimeout(c.optionsSnapshot().Runtime.InitializeTimeout),
	)
	return err
}

func interruptControlTimeout(timeout time.Duration) time.Duration {
	if timeout <= 0 || timeout > defaultInterruptControlTimeout {
		return defaultInterruptControlTimeout
	}
	return timeout
}

// SetPermissionMode 修改权限模式。
func (c *SessionControl) SetPermissionMode(ctx context.Context, mode permission.Mode) error {
	core, err := c.activeCore()
	if err != nil {
		return err
	}
	return core.setPermissionMode(ctx, mode)
}

func (c *sessionCore) setPermissionMode(ctx context.Context, mode permission.Mode) error {
	if !c.isConnected() {
		return ErrNotConnected
	}
	opts := c.optionsSnapshot()
	normalizedMode := normalizePermissionMode(mode)
	if normalizedMode == permission.ModeAuto && !c.supports(CapabilityAutoReview) {
		return fmt.Errorf("当前运行时未提供自动审核能力，请升级运行时或选择请求批准")
	}
	if normalizedMode == permission.ModeBypassPermissions {
		if claudeNativeSandboxRequired(opts) || claudeRestrictedRequired(opts) || !opts.allowsDangerouslySkipPermissions() {
			return ErrBypassPermissionsNotAllowed
		}
	}

	response, err := c.sendControlRequest(ctx, protocol.ControlRequest{
		Subtype: "set_permission_mode",
		Mode:    normalizedMode,
	}, opts.Runtime.InitializeTimeout)
	if err != nil {
		return err
	}
	// Claude 启动参数可能被设置或模型限制降级，必须收到明确确认才算启用。
	if normalizedMode == permission.ModeAuto && normalizedRuntimeKind(opts.Runtime.Kind) == RuntimeClaude && jsonvalue.StringValue(response["mode"]) != "auto" {
		return errors.New("Claude 未确认启用自动审核，请检查运行时版本、模型和组织设置，或选择请求批准")
	}
	c.updateOptions(func(o *Options) {
		o.Runtime.PermissionMode = normalizedMode
		if normalizedMode == permission.ModeBypassPermissions {
			o.Runtime.AllowDangerouslySkipPermissions = true
		}
	})
	return nil
}

func normalizePermissionMode(mode permission.Mode) permission.Mode {
	if mode == "" {
		return permission.ModeDefault
	}
	return mode
}

// SetModel 修改当前模型。
func (c *SessionControl) SetModel(ctx context.Context, model string) error {
	core, err := c.activeCore()
	if err != nil {
		return err
	}
	return core.setModel(ctx, model)
}

func (c *sessionCore) setModel(ctx context.Context, model string) error {
	if err := c.callControlVoid(ctx, protocol.ControlRequest{Subtype: "set_model", Model: model}); err != nil {
		return err
	}
	c.updateOptions(func(o *Options) { o.Model = model })
	return nil
}

// SetMaxThinkingTokens 修改最大思考 token。
func (c *SessionControl) SetMaxThinkingTokens(ctx context.Context, maxThinkingTokens int) error {
	core, err := c.activeCore()
	if err != nil {
		return err
	}
	return core.setMaxThinkingTokens(ctx, maxThinkingTokens)
}

func (c *sessionCore) setMaxThinkingTokens(ctx context.Context, maxThinkingTokens int) error {
	err := c.callControlVoid(ctx, protocol.ControlRequest{
		Subtype:           "set_max_thinking_tokens",
		MaxThinkingTokens: pointerTo(maxThinkingTokens),
	})
	if err == nil {
		c.updateOptions(func(o *Options) { o.Runtime.MaxThinkingTokens = maxThinkingTokens })
	}
	return err
}

// SetEffort 修改会话级推理强度；空串回到模型默认值。
func (c *SessionControl) SetEffort(ctx context.Context, effort EffortLevel) error {
	core, err := c.activeCore()
	if err != nil {
		return err
	}
	if !core.isConnected() {
		return ErrNotConnected
	}
	level, err := ParseEffortLevel(string(effort))
	if err != nil {
		return err
	}
	value := string(level)
	if err := core.callControlVoid(ctx, protocol.ControlRequest{Subtype: "set_effort", Effort: &value}); err != nil {
		return err
	}
	core.updateOptions(func(o *Options) { o.Runtime.Effort = level })
	return nil
}

// UpdateEnvironment 热更新 nxs 的运行环境，并让后续轮次立即使用新配置。
func (c *SessionControl) UpdateEnvironment(ctx context.Context, env map[string]string) error {
	core, err := c.activeCore()
	if err != nil {
		return err
	}
	return core.updateEnvironment(ctx, env)
}

func (c *sessionCore) updateEnvironment(ctx context.Context, environment map[string]string) error {
	if !c.isConnected() {
		return ErrNotConnected
	}
	if !c.supports(CapabilityUpdateEnvironment) {
		return ErrUnsupportedCapability
	}
	if len(environment) == 0 {
		return nil
	}
	if err := c.callControlVoid(ctx, protocol.ControlRequest{
		Subtype:   "update_environment_variables",
		Variables: cloneMapOrNil(environment),
	}); err != nil {
		return err
	}
	c.updateOptions(func(o *Options) {
		nextEnv := cloneMapOrNil(o.Env)
		if nextEnv == nil {
			nextEnv = map[string]string{}
		}
		for key, value := range environment {
			if value == "" {
				delete(nextEnv, key)
				continue
			}
			nextEnv[key] = value
		}
		o.Env = nextEnv
	})
	return nil
}

// ContextUsage 获取当前上下文使用量。
func (c *SessionControl) ContextUsage(ctx context.Context) (ContextUsageResponse, error) {
	core, err := c.activeCore()
	if err != nil {
		return ContextUsageResponse{}, err
	}
	response, err := core.callControl(ctx, protocol.ControlRequest{Subtype: "get_context_usage"})
	if err != nil {
		return ContextUsageResponse{}, err
	}
	return decodeContextUsageResponse(response), nil
}

// RewindFiles 回滚指定用户消息造成的文件变更。
func (c *SessionControl) RewindFiles(ctx context.Context, userMessageID string, dryRun bool) (RewindFilesResult, error) {
	core, err := c.activeCore()
	if err != nil {
		return RewindFilesResult{}, err
	}
	response, err := core.callControl(ctx, protocol.ControlRequest{
		Subtype:       "rewind_files",
		UserMessageID: userMessageID,
		DryRun:        pointerTo(dryRun),
	})
	if err != nil {
		return RewindFilesResult{}, err
	}
	return decodeRewindFilesResult(response), nil
}

// RemoveMessages 删除当前会话中的指定消息 UUID，并同步 runtime transcript。
func (c *SessionControl) RemoveMessages(ctx context.Context, uuids []string) error {
	core, err := c.activeCore()
	if err != nil {
		return err
	}
	return core.removeMessages(ctx, uuids)
}

func (c *sessionCore) removeMessages(ctx context.Context, uuids []string) error {
	if !c.isConnected() {
		return ErrNotConnected
	}
	normalizedUUIDs := dedupTrimmedStrings(uuids, false)
	if len(normalizedUUIDs) == 0 {
		return errors.New("client: message uuid is required")
	}
	return c.callControlVoid(ctx, protocol.ControlRequest{Subtype: "remove_messages", MessageUUIDs: normalizedUUIDs})
}

// StopTask 停止指定后台任务。
func (c *SessionControl) StopTask(ctx context.Context, taskID string) error {
	core, err := c.activeCore()
	if err != nil {
		return err
	}
	if !core.supports(CapabilityStopTask) {
		return &UnsupportedCapabilityError{Capability: CapabilityStopTask}
	}
	if !core.isConnected() {
		return ErrNotConnected
	}
	if taskID = strings.TrimSpace(taskID); taskID == "" {
		return errors.New("client: task id is required")
	}
	return core.callControlVoid(ctx, protocol.ControlRequest{Subtype: "stop_task", TaskID: taskID})
}

// SendTaskMessage 向后台 subagent task 排队一条后续消息。
func (c *SessionControl) SendTaskMessage(ctx context.Context, taskID string, message string, summary string) error {
	_, err := c.SendTaskMessageWithState(ctx, taskID, message, summary)
	return err
}

// SendTaskMessageWithState 读取同一投递回执中的可选运行代次；旧 runtime 返回零值。
func (c *SessionControl) SendTaskMessageWithState(ctx context.Context, taskID, message, summary string) (protocol.TaskRunState, error) {
	core, err := c.activeCore()
	if err != nil {
		return protocol.TaskRunState{}, err
	}
	if !core.supports(CapabilitySendTaskMessage) {
		return protocol.TaskRunState{}, &UnsupportedCapabilityError{Capability: CapabilitySendTaskMessage}
	}
	if !core.isConnected() {
		return protocol.TaskRunState{}, ErrNotConnected
	}
	if taskID = strings.TrimSpace(taskID); taskID == "" {
		return protocol.TaskRunState{}, errors.New("client: task id is required")
	}
	if message = strings.TrimSpace(message); message == "" {
		return protocol.TaskRunState{}, errors.New("client: message is required")
	}
	response, err := core.callControl(ctx, protocol.ControlRequest{
		Subtype: "send_task_message",
		TaskID:  taskID,
		Payload: map[string]any{"message": message, "summary": strings.TrimSpace(summary)},
	})
	if err != nil {
		return protocol.TaskRunState{}, err
	}
	run := jsonvalue.MapValue(response["run"])
	return protocol.TaskRunState{Generation: jsonvalue.IntValue(run["generation"]), Status: jsonvalue.StringValue(run["status"])}, nil
}

// TryAutoDream 唤醒 nxs 的 AutoDream 检查，并等待跳过或完成结果。
func (c *SessionControl) TryAutoDream(ctx context.Context) (AutoDreamResult, error) {
	core, err := c.activeCore()
	if err != nil {
		return AutoDreamResult{}, err
	}
	if !core.supports(CapabilityAutoDream) {
		return AutoDreamResult{}, &UnsupportedCapabilityError{Capability: CapabilityAutoDream}
	}
	response, err := core.sendControlRequest(ctx, protocol.ControlRequest{Subtype: "run_auto_dream"}, 0)
	if err != nil {
		return AutoDreamResult{}, err
	}
	return decodeAutoDreamResult(response), nil
}

// ApplyFlagSettings 合并当前会话的运行时 flag settings。
func (c *SessionControl) ApplyFlagSettings(ctx context.Context, settings map[string]any) error {
	core, err := c.activeCore()
	if err != nil {
		return err
	}
	return core.callControlVoid(ctx, protocol.ControlRequest{
		Subtype:  "apply_flag_settings",
		Settings: jsonvalue.CloneMapPreserveTypedSlices(settings),
	})
}

// GetSettings 返回当前会话合并后的 runtime settings。
func (c *SessionControl) GetSettings(ctx context.Context) (SettingsResponse, error) {
	core, err := c.activeCore()
	if err != nil {
		return SettingsResponse{}, err
	}
	response, err := core.callControl(ctx, protocol.ControlRequest{Subtype: "get_settings"})
	if err != nil {
		return SettingsResponse{}, err
	}
	return decodeSettingsResponse(response), nil
}

func (c *SessionControl) connectedInitSnapshot() (*sessionCore, initializeSnapshot, error) {
	core, err := c.activeCore()
	if err != nil {
		return nil, initializeSnapshot{}, err
	}
	if !core.isConnected() {
		return nil, initializeSnapshot{}, ErrNotConnected
	}
	return core, core.lifecycle.initializeResponseValue(), nil
}

func attachSessionMetadata(raw map[string]any, core *sessionCore) map[string]any {
	if raw == nil {
		raw = map[string]any{}
	}
	opts := core.optionsSnapshot()
	raw["session_id"] = core.currentSessionID()
	raw["cwd"] = opts.CWD
	raw["model"] = opts.Model
	return raw
}

// InitializationResult 返回当前会话初始化快照。
func (c *SessionControl) InitializationResult(_ context.Context) (InitializationResult, error) {
	core, snapshot, err := c.connectedInitSnapshot()
	if err != nil {
		return InitializationResult{}, err
	}
	result := cloneInitializationResult(snapshot)
	result.Raw = attachSessionMetadata(result.Raw, core)
	return result, nil
}

// SupportedCommands 返回 runtime 初始化时声明可由普通用户消息派发的 slash command。
func (c *SessionControl) SupportedCommands(_ context.Context) ([]SlashCommand, error) {
	_, snapshot, err := c.connectedInitSnapshot()
	if err != nil {
		return nil, err
	}
	return cloneSlashCommands(snapshot.Commands), nil
}

// SupportedModels 返回当前会话可选模型。
func (c *SessionControl) SupportedModels(_ context.Context) ([]ModelInfo, error) {
	_, snapshot, err := c.connectedInitSnapshot()
	if err != nil {
		return nil, err
	}
	return cloneModelInfos(snapshot.Models), nil
}

// SupportedAgents 返回当前会话可用 agent。
func (c *SessionControl) SupportedAgents(_ context.Context) ([]AgentInfo, error) {
	_, snapshot, err := c.connectedInitSnapshot()
	if err != nil {
		return nil, err
	}
	return cloneAgentInfos(snapshot.Agents), nil
}

// AccountInfo 返回当前会话账号快照。
func (c *SessionControl) AccountInfo(_ context.Context) (AccountInfo, error) {
	_, snapshot, err := c.connectedInitSnapshot()
	if err != nil {
		return AccountInfo{}, err
	}
	return cloneAccountInfo(snapshot.Account), nil
}

// ServerInfo 返回当前会话的 runtime 初始化快照。
func (c *SessionControl) ServerInfo(_ context.Context) (map[string]any, error) {
	core, snapshot, err := c.connectedInitSnapshot()
	if err != nil {
		return nil, err
	}
	return attachSessionMetadata(jsonvalue.CloneMapOrEmpty(snapshot.Raw), core), nil
}

// SetNextTurnContext 为下一条 user 消息绑定内部上下文。
func (c *SessionControl) SetNextTurnContext(ctx context.Context, blocks []InternalContextBlock) error {
	core, err := c.activeCore()
	if err != nil {
		return err
	}
	return core.setNextTurnContext(ctx, blocks)
}

// ClearNextTurnContext 清除尚未绑定到 user 消息的下一轮内部上下文。
//
// Slash command 等原子输入在发送前调用此方法，避免上一轮在设置上下文后中断时，
// 遗留内容被拼入本轮用户文本。
func (c *SessionControl) ClearNextTurnContext(ctx context.Context) error {
	core, err := c.activeCore()
	if err != nil {
		return err
	}
	return core.clearNextTurnContext(ctx)
}

func (o Options) resolvedMCPServers() map[string]mcp.ServerConfig {
	return mcpbridge.ResolveServers(o.MCP.Servers, o.MCP.SDKServers)
}

func (o Options) sdkMCPServerRegistry() map[string]mcp.SDKMCPServer {
	return mcpbridge.SDKServerRegistry(o.MCP.Servers, o.MCP.SDKServers)
}

// Status 获取 MCP 服务器状态。
func (m *SessionMCP) Status(ctx context.Context) (mcp.StatusResponse, error) {
	core, err := m.activeCore()
	if err != nil {
		return mcp.StatusResponse{}, err
	}
	response, err := core.callControl(ctx, protocol.ControlRequest{Subtype: "mcp_status"})
	if err != nil {
		return mcp.StatusResponse{}, err
	}
	return mcpbridge.DecodeStatusResponse(response), nil
}

// SetServers 动态替换当前 SDK 管理的 MCP 服务集合。
func (m *SessionMCP) SetServers(ctx context.Context, servers map[string]mcp.ServerConfig) (mcp.SetServersResult, error) {
	core, err := m.activeCore()
	if err != nil {
		return mcp.SetServersResult{}, err
	}
	return core.setMCPServers(ctx, servers)
}

func (c *sessionCore) setMCPServers(ctx context.Context, servers map[string]mcp.ServerConfig) (mcp.SetServersResult, error) {
	if !c.isConnected() {
		return mcp.SetServersResult{}, ErrNotConnected
	}
	serializedServers, sdkServers, err := mcpbridge.SerializeServers(servers)
	if err != nil {
		return mcp.SetServersResult{}, err
	}
	response, err := c.callControl(ctx, protocol.ControlRequest{Subtype: "mcp_set_servers", Servers: serializedServers})
	if err != nil {
		return mcp.SetServersResult{}, err
	}
	c.replaceSDKMCPServers(sdkServers)
	return mcpbridge.DecodeSetServersResult(response), nil
}

// Authenticate 为指定 MCP 服务启动认证流程。
func (m *SessionMCP) Authenticate(ctx context.Context, serverName string) (map[string]any, error) {
	core, err := m.activeCore()
	if err != nil {
		return nil, err
	}
	return core.callControl(ctx, protocol.ControlRequest{Subtype: "mcp_authenticate", ServerName: serverName})
}

// ClearAuth 清除指定 MCP 服务的认证状态。
func (m *SessionMCP) ClearAuth(ctx context.Context, serverName string) (map[string]any, error) {
	core, err := m.activeCore()
	if err != nil {
		return nil, err
	}
	return core.callControl(ctx, protocol.ControlRequest{Subtype: "mcp_clear_auth", ServerName: serverName})
}

// SubmitOAuthCallbackURL 提交 MCP OAuth 回调 URL。
func (m *SessionMCP) SubmitOAuthCallbackURL(ctx context.Context, serverName string, callbackURL string) (map[string]any, error) {
	core, err := m.activeCore()
	if err != nil {
		return nil, err
	}
	return core.callControl(ctx, protocol.ControlRequest{
		Subtype:     "mcp_oauth_callback_url",
		ServerName:  serverName,
		CallbackURL: callbackURL,
	})
}

func (m *SessionMCP) connectedServerName(serverName string) (*sessionCore, string, error) {
	core, err := m.activeCore()
	if err != nil {
		return nil, "", err
	}
	if !core.isConnected() {
		return nil, "", ErrNotConnected
	}
	if serverName = strings.TrimSpace(serverName); serverName == "" {
		return nil, "", errors.New("client: mcp server name is required")
	}
	return core, serverName, nil
}

// Reconnect 重新连接指定 MCP 服务。
func (m *SessionMCP) Reconnect(ctx context.Context, serverName string) error {
	core, name, err := m.connectedServerName(serverName)
	if err != nil {
		return err
	}
	return core.callControlVoid(ctx, protocol.ControlRequest{Subtype: "mcp_reconnect", ServerName: name})
}

// SetEnabled 启用或禁用指定 MCP 服务。
func (m *SessionMCP) SetEnabled(ctx context.Context, serverName string, enabled bool) error {
	core, name, err := m.connectedServerName(serverName)
	if err != nil {
		return err
	}
	return core.callControlVoid(ctx, protocol.ControlRequest{
		Subtype:    "mcp_toggle",
		ServerName: name,
		Enabled:    pointerTo(enabled),
	})
}

// Toggle 是 SetEnabled 的语义别名。
func (m *SessionMCP) Toggle(ctx context.Context, serverName string, enabled bool) error {
	return m.SetEnabled(ctx, serverName, enabled)
}

func (c *sessionCore) resolveMCPMessage(ctx context.Context, request map[string]any) (map[string]any, error) {
	serverName := jsonvalue.StringValue(request["server_name"])
	if serverName == "" {
		return nil, errors.New("mcp server name is missing")
	}
	server, ok := c.sdkMCPServers.get(serverName)
	if !ok {
		return nil, fmt.Errorf("sdk mcp server not found: %s", serverName)
	}
	message := jsonvalue.MapValue(request["message"])
	if len(message) == 0 {
		return nil, errors.New("mcp message is missing")
	}
	return server.HandleMessage(ctx, message)
}

func (c *sessionCore) replaceSDKMCPServers(servers map[string]mcp.SDKMCPServer) {
	filtered := make(map[string]mcp.SDKMCPServer, len(servers))
	for name, server := range servers {
		if server != nil {
			filtered[name] = server
		}
	}
	c.sdkMCPServers.replace(filtered)
}
