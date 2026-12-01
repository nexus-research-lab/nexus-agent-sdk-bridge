package client

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/internal/jsonvalue"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/internal/transport"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/permission"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/protocol"
)

func (c *sessionCore) Connect(ctx context.Context) error {
	if err := c.validateSandboxRequirements(); err != nil {
		return err
	}
	lifecycle := c.lifecycle
	var activeStreams *sessionStreams
	var activeTransport Transport
	var normalizedOptions Options
	for {
		lifecycle.lockConnection()
		if lifecycle.connectedLocked() {
			lifecycle.unlockConnection()
			return nil
		}
		if err := ctx.Err(); err != nil {
			lifecycle.unlockConnection()
			return err
		}
		streams := c.streams
		if closeState := streams.closeState; closeState != nil && !transport.ChannelClosed(closeState.done) {
			lifecycle.unlockConnection()
			if err := waitForSessionClose(ctx, closeState); err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			continue
		}
		c.resetLifecycleIfNeededLocked()
		streams = c.streams

		var err error
		normalizedOptions, err = c.optionsSnapshot().normalized()
		if err != nil {
			lifecycle.unlockConnection()
			return err
		}
		c.setOptions(normalizedOptions)
		c.replaceSDKMCPServers(normalizedOptions.sdkMCPServerRegistry())

		if c.transport == nil {
			c.transport, err = c.buildTransport(normalizedOptions, streams)
			if err != nil {
				lifecycle.setConnectedLocked(false)
				lifecycle.unlockConnection()
				return err
			}
		}
		activeStreams = streams
		activeTransport = c.transport
		streams.readClaimed = true
		lifecycle.setConnectedLocked(true)
		lifecycle.unlockConnection()
		break
	}

	if handler := normalizedOptions.Callbacks.Diagnostics; handler != nil {
		if shadowed := ShadowedPermissionTools(normalizedOptions); len(shadowed) > 0 {
			handler(DiagnosticEvent{
				Component: "bridge.client",
				Event:     "permission_handler_shadowed",
				Attributes: map[string]any{
					"shadowed_tools": shadowed,
				},
			})
		}
	}

	if err := activeTransport.Start(ctx); err != nil {
		startupErr := c.runtimeStartupError(activeTransport, classifyTransportStartError(normalizedOptions, err))
		c.finishReadLoop(activeStreams)
		return startupErr
	}

	go c.readLoop(activeStreams, activeTransport)

	response, err := c.sendControlRequest(
		ctx,
		c.buildInitializeRequest(),
		normalizedOptions.Runtime.InitializeTimeout,
	)
	if err != nil {
		err = c.runtimeStartupError(activeTransport, err)
		closeErr := c.Disconnect(context.WithoutCancel(ctx))
		return joinErrors(err, closeErr)
	}

	initializeResponse := decodeInitializeSnapshot(response)
	lifecycle.setInitializeResponse(initializeResponse)
	if err := c.requireSandboxReadyForSend(); err != nil {
		closeErr := c.Disconnect(context.WithoutCancel(ctx))
		return joinErrors(fmt.Errorf("运行时未确认必需沙箱能力，已停止连接；请升级运行时: %w", err), closeErr)
	}
	if normalizedOptions.Runtime.PermissionMode == permission.ModeAuto {
		var modeErr error
		if !c.supports(CapabilityAutoReview) {
			modeErr = errors.New("当前运行时未提供自动审核能力，请升级运行时或选择请求批准")
		} else if normalizedRuntimeKind(normalizedOptions.Runtime.Kind) == RuntimeClaude {
			modeErr = c.setPermissionMode(ctx, permission.ModeAuto)
		}
		if modeErr != nil {
			closeErr := c.Disconnect(context.WithoutCancel(ctx))
			return joinErrors(modeErr, closeErr)
		}
	}
	if initializeResponse.SessionID != "" {
		lifecycle.setSessionID(initializeResponse.SessionID)
		activeStreams.signalInitialSessionReady()
	}
	if c.shouldWaitForInitialSessionReadyOnConnect() {
		if err := c.waitForInitialSessionReady(ctx, activeStreams, normalizedOptions.Runtime.InitializeTimeout); err != nil {
			err = c.runtimeStartupError(activeTransport, err)
			closeErr := c.Disconnect(context.WithoutCancel(ctx))
			return joinErrors(err, closeErr)
		}
	}
	return nil
}

func (c *sessionCore) shouldWaitForInitialSessionReadyOnConnect() bool {
	if c.hasKnownInitialSessionID() {
		return false
	}
	// Claude Code 2.x 只会在首条 user 消息后发送 system init；这里先放行首条消息。
	return normalizedRuntimeKind(c.optionsSnapshot().Runtime.Kind) != RuntimeClaude
}

func (c *sessionCore) waitForInitialSessionReady(ctx context.Context, streams *sessionStreams, timeout time.Duration) error {
	if c.hasKnownInitialSessionID() {
		return nil
	}

	waitContext := ctx
	cancel := func() {}
	if waitTimeout := initialSessionReadyTimeout(timeout); waitTimeout > 0 {
		waitContext, cancel = context.WithTimeout(ctx, waitTimeout)
	}
	defer cancel()

	select {
	case <-streams.initialSessionReady:
		return nil
	case <-streams.readDone:
		if err := c.getReadError(); err != nil {
			return err
		}
		return errors.New("client: runtime exited before initial session was ready")
	case <-waitContext.Done():
		return fmt.Errorf("client: wait for initial runtime session failed: %w", waitContext.Err())
	}
}

func (c *sessionCore) hasKnownInitialSessionID() bool {
	if c.lifecycle.sessionIDValue() != "" {
		return true
	}
	opts := c.optionsSnapshot()
	return opts.Session.ID != "" || opts.Session.ResumeID != ""
}

func initialSessionReadyTimeout(timeout time.Duration) time.Duration {
	const maxInitialSessionReadyWait = 5 * time.Second
	if timeout <= 0 || timeout > maxInitialSessionReadyWait {
		return maxInitialSessionReadyWait
	}
	return timeout
}

func (c *sessionCore) runtimeStartupError(activeTransport Transport, err error) error {
	if err == nil || activeTransport == nil {
		return err
	}
	provider, ok := activeTransport.(interface{ StderrTail() string })
	if !ok {
		return err
	}
	return withRuntimeStartupDiagnostics(err, provider.StderrTail())
}

// Wait 等待会话结束。
func (c *sessionCore) Wait() error {
	streams := c.currentStreams()
	activeTransport := c.currentTransport()
	<-streams.readDone
	if c.lifecycle.inputStreamActiveValue() && !transport.ChannelClosed(streams.inputClosed) {
		c.finishInputStreamFor(streams, activeTransport)
	}

	var result error
	if activeTransport != nil {
		result = activeTransport.Wait()
	}
	if c.getReadError() == nil {
		result = withLastErrorResult(result, c.lifecycle.lastErrorResultValue())
	}
	return abortError(classifyProcessExitError(joinErrors(c.getReadError(), result)))
}

// Disconnect 断开连接。
func (c *sessionCore) Disconnect(ctx context.Context) error {
	lifecycle := c.lifecycle
	lifecycle.lockConnection()
	streams := c.streams
	closeState := streams.closeState
	var activeTransport Transport
	var readDone <-chan struct{}
	startClose := false
	if closeState == nil {
		if !lifecycle.connectedLocked() && c.transport == nil {
			lifecycle.unlockConnection()
			return nil
		}
		lifecycle.setConnectedLocked(false)
		close(streams.readStop)
		if !streams.readClaimed {
			// 配置在 Start 前拒绝时没有读取循环；关闭仍要核对已提供 transport 的退出。
			streams.closeMessages()
			close(streams.readDone)
		}
		closeState = &sessionCloseState{done: make(chan struct{})}
		streams.closeState = closeState
		activeTransport = c.transport
		readDone = streams.readDone
		startClose = true
	}
	lifecycle.unlockConnection()

	if startClose {
		c.inflightRequests.cancelAll()
		go c.finishSessionClose(closeState, activeTransport, readDone)
	}
	if err := waitForSessionClose(ctx, closeState); err != nil {
		return err
	}
	return closeState.err
}

func waitForSessionClose(ctx context.Context, closeState *sessionCloseState) error {
	if closeState == nil {
		return nil
	}
	select {
	case <-closeState.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *sessionCore) finishSessionClose(
	closeState *sessionCloseState,
	activeTransport Transport,
	readDone <-chan struct{},
) {
	var closeErr error
	if activeTransport != nil {
		closeErr = transport.CleanupError(activeTransport.Close())
		// Close 失败后也必须等 Wait 确认退出；退出码只描述执行结果，
		// 真实清理失败和未知错误仍保留关闭栅栏。
		closeErr = joinErrors(closeErr, transport.CleanupError(activeTransport.Wait()))
	}
	<-readDone
	// 断流和解码失败由 StreamError/Wait 保留；读取循环退出后不再占用清理栅栏。
	closeState.err = closeErr
	close(closeState.done)
}

// SessionID 返回当前会话 ID。
func (c *sessionCore) SessionID() string {
	return c.lifecycle.sessionIDValue()
}

func (c *sessionCore) isConnected() bool {
	return c.lifecycle.isConnected()
}

func (c *sessionCore) resetLifecycleIfNeededLocked() {
	streams := c.streams
	if !transport.ChannelClosed(streams.readDone) {
		return
	}
	if streams.closeState != nil && !transport.ChannelClosed(streams.closeState.done) {
		return
	}
	// 分配新的 sessionStreams 代次，避免与仍在消费旧通道或旧 sync.Once 的 goroutine 产生数据竞争。
	c.streams = newSessionStreams(streams.buffer)
	c.lifecycle.resetRuntimeState("")
	c.inflightRequests.reset()
	c.hookCallbacks.reset()
	if !c.customTransport {
		c.transport = nil
	}
}

func (c *sessionCore) markDisconnected() {
	c.lifecycle.setConnected(false)
	c.hookAppliedAcks.reset()
	c.permissionErrors.reset()
}

func (c *sessionCore) markTransportFailed(err error) {
	if err != nil {
		c.setReadError(err)
	}
	c.markDisconnected()
	c.failPendingRequests(joinErrors(c.getReadError(), ErrNotConnected))
}

func (c *sessionCore) currentSessionID() string {
	opts := c.optionsSnapshot()
	return c.lifecycle.currentSessionID(defaultSessionID, opts.Session.ID, opts.Session.ResumeID)
}

func (c *sessionCore) buildTransport(options Options, streams *sessionStreams) (Transport, error) {
	// 仅在构造本次 transport 的局部副本上包装 stderr 回调，避免重连时反复嵌套包装 c.options。
	transportOptions := c.withAPIRetryStderrMessages(options, streams)
	if c.transportFactory == nil {
		if transportOptions.DirectConnect != nil {
			directConnectConfig, err := transportOptions.directConnectConfig()
			if err != nil {
				return nil, err
			}
			return transport.NewDirectConnectTransport(directConnectConfig), nil
		}
		// 仅在真正启动本地子进程前物化参数文件，保持 c.options 完整用于 Reconfigure/Fingerprint。
		processOptions := transportOptions
		processOptions.ExtraArgs = cloneStringMap(processOptions.ExtraArgs)
		if processOptions.ExtraArgs == nil {
			processOptions.ExtraArgs = map[string]string{}
		}
		if err := materializeProcessArgFiles(&processOptions); err != nil {
			return nil, err
		}
		return transport.NewProcessTransport(processOptions.processConfig()), nil
	}
	activeTransport := c.transportFactory(transportOptions)
	if activeTransport == nil {
		return nil, errors.New("client: transport factory returned nil")
	}
	return activeTransport, nil
}

func cloneMap(input map[string]any) map[string]any {
	if input == nil {
		return map[string]any{}
	}
	return jsonvalue.CloneMap(input)
}

func (c *sessionCore) ConnectWithPrompt(ctx context.Context, prompt string) error {
	if err := c.Connect(ctx); err != nil {
		return err
	}
	return c.Query(ctx, prompt)
}

// ConnectWithMessages 建立连接并在后台流式发送强类型 SDK 消息。
func (c *sessionCore) ConnectWithMessages(ctx context.Context, messages <-chan protocol.OutboundMessage) error {
	if err := c.Connect(ctx); err != nil {
		return err
	}
	c.lifecycle.setInputStreamActive(true)
	c.startMessageStream(messages)
	return nil
}

// ConnectWithRawMessages 建立连接并在后台流式发送原始 SDK 消息。
func (c *sessionCore) ConnectWithRawMessages(ctx context.Context, messages <-chan map[string]any) error {
	if err := c.Connect(ctx); err != nil {
		return err
	}
	c.lifecycle.setInputStreamActive(true)
	c.startRawMessageStream(messages)
	return nil
}

// Query 发送一条字符串 prompt。
func (c *sessionCore) Query(ctx context.Context, prompt string) error {
	return c.Send(ctx, prompt, nil, "")
}

// Send 发送一条用户消息。
func (c *sessionCore) Send(ctx context.Context, prompt string, parentToolUseID *string, sessionID string) error {
	return c.SendWithOptions(ctx, prompt, parentToolUseID, sessionID, protocol.OutboundMessageOptions{})
}

// SendWithOptions 发送一条带附加语义的用户消息。
func (c *sessionCore) SendWithOptions(ctx context.Context, prompt string, parentToolUseID *string, sessionID string, options protocol.OutboundMessageOptions) error {
	return c.sendContentWithOptions(ctx, prompt, parentToolUseID, sessionID, options)
}

// SendMessage 发送一条强类型 SDK 消息。
func (c *sessionCore) SendMessage(ctx context.Context, message protocol.OutboundMessage, sessionID string) error {
	return c.SendMessageWithOptions(ctx, message, sessionID, protocol.OutboundMessageOptions{})
}

// SendMessageWithOptions 发送一条带附加语义的强类型 SDK 消息。
func (c *sessionCore) SendMessageWithOptions(ctx context.Context, message protocol.OutboundMessage, sessionID string, options protocol.OutboundMessageOptions) error {
	if message == nil {
		return nil
	}
	if c.optionsSnapshot().Runtime.VerbatimPrompts {
		options.ClientComposed = true
	}
	return c.SendRawMessage(ctx, protocol.EncodeOutboundMessageWithOptions(message, sessionID, options), sessionID)
}

// SendRawMessage 发送一条原始 SDK 消息；它开启新一轮，下一轮内部上下文随之附上。
func (c *sessionCore) SendRawMessage(ctx context.Context, message map[string]any, sessionID string) error {
	if len(message) == 0 {
		return nil
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return abortError(err)
		}
	}
	// 先校验沙箱能力与连接状态，再消费下一轮内部上下文，防止失败发送提前丢弃上下文。
	if err := c.requireSandboxReadyForSend(); err != nil {
		return err
	}
	if !c.isConnected() || c.currentTransport() == nil {
		return ErrNotConnected
	}
	return c.writeOutbound(c.applyNextTurnContext(c.withSessionID(message, sessionID)))
}

// sendRunningInput 把输入交给正在运行的一轮；它不开启新一轮，也不消费下一轮内部上下文。
// 没有 input_consumed 回执的输入在该轮结束后即视为未消费，由宿主自行保留重投。
func (c *sessionCore) sendRunningInput(inputID string, message protocol.OutboundMessage) error {
	if !c.supports(CapabilityRunningInput) {
		return &UnsupportedCapabilityError{Capability: CapabilityRunningInput}
	}
	inputID = strings.TrimSpace(inputID)
	if inputID == "" || message == nil {
		return errors.New("client: running input requires input_id and message")
	}
	payload := c.withSessionID(protocol.EncodeOutboundMessage(message, ""), "")
	payload["input_id"] = inputID
	return c.writeOutbound(payload)
}

func (c *sessionCore) withSessionID(message map[string]any, sessionID string) map[string]any {
	payload := cloneMap(message)
	if payload["session_id"] == nil {
		payload["session_id"] = cmp.Or(sessionID, c.currentSessionID())
	}
	return payload
}

func (c *sessionCore) writeOutbound(payload map[string]any) error {
	if err := c.requireSandboxReadyForSend(); err != nil {
		return err
	}
	if !c.isConnected() {
		return ErrNotConnected
	}
	activeTransport := c.currentTransport()
	if activeTransport == nil {
		return ErrNotConnected
	}
	if err := activeTransport.WriteJSON(payload); err != nil {
		if transport.IsTransportWriteFailure(err) {
			c.markTransportFailed(fmt.Errorf("client: send sdk message failed: %w", err))
		}
		return fmt.Errorf("client: send sdk message failed: %w", err)
	}
	return nil
}

func (c *sessionCore) startMessageStream(messages <-chan protocol.OutboundMessage) {
	streams := c.currentStreams()
	activeTransport := c.currentTransport()
	go func() {
		for {
			select {
			case <-streams.readDone:
				c.finishInputStreamFor(streams, activeTransport)
				return
			case message, ok := <-messages:
				if !ok {
					c.finishInputStreamFor(streams, activeTransport)
					return
				}
				if err := c.SendMessage(context.Background(), message, ""); err != nil {
					c.setReadError(err)
					_ = c.Disconnect(context.Background())
					return
				}
			}
		}
	}()
}

func (c *sessionCore) startRawMessageStream(messages <-chan map[string]any) {
	streams := c.currentStreams()
	activeTransport := c.currentTransport()
	go func() {
		for {
			select {
			case <-streams.readDone:
				c.finishInputStreamFor(streams, activeTransport)
				return
			case message, ok := <-messages:
				if !ok {
					c.finishInputStreamFor(streams, activeTransport)
					return
				}
				if err := c.SendRawMessage(context.Background(), message, ""); err != nil {
					c.setReadError(err)
					_ = c.Disconnect(context.Background())
					return
				}
			}
		}
	}()
}

func (c *sessionCore) finishInputStream() {
	c.finishInputStreamFor(c.currentStreams(), c.currentTransport())
}

func (c *sessionCore) finishInputStreamFor(streams *sessionStreams, activeTransport Transport) {
	select {
	case <-streams.runEnded:
	case <-streams.readDone:
	}
	if activeTransport != nil {
		_ = activeTransport.EndInput()
	}
	streams.closeInputOnce(func() {
		c.lifecycle.setInputStreamActive(false)
		close(streams.inputClosed)
	})
}

func (c *sessionCore) sendContentWithOptions(ctx context.Context, content any, parentToolUseID *string, sessionID string, options protocol.OutboundMessageOptions) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return abortError(err)
		}
	}
	if !c.isConnected() {
		return ErrNotConnected
	}
	if c.optionsSnapshot().Runtime.VerbatimPrompts {
		options.ClientComposed = true
	}

	effectiveSessionID := sessionID
	if effectiveSessionID == "" {
		effectiveSessionID = c.currentSessionID()
	}

	payload := map[string]any{
		"type":               "user",
		"session_id":         effectiveSessionID,
		"parent_tool_use_id": parentToolUseID,
		"message": map[string]any{
			"role":    "user",
			"content": content,
		},
	}
	payload = protocol.ApplyOutboundMessageOptions(payload, options)

	return c.SendRawMessage(ctx, payload, effectiveSessionID)
}

func (c *sessionCore) setNextTurnContext(ctx context.Context, blocks []InternalContextBlock) error {
	if !c.isConnected() {
		return ErrNotConnected
	}
	if !c.supports(CapabilityInternalContext) {
		return &UnsupportedCapabilityError{Capability: CapabilityInternalContext}
	}
	select {
	case <-ctx.Done():
		return abortError(ctx.Err())
	default:
	}
	c.nextTurnContext.set(blocks)
	return nil
}

func (c *sessionCore) clearNextTurnContext(ctx context.Context) error {
	if !c.isConnected() {
		return ErrNotConnected
	}
	select {
	case <-ctx.Done():
		return abortError(ctx.Err())
	default:
	}
	c.nextTurnContext.set(nil)
	return nil
}

// ReceiveMessages 返回消息流。
func (c *sessionCore) ReceiveMessages(ctx context.Context) <-chan protocol.ReceivedMessage {
	return c.currentStreams().messages
}

// Messages 返回消息流。
func (c *sessionCore) Messages() <-chan protocol.ReceivedMessage {
	return c.currentStreams().messages
}

// ReceiveResponse 读取直到首个 result 的消息流。
func (c *sessionCore) ReceiveResponse(ctx context.Context) <-chan protocol.ReceivedMessage {
	response := make(chan protocol.ReceivedMessage, 16)
	streams := c.currentStreams()
	go func() {
		defer close(response)
		for {
			select {
			case <-ctx.Done():
				return
			case message, ok := <-streams.messages:
				if !ok {
					return
				}
				select {
				case response <- message:
				case <-ctx.Done():
					return
				}
				if message.Type == protocol.MessageTypeResult {
					return
				}
			}
		}
	}()
	return response
}

// CloseInput 主动关闭输入流。
func (c *sessionCore) CloseInput() error {
	activeTransport := c.currentTransport()
	if activeTransport == nil {
		return ErrNotConnected
	}
	return activeTransport.EndInput()
}

func (c *sessionCore) readLoop(streams *sessionStreams, activeTransport Transport) {
	defer c.finishReadLoop(streams)

	messagesSeen := 0
	streamDiagnostics := streamDiagnosticsTracker{}
	lastSessionID := c.lifecycle.sessionIDValue()
	for {
		payload, err := activeTransport.ReadJSON()
		if err != nil {
			if !errors.Is(err, io.EOF) {
				c.setReadError(fmt.Errorf("client: read message failed: %w", err))
			}
			c.failPendingRequests(joinErrors(c.getReadError(), ErrNotConnected))
			return
		}

		switch payloadType := jsonvalue.StringValue(payload["type"]); payloadType {
		case "control_response":
			c.handleControlResponse(payload)
		case "control_request":
			go c.handleControlRequestFor(streams, activeTransport, payload)
		case "control_cancel_request":
			c.handleControlCancelRequest(payload)
		case "control_ack":
			c.handleControlAck(payload)
		default:
			message, decodeErr := protocol.DecodeMessage(payload)
			if decodeErr != nil {
				c.setReadError(decodeErr)
				c.failPendingRequests(decodeErr)
				return
			}
			message = c.attachPermissionErrorCodes(message)
			message = normalizeAPIRetrySystemMessage(message)

			if message.SessionID != "" && message.SessionID != lastSessionID {
				c.lifecycle.setSessionID(message.SessionID)
				lastSessionID = message.SessionID
			}
			messagesSeen++
			streamStop := streamDiagnostics.observe(message, messagesSeen)
			if message.Type == protocol.MessageTypeSystem && message.Subtype == "init" {
				streams.signalInitialSessionReady()
			}
			c.trackLastErrorResult(message)
			if message.Type == protocol.MessageTypeResult {
				streams.signalFirstResult()
			}
			streams.observeRunLifecycleMessage(message, c.optionsSnapshot().Runtime.RunEndCeiling)
			c.emitStreamDiagnostic(streamStop)
			if !c.emitMessageFor(streams, message) {
				return
			}
		}
	}
}

func (c *sessionCore) finishReadLoop(streams *sessionStreams) {
	// 先取消在途回调并唤醒所有等待中的 control 请求，再关闭通道释放本代次。
	streams.stopRunEndTimer()
	c.inflightRequests.cancelAll()
	c.failPendingRequests(joinErrors(c.getReadError(), ErrNotConnected))
	// connected=false 与 readDone 关闭必须作为一个原子状态对外可见，否则新一代
	// Connect 可能在旧 readLoop 完全退出前复用 transport。
	lifecycle := c.lifecycle
	lifecycle.lockConnection()
	if c.streams == streams {
		lifecycle.setConnectedLocked(false)
	}
	c.hookAppliedAcks.reset()
	c.permissionErrors.reset()
	streams.closeMessages()
	close(streams.readDone)
	lifecycle.unlockConnection()
}

func (c *sessionCore) emitStreamDiagnostic(streamStop StreamStopDiagnostics) {
	handler := c.optionsSnapshot().Callbacks.Diagnostics
	if handler == nil {
		return
	}
	if !streamStop.Observed {
		return
	}
	handler(DiagnosticEvent{
		Component:  "bridge.stream",
		Event:      "message_stop",
		Attributes: streamStop.attributes(),
	})
}

func (c *sessionCore) sendInternalRawMessage(message map[string]any, sessionID string) error {
	if err := c.requireSandboxReadyForSend(); err != nil {
		return err
	}
	if !c.isConnected() {
		return ErrNotConnected
	}
	if len(message) == 0 {
		return nil
	}

	payload := cloneMap(message)
	if payload["session_id"] == nil {
		effectiveSessionID := sessionID
		if effectiveSessionID == "" {
			effectiveSessionID = c.currentSessionID()
		}
		payload["session_id"] = effectiveSessionID
	}
	activeTransport := c.currentTransport()
	if activeTransport == nil {
		return ErrNotConnected
	}
	if err := activeTransport.WriteJSON(payload); err != nil {
		if transport.IsTransportWriteFailure(err) {
			c.markTransportFailed(fmt.Errorf("client: send continuation message failed: %w", err))
		}
		return fmt.Errorf("client: send continuation message failed: %w", err)
	}
	return nil
}

func (c *sessionCore) emitMessageFor(streams *sessionStreams, message protocol.ReceivedMessage) bool {
	select {
	case streams.messages <- message:
		return true
	case <-streams.readStop:
		return false
	}
}

func (c *sessionCore) withAPIRetryStderrMessages(options Options, streams *sessionStreams) Options {
	previous := options.Callbacks.Stderr
	options.Callbacks.Stderr = func(line string) {
		if previous != nil {
			previous(line)
		}
		message, ok := apiRetryMessageFromStderr(line, c.currentSessionID())
		if !ok {
			return
		}
		streams.tryEmit(message)
	}
	return options
}

func (c *sessionCore) trackLastErrorResult(message protocol.ReceivedMessage) {
	if message.Type == protocol.MessageTypeResult && message.Result != nil {
		if message.Result.IsError {
			c.lifecycle.setLastErrorResult(resultErrorText(message.Result))
			return
		}
		c.lifecycle.setLastErrorResult("")
		return
	}
	if message.Type == protocol.MessageTypeSystem && message.Subtype == "session_state_changed" {
		return
	}
	c.lifecycle.setLastErrorResult("")
}

// resultErrorText 按 errors -> result 正文 -> 非 "success" 的 subtype -> "unknown error" 顺序提取错误摘要，
// 避免 API 错误在 subtype="success", is_error=true 时退化成自相矛盾的 "success"。
func resultErrorText(result *protocol.ResultMessage) string {
	if result == nil {
		return "unknown error"
	}
	if len(result.Errors) > 0 {
		parts := make([]string, 0, len(result.Errors))
		for _, item := range result.Errors {
			if text := strings.TrimSpace(item); text != "" {
				parts = append(parts, text)
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, "; ")
		}
	}
	if text := strings.TrimSpace(result.Result); text != "" {
		return text
	}
	if subtype := strings.TrimSpace(result.Subtype); subtype != "" && !strings.EqualFold(subtype, "success") {
		return subtype
	}
	return "unknown error"
}
