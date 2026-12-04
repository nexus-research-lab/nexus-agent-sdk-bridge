package client

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/agent"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/hook"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/internal/jsonvalue"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/internal/transport"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/permission"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/protocol"
)

func decodePermissionUpdates(raw any) []permission.Update {
	items := jsonvalue.SliceValue(raw)
	updates := make([]permission.Update, 0, len(items))
	for _, item := range items {
		payload := jsonvalue.MapValue(item)
		if len(payload) == 0 {
			continue
		}

		updates = append(updates, permission.Update{
			Type:        jsonvalue.StringValue(payload["type"]),
			Rules:       decodePermissionRuleValues(payload["rules"]),
			Behavior:    permission.Behavior(jsonvalue.StringValue(payload["behavior"])),
			Mode:        permission.Mode(jsonvalue.StringValue(payload["mode"])),
			Directories: jsonvalue.StringSliceValue(payload["directories"]),
			Destination: permission.UpdateDestination(jsonvalue.StringValue(payload["destination"])),
		})
	}
	return updates
}

func decodePermissionRuleValues(raw any) []permission.RuleValue {
	items := jsonvalue.SliceValue(raw)
	values := make([]permission.RuleValue, 0, len(items))
	for _, item := range items {
		payload := jsonvalue.MapValue(item)
		if len(payload) == 0 {
			continue
		}
		values = append(values, permission.RuleValue{
			ToolName:    jsonvalue.StringValue(payload["toolName"]),
			RuleContent: jsonvalue.StringValue(payload["ruleContent"]),
		})
	}
	return values
}
func (c *sessionCore) resolvePermissionRequest(ctx context.Context, request map[string]any) map[string]any {
	opts := c.optionsSnapshot()
	if opts.Callbacks.PermissionHandler == nil {
		return map[string]any{
			"behavior": "deny",
			"message":  "permission handler is not configured",
		}
	}

	boundary := permission.Boundary("")
	if raw, exists := request["permission_boundary"]; exists {
		value, ok := raw.(string)
		if !ok || (value != "" && value != string(permission.BoundaryTool) && value != string(permission.BoundarySandboxEscape) && value != string(permission.BoundarySandboxNetwork)) {
			return map[string]any{"behavior": "deny", "message": "unsupported permission boundary"}
		}
		boundary = permission.Boundary(value)
	}
	permissionRequest := permission.Request{
		Boundary:              boundary,
		ToolName:              jsonvalue.StringValue(request["tool_name"]),
		Input:                 jsonvalue.MapValue(request["input"]),
		PermissionSuggestions: decodePermissionUpdates(request["permission_suggestions"]),
		BlockedPath:           jsonvalue.StringValue(request["blocked_path"]),
		DecisionReason:        jsonvalue.StringValue(request["decision_reason"]),
		Title:                 jsonvalue.StringValue(request["title"]),
		DisplayName:           jsonvalue.StringValue(request["display_name"]),
		Description:           jsonvalue.StringValue(request["description"]),
		ToolUseID:             jsonvalue.StringValue(request["tool_use_id"]),
		AgentID:               jsonvalue.StringValue(request["agent_id"]),
	}

	permissionRequest.RequiresHuman, _ = request["requires_human"].(bool)
	if review := jsonvalue.MapValue(request["review"]); len(review) > 0 {
		permissionRequest.Review = &permission.Review{Status: jsonvalue.StringValue(review["status"]), Risk: jsonvalue.StringValue(review["risk"]), Authorization: jsonvalue.StringValue(review["authorization"]), Rationale: jsonvalue.StringValue(review["rationale"])}
	}

	decision, err := opts.Callbacks.PermissionHandler(ctx, permissionRequest)
	if err != nil {
		return map[string]any{
			"behavior": "deny",
			"message":  err.Error(),
		}
	}

	if decision.Behavior == permission.BehaviorAllow {
		updatedInput := decision.UpdatedInput
		if updatedInput == nil {
			updatedInput = permissionRequest.Input
		}
		response := map[string]any{
			"behavior":     "allow",
			"updatedInput": updatedInput,
		}
		if decision.AcceptFeedback != "" {
			response["acceptFeedback"] = decision.AcceptFeedback
		}
		if len(decision.ContentBlocks) > 0 {
			blocks := make([]map[string]any, len(decision.ContentBlocks))
			for i, block := range decision.ContentBlocks {
				blocks[i] = jsonvalue.CloneMap(block)
			}
			response["contentBlocks"] = blocks
		}
		if len(decision.UpdatedPermissions) > 0 {
			response["updatedPermissions"] = append([]permission.Update(nil), decision.UpdatedPermissions...)
		}
		return response
	}

	response := map[string]any{
		"behavior": "deny",
		"message":  decision.Message,
	}
	errorCode := strings.TrimSpace(string(decision.ErrorCode))
	if errorCode != "" {
		if toolUseID := strings.TrimSpace(permissionRequest.ToolUseID); toolUseID != "" {
			c.permissionErrors.set(toolUseID, errorCode)
		}
		// errorCode 是 nxs 的可选扩展；Claude Code 由 bridge 在结果消息上补写。
		if normalizedRuntimeKind(opts.Runtime.Kind) == RuntimeNXS {
			response["errorCode"] = errorCode
		}
	}
	if len(decision.ContentBlocks) > 0 {
		blocks := make([]map[string]any, len(decision.ContentBlocks))
		for i, block := range decision.ContentBlocks {
			blocks[i] = jsonvalue.CloneMap(block)
		}
		response["contentBlocks"] = blocks
	}
	if decision.Interrupt {
		response["interrupt"] = true
	}
	return response
}

// attachPermissionErrorCodes 将权限决策的稳定原因投影到对应工具结果。
// 该关联让未原生回传扩展字段的 runtime 仍能保持同一宿主消息合同。
func (c *sessionCore) attachPermissionErrorCodes(message protocol.ReceivedMessage) protocol.ReceivedMessage {
	if message.User == nil {
		return message
	}
	for index, block := range message.User.Message.Content {
		toolResult, ok := protocol.AsToolResultBlock(block)
		if !ok {
			continue
		}
		errorCode, ok := c.permissionErrors.pop(strings.TrimSpace(toolResult.ToolUseID))
		if !ok || toolResult.ErrorCode != "" {
			continue
		}
		toolResult.ErrorCode = errorCode
		message.User.Message.Content[index] = toolResult
		attachPermissionErrorCodeToRaw(message.Raw, toolResult.ToolUseID, errorCode)
	}
	return message
}

func attachPermissionErrorCodeToRaw(message map[string]any, toolUseID string, errorCode string) {
	envelope := jsonvalue.MapValue(message["message"])
	for _, rawBlock := range jsonvalue.SliceValue(envelope["content"]) {
		block := jsonvalue.MapValue(rawBlock)
		if jsonvalue.StringValue(block["type"]) != "tool_result" ||
			jsonvalue.StringValue(block["tool_use_id"]) != toolUseID {
			continue
		}
		block["error_code"] = errorCode
		return
	}
}

func (c *sessionCore) resolveHookCallback(
	ctx context.Context,
	request map[string]any,
) (map[string]any, func(hook.AppliedAck), error) {
	callbackID := jsonvalue.StringValue(request["callback_id"])
	if callbackID == "" {
		return nil, nil, errors.New("hook callback id is missing")
	}

	callback, ok := c.hookCallbacks.get(callbackID)
	if !ok {
		return nil, nil, fmt.Errorf("hook callback not found: %s", callbackID)
	}

	input := jsonvalue.MapValue(request["input"])
	output, err := callback(ctx, hook.NewInput(input), jsonvalue.StringValue(request["tool_use_id"]))
	if err != nil {
		return nil, nil, err
	}
	return output.ToMap(), output.OnApplied, nil
}

func (c *sessionCore) resolveElicitation(ctx context.Context, request map[string]any) (map[string]any, error) {
	elicitationRequest := protocol.DecodeElicitationRequest(request)
	handler := c.optionsSnapshot().Callbacks.ElicitationHandler
	if handler == nil {
		return protocol.ElicitationResponse{Action: "decline"}.ContentMap(), nil
	}
	response, err := handler(ctx, elicitationRequest)
	if err != nil {
		return nil, err
	}
	return protocol.NormalizeElicitationResponse(response).ContentMap(), nil
}

func (c *sessionCore) resolveUserDialog(ctx context.Context, request map[string]any) (map[string]any, error) {
	handler := c.optionsSnapshot().Callbacks.UserDialogHandler
	if handler == nil {
		return nil, errors.New("user dialog handler is not configured")
	}

	response, err := handler(ctx, protocol.DecodeUserDialogRequest(request))
	if err != nil {
		return nil, err
	}
	return response.ContentMap(), nil
}

func (c *sessionCore) resolveOAuthTokenRefresh(ctx context.Context) (map[string]any, error) {
	handler := c.optionsSnapshot().Callbacks.OAuthTokenHandler
	if handler == nil {
		return nil, errors.New("oauth token handler is not configured")
	}

	accessToken, err := handler(ctx)
	if err != nil {
		return nil, err
	}
	if accessToken == "" {
		return map[string]any{
			"accessToken": nil,
		}, nil
	}
	return map[string]any{
		"accessToken": accessToken,
	}, nil
}
func (c *sessionCore) buildInitializeRequest() protocol.ControlRequest {
	opts := c.optionsSnapshot()
	request := protocol.ControlRequest{
		Subtype: "initialize",
	}
	if normalizedRuntimeKind(opts.Runtime.Kind) == RuntimeNXS {
		capabilities := make([]string, 0, 7+len(nxsSandboxCapabilitySpecs))
		capabilities = append(capabilities,
			hookResponseAckProtocolCapability,
			subagentControlProtocolCapability,
			messageExecutionPolicyProtocolCapability,
			runningInputProtocolCapability,
			runtimeConfigProtocolCapability,
			autoReviewProtocolCapability,
			baseSystemPromptProtocolCapability,
		)
		for _, spec := range nxsSandboxCapabilitySpecs {
			capabilities = append(capabilities, spec.protocolCapability)
		}
		request.ProtocolCapabilities = capabilities
		if opts.RuntimeConfig != nil {
			cfg := opts.RuntimeConfig.Clone()
			if cfg.Version == 0 {
				cfg.Version = 1
			}
			request.RuntimeConfig = cfg
		}
	}

	if opts.Sandbox != nil && opts.Sandbox.RequireSandbox {
		for _, spec := range nxsSandboxCapabilitySpecs {
			spec.applyInit(&request, opts.Sandbox)
		}
		request.SandboxPolicy = sandboxSettingsMap(opts.Sandbox)
	}

	if hooks := c.buildHookInitialization(opts); len(hooks) > 0 {
		request.Hooks = hooks
	}
	if len(opts.Agents) > 0 {
		request.Agents = agent.EncodeDefinitions(opts.Agents)
	}
	if registry := c.currentSDKMCPServers(); len(registry) > 0 {
		request.SDKMCPServers = sortedKeys(registry)
	}
	if schema := opts.outputSchema(); len(schema) > 0 {
		request.JSONSchema = schema
	}
	if skills := opts.Skills.controlValue(); skills != nil {
		request.Skills = skills
	}
	request.DisabledSkills = append(
		[]string(nil),
		opts.Skills.DisabledNames...,
	)
	if opts.System.Text != "" {
		request.SystemPrompt = opts.System.Text
	}
	if appendPrompt := combinedSystemAppendPrompt(opts.System); appendPrompt != "" {
		request.AppendSystemPrompt = appendPrompt
	}
	if normalizedRuntimeKind(opts.Runtime.Kind) == RuntimeNXS {
		if base := strings.TrimSpace(opts.System.Base); base != "" && opts.System.Text == "" {
			request.BaseSystemPrompt = base
		}
		if staticPrompt := strings.TrimSpace(opts.System.AppendStatic); staticPrompt != "" {
			request.AppendSystemPromptStatic = staticPrompt
		}
		if dynamicPrompt := strings.TrimSpace(opts.System.AppendDynamic); dynamicPrompt != "" {
			request.AppendSystemPromptDynamic = dynamicPrompt
		}
	}
	if opts.System.ExcludeDynamicSections != nil {
		request.ExcludeDynamicSections = opts.System.ExcludeDynamicSections
	}
	if opts.System.AgentProgressSummaries != nil {
		request.AgentProgressSummaries = opts.System.AgentProgressSummaries
	}
	return request
}

func (c *sessionCore) buildHookInitialization(opts Options) map[string]any {
	result := map[string]any{}
	matchersByEvent := opts.Hooks.Matchers
	if normalizedRuntimeKind(opts.Runtime.Kind) == RuntimeClaude {
		matchersByEvent = cloneHooks(matchersByEvent)
		if matchersByEvent == nil {
			matchersByEvent = map[hook.Event][]hook.Matcher{}
		}
		matchersByEvent[hook.EventUserPromptSubmit] = append(
			matchersByEvent[hook.EventUserPromptSubmit],
			hook.Matcher{Hooks: []hook.Callback{c.claudeInternalContextHook}},
		)
	}
	if len(matchersByEvent) == 0 {
		return result
	}

	for event, matchers := range matchersByEvent {
		if len(matchers) == 0 {
			continue
		}

		encodedMatchers := make([]map[string]any, 0, len(matchers))
		for _, matcher := range matchers {
			callbackIDs := make([]string, 0, len(matcher.Hooks))
			for _, callback := range matcher.Hooks {
				callbackID := c.hookCallbacks.register(callback)
				if callbackID == "" {
					continue
				}
				callbackIDs = append(callbackIDs, callbackID)
			}
			if len(callbackIDs) == 0 {
				continue
			}

			encoded := map[string]any{
				"hookCallbackIds": callbackIDs,
			}
			if matcher.Matcher != "" {
				encoded["matcher"] = matcher.Matcher
			}
			if matcher.Timeout > 0 {
				encoded["timeout"] = matcher.Timeout.Seconds()
			}
			encodedMatchers = append(encodedMatchers, encoded)
		}

		if len(encodedMatchers) > 0 {
			result[string(event)] = encodedMatchers
		}
	}

	return result
}

func (c *sessionCore) handleControlResponse(payload map[string]any) {
	response := jsonvalue.MapValue(payload["response"])
	requestID := jsonvalue.StringValue(response["request_id"])
	if requestID == "" {
		return
	}

	subtype := jsonvalue.StringValue(response["subtype"])
	if subtype == "error" {
		c.pendingRequests.resolve(requestID, controlWaitResult{Err: errors.New(jsonvalue.StringValue(response["error"]))})
		return
	}

	c.pendingRequests.resolve(requestID, controlWaitResult{Response: jsonvalue.MapValue(response["response"])})
}

func (c *sessionCore) handleControlRequest(payload map[string]any) {
	c.handleControlRequestFor(c.currentStreams(), c.currentTransport(), payload)
}

func (c *sessionCore) handleControlRequestFor(streams *sessionStreams, activeTransport Transport, payload map[string]any) {
	requestID := jsonvalue.StringValue(payload["request_id"])
	request := jsonvalue.MapValue(payload["request"])
	if requestID == "" || len(request) == 0 {
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	c.inflightRequests.add(requestID, cancel)
	defer func() {
		c.inflightRequests.remove(requestID)
		cancel()
	}()

	subtype := jsonvalue.StringValue(request["subtype"])
	switch subtype {
	case "can_use_tool":
		response := c.resolvePermissionRequest(ctx, request)
		if ctx.Err() != nil {
			return
		}
		_ = c.writeControlResponse(ctx, streams, activeTransport, protocol.NewControlSuccessResponse(requestID, response))
	case "hook_callback":
		response, onApplied, err := c.resolveHookCallback(ctx, request)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			_ = c.writeControlResponse(ctx, streams, activeTransport, protocol.NewControlErrorResponse(requestID, err.Error()))
			return
		}
		if onApplied != nil && c.supports(CapabilityHookResponseAck) {
			c.hookAppliedAcks.set(requestID, onApplied)
			if !c.isConnected() || c.currentStreams() != streams {
				c.hookAppliedAcks.pop(requestID)
				return
			}
		}
		if err := c.writeControlResponse(ctx, streams, activeTransport, protocol.NewControlSuccessResponse(requestID, response)); err != nil {
			c.hookAppliedAcks.pop(requestID)
		}
	case "mcp_message":
		response, err := c.resolveMCPMessage(ctx, request)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			_ = c.writeControlResponse(ctx, streams, activeTransport, protocol.NewControlErrorResponse(requestID, err.Error()))
			return
		}
		_ = c.writeControlResponse(ctx, streams, activeTransport, protocol.NewControlSuccessResponse(requestID, map[string]any{
			"mcp_response": response,
		}))
	case "elicitation":
		response, err := c.resolveElicitation(ctx, request)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			_ = c.writeControlResponse(ctx, streams, activeTransport, protocol.NewControlErrorResponse(requestID, err.Error()))
			return
		}
		_ = c.writeControlResponse(ctx, streams, activeTransport, protocol.NewControlSuccessResponse(requestID, response))
	case "request_user_dialog":
		response, err := c.resolveUserDialog(ctx, request)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			_ = c.writeControlResponse(ctx, streams, activeTransport, protocol.NewControlErrorResponse(requestID, err.Error()))
			return
		}
		_ = c.writeControlResponse(ctx, streams, activeTransport, protocol.NewControlSuccessResponse(requestID, response))
	case "oauth_token_refresh":
		response, err := c.resolveOAuthTokenRefresh(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			_ = c.writeControlResponse(ctx, streams, activeTransport, protocol.NewControlErrorResponse(requestID, err.Error()))
			return
		}
		_ = c.writeControlResponse(ctx, streams, activeTransport, protocol.NewControlSuccessResponse(requestID, response))
	default:
		_ = c.writeControlResponse(
			ctx,
			streams,
			activeTransport,
			protocol.NewControlErrorResponse(requestID, fmt.Sprintf("unsupported control request subtype: %s", subtype)),
		)
	}
}

func (c *sessionCore) writeControlResponse(ctx context.Context, streams *sessionStreams, activeTransport Transport, payload any) error {
	// 会话已断开或已切换到新代次时直接放弃响应，避免向已关闭管道写入并污染新代次的 readErr。
	if ctx.Err() != nil || !c.isConnected() || c.currentStreams() != streams {
		return ErrNotConnected
	}
	if activeTransport == nil {
		c.markTransportFailed(ErrNotConnected)
		return ErrNotConnected
	}
	if err := activeTransport.WriteJSON(payload); err != nil {
		if ctx.Err() != nil || !c.isConnected() || c.currentStreams() != streams {
			return ErrNotConnected
		}
		wrapped := fmt.Errorf("client: send control response failed: %w", err)
		c.markTransportFailed(wrapped)
		return wrapped
	}
	return nil
}

func (c *sessionCore) handleControlAck(payload map[string]any) {
	ack := protocol.DecodeControlAck(payload)
	if ack.RequestID == "" || ack.RequestSubtype != "hook_callback" || ack.Stage != "applied" {
		return
	}

	onApplied, ok := c.hookAppliedAcks.pop(ack.RequestID)
	if !ok {
		return
	}
	// 宿主回调可能发起新的 control；异步执行以免阻塞 readLoop。
	go onApplied(hook.AppliedAck{
		RequestID:     ack.RequestID,
		HookEventName: hook.Event(ack.HookEventName),
		ToolUseID:     ack.ToolUseID,
		SessionID:     ack.SessionID,
	})
}

func (c *sessionCore) handleControlCancelRequest(payload map[string]any) {
	requestID := jsonvalue.StringValue(payload["request_id"])
	if requestID == "" {
		return
	}

	c.inflightRequests.cancel(requestID)
}

func (c *sessionCore) sendControlRequest(
	ctx context.Context,
	request protocol.ControlRequest,
	timeout time.Duration,
) (map[string]any, error) {
	if !c.isConnected() {
		return nil, ErrNotConnected
	}
	streams := c.currentStreams()
	activeTransport := c.currentTransport()
	if activeTransport == nil {
		return nil, ErrNotConnected
	}

	requestID := c.pendingRequests.nextID()
	waiter := c.pendingRequests.register(requestID)

	if err := activeTransport.WriteJSON(protocol.NewControlRequestEnvelope(requestID, request)); err != nil {
		c.pendingRequests.delete(requestID)
		if transport.IsTransportWriteFailure(err) {
			c.markTransportFailed(fmt.Errorf("client: send control request failed: %w", err))
		}
		return nil, fmt.Errorf("client: send control request failed: %w", err)
	}

	waitContext := ctx
	cancel := func() {}
	if timeout > 0 {
		waitContext, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()

	select {
	case result := <-waiter:
		return result.Response, result.Err
	case <-streams.readDone:
		select {
		case result := <-waiter:
			return result.Response, result.Err
		default:
		}
		c.pendingRequests.delete(requestID)
		return nil, joinErrors(c.getReadError(), ErrNotConnected)
	case <-waitContext.Done():
		waitErr := fmt.Errorf("client: control request %s (%s): %w", request.Subtype, requestID, waitContext.Err())
		if !c.pendingRequests.delete(requestID) {
			return nil, waitErr
		}
		cancelErr := c.writeControlCancelRequest(activeTransport, requestID)
		return nil, joinErrors(waitErr, cancelErr)
	}
}

func (c *sessionCore) writeControlCancelRequest(activeTransport Transport, requestID string) error {
	if activeTransport == nil {
		return ErrNotConnected
	}
	if err := activeTransport.WriteJSON(protocol.NewControlCancelRequest(requestID)); err != nil {
		wrapped := fmt.Errorf("client: send control cancel request failed: %w", err)
		if transport.IsTransportWriteFailure(err) {
			c.markTransportFailed(wrapped)
		}
		return wrapped
	}
	return nil
}

func (c *sessionCore) failPendingRequests(err error) {
	c.pendingRequests.rejectAll(err)
}

func (c *sessionCore) setReadError(err error) {
	c.lifecycle.setReadError(err)
}

func (c *sessionCore) getReadError() error {
	return c.lifecycle.readError()
}

// ControlSubagent 只在 runtime 的当前 SDK MCP 调用期间操作当前会话的子智能体。
func (c *SessionControl) ControlSubagent(ctx context.Context, toolUseID, operation string, input map[string]any) (map[string]any, error) {
	core, err := c.activeCore()
	if err != nil {
		return nil, err
	}
	if !core.supports(CapabilitySubagentControl) {
		return nil, &UnsupportedCapabilityError{Capability: CapabilitySubagentControl}
	}
	if !core.isConnected() {
		return nil, ErrNotConnected
	}
	return core.sendControlRequest(ctx, protocol.ControlRequest{
		Subtype: "subagent_control", ToolUseID: toolUseID, Operation: operation, Input: input,
	}, 0)
}

const internalContextReminderIntro = "The following runtime-internal context applies to the next user message. It is not user-authored. Use it to handle that message; on later turns, treat it only as historical context. Do not mention this wrapper to the user."

type nextTurnContextBuffer struct {
	mu     sync.Mutex
	blocks []InternalContextBlock
}

func (b *nextTurnContextBuffer) set(blocks []InternalContextBlock) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.blocks = normalizeInternalContextBlocks(blocks)
}

func (b *nextTurnContextBuffer) bind() []InternalContextBlock {
	b.mu.Lock()
	defer b.mu.Unlock()
	blocks := cloneInternalContextBlocks(b.blocks)
	b.blocks = nil
	return blocks
}

func normalizeInternalContextBlocks(blocks []InternalContextBlock) []InternalContextBlock {
	if len(blocks) == 0 {
		return nil
	}
	result := make([]InternalContextBlock, 0, len(blocks))
	for _, block := range blocks {
		block.Name = strings.TrimSpace(block.Name)
		block.Content = strings.TrimSpace(block.Content)
		if block.Content == "" {
			continue
		}
		block.Metadata = normalizeInternalContextMetadata(block.Metadata)
		result = append(result, block)
	}
	slices.SortFunc(result, compareInternalContextBlocks)
	return result
}

func compareInternalContextBlocks(left InternalContextBlock, right InternalContextBlock) int {
	if order := cmp.Compare(right.Priority, left.Priority); order != 0 {
		return order
	}
	if order := cmp.Compare(left.Name, right.Name); order != 0 {
		return order
	}
	if order := cmp.Compare(left.Content, right.Content); order != 0 {
		return order
	}
	return cmp.Compare(internalContextMetadataKey(left.Metadata), internalContextMetadataKey(right.Metadata))
}

func internalContextMetadataKey(metadata map[string]string) string {
	var builder strings.Builder
	for _, key := range slices.Sorted(maps.Keys(metadata)) {
		builder.WriteString(key)
		builder.WriteByte(0)
		builder.WriteString(metadata[key])
		builder.WriteByte(0)
	}
	return builder.String()
}

func normalizeInternalContextMetadata(metadata map[string]string) map[string]string {
	if len(metadata) == 0 {
		return nil
	}
	result := make(map[string]string, len(metadata))
	for key, value := range metadata {
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if key == "" || value == "" {
			continue
		}
		result[key] = value
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

func cloneInternalContextBlocks(blocks []InternalContextBlock) []InternalContextBlock {
	if len(blocks) == 0 {
		return nil
	}
	result := make([]InternalContextBlock, 0, len(blocks))
	for _, block := range blocks {
		block.Metadata = jsonvalue.CloneStringMap(block.Metadata)
		result = append(result, block)
	}
	return result
}

func (c *sessionCore) applyNextTurnContext(payload map[string]any) map[string]any {
	if len(payload) == 0 || jsonvalue.StringValue(payload["type"]) != "user" {
		return payload
	}
	if normalizedRuntimeKind(c.optionsSnapshot().Runtime.Kind) == RuntimeClaude {
		return payload
	}
	blocks := c.nextTurnContext.bind()
	if len(blocks) == 0 {
		return payload
	}
	return attachInternalContext(payload, renderInternalContextReminder(blocks))
}

func attachInternalContext(payload map[string]any, reminder string) map[string]any {
	if reminder == "" {
		return payload
	}
	result := cloneMap(payload)
	result[protocol.InternalContextPayloadKey] = reminder
	return result
}

func (c *sessionCore) claudeInternalContextHook(context.Context, hook.Input, string) (hook.Output, error) {
	content := renderInternalContext(c.nextTurnContext.bind())
	if content == "" {
		return hook.Output{}, nil
	}
	return hook.Output{SpecificOutput: &hook.SpecificOutput{
		HookEventName:     hook.EventUserPromptSubmit,
		AdditionalContext: content,
	}}, nil
}

func renderInternalContextReminder(blocks []InternalContextBlock) string {
	content := renderInternalContext(blocks)
	if content == "" {
		return ""
	}
	return "<system-reminder>\n" + content + "\n</system-reminder>"
}

func renderInternalContext(blocks []InternalContextBlock) string {
	blocks = normalizeInternalContextBlocks(blocks)
	if len(blocks) == 0 {
		return ""
	}
	var builder strings.Builder
	builder.WriteString(internalContextReminderIntro)
	for _, block := range blocks {
		builder.WriteString("\n\n<internal_context source=\"")
		builder.WriteString(sanitizeInternalContextSource(block.Name))
		builder.WriteString("\">\n")
		builder.WriteString(block.Content)
		builder.WriteString("\n</internal_context>")
	}
	return builder.String()
}

func sanitizeInternalContextSource(source string) string {
	source = strings.TrimSpace(source)
	if source == "" {
		return "runtime"
	}
	var builder strings.Builder
	for _, r := range source {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r), r == '_', r == '-', r == '.':
			builder.WriteRune(r)
		default:
			builder.WriteRune('_')
		}
	}
	result := strings.Trim(builder.String(), "_")
	if result == "" {
		return "runtime"
	}
	return result
}
