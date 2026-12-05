package client

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"

	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/hook"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/mcp"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/protocol"
)

const defaultSessionID = "default"

// sessionCore 是 Query 和 Session 共用的未导出执行核心，持有底层会话运行态。
type sessionCore struct {
	optionsMu        sync.RWMutex
	options          Options
	lifecycle        sessionLifecycle
	streams          *sessionStreams
	transport        Transport
	transportFactory func(Options) Transport
	customTransport  bool

	pendingRequests  *pendingControlRequests
	inflightRequests *inflightControlRequests
	hookCallbacks    *hookCallbackRegistry
	hookAppliedAcks  *registry[func(hook.AppliedAck)]
	permissionErrors *registry[string]
	sdkMCPServers    *registry[mcp.SDKMCPServer]
	nextTurnContext  *nextTurnContextBuffer
}

func newSessionCore(options Options) *sessionCore {
	return newSessionCoreWithTransport(options, nil)
}

func newSessionCoreWithTransport(options Options, customTransport Transport) *sessionCore {
	return &sessionCore{
		options:          options,
		streams:          newSessionStreams(64),
		transport:        customTransport,
		customTransport:  customTransport != nil,
		pendingRequests:  newPendingControlRequests(),
		inflightRequests: newInflightControlRequests(),
		hookCallbacks:    newHookCallbackRegistry(),
		hookAppliedAcks:  newRegistry[func(hook.AppliedAck)](),
		permissionErrors: newRegistry[string](),
		sdkMCPServers:    newRegistry[mcp.SDKMCPServer](),
		nextTurnContext:  &nextTurnContextBuffer{},
	}
}

func (c *sessionCore) optionsSnapshot() Options {
	c.optionsMu.RLock()
	defer c.optionsMu.RUnlock()
	return c.options
}

func (c *sessionCore) setOptions(options Options) {
	c.optionsMu.Lock()
	c.options = options
	c.optionsMu.Unlock()
}

func (c *sessionCore) updateOptions(fn func(*Options)) {
	c.optionsMu.Lock()
	fn(&c.options)
	c.optionsMu.Unlock()
}

func (c *sessionCore) currentStreams() *sessionStreams {
	c.lifecycle.connectedMu.RLock()
	defer c.lifecycle.connectedMu.RUnlock()
	return c.streams
}

func (c *sessionCore) currentTransport() Transport {
	c.lifecycle.connectedMu.RLock()
	defer c.lifecycle.connectedMu.RUnlock()
	return c.transport
}

func joinErrors(left error, right error) error {
	if left == nil {
		return right
	}
	if right == nil {
		return left
	}
	return errors.Join(left, right)
}

func pointerTo[T any](value T) *T {
	return &value
}

// Session 表示一个可多轮交互的 SDK 会话。
type Session struct {
	core *sessionCore
}

// NewSession 创建并初始化新会话。
func NewSession(ctx context.Context, options Options) (*Session, error) {
	return newSession(ctx, options)
}

// ResumeSession 恢复既有会话。
func ResumeSession(ctx context.Context, sessionID string, options Options) (*Session, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, errors.New("client: resume session id is required")
	}

	options.Session.ResumeID = sessionID
	options.Session.ContinueLatest = false
	return newSession(ctx, options)
}

// ForkSession 从既有会话的指定消息节点创建并连接独立会话。
func ForkSession(
	ctx context.Context,
	sessionID string,
	upToMessageID string,
	options Options,
) (*Session, error) {
	prepared, err := forkSessionOptions(sessionID, upToMessageID, options)
	if err != nil {
		return nil, err
	}
	return newSession(ctx, prepared)
}

func forkSessionOptions(sessionID string, upToMessageID string, options Options) (Options, error) {
	sessionID = strings.TrimSpace(sessionID)
	upToMessageID = strings.TrimSpace(upToMessageID)
	if sessionID == "" {
		return Options{}, errors.New("client: fork session id is required")
	}
	if upToMessageID == "" {
		return Options{}, errors.New("client: fork message id is required")
	}
	if strings.TrimSpace(options.Session.ID) != "" {
		return Options{}, errors.New("client: fork session does not accept an explicit session id")
	}
	options.Session.ResumeID = sessionID
	options.Session.ResumeAt = upToMessageID
	options.Session.ContinueLatest = false
	options.Session.Fork = true
	return options, nil
}

func newSession(ctx context.Context, options Options) (*Session, error) {
	instance := newSessionCoreWithTransport(options, options.Transport)
	if err := instance.Connect(ctx); err != nil {
		return nil, err
	}
	return &Session{core: instance}, nil
}

// Send 发送一条文本用户消息并返回本轮响应流。
func (s *Session) Send(ctx context.Context, prompt string) (*Stream, error) {
	return s.SendWithOptions(ctx, prompt, protocol.OutboundMessageOptions{})
}

// SendWithOptions 发送一条带附加语义的文本用户消息并返回本轮响应流。
func (s *Session) SendWithOptions(ctx context.Context, prompt string, options protocol.OutboundMessageOptions) (*Stream, error) {
	if s == nil || s.core == nil {
		return nil, ErrNotConnected
	}
	if err := s.core.SendWithOptions(ctx, prompt, nil, "", options); err != nil {
		return nil, err
	}
	return &Stream{core: s.core}, nil
}

// SendMessage 发送一条强类型用户消息并返回本轮响应流。
func (s *Session) SendMessage(ctx context.Context, message protocol.OutboundMessage) (*Stream, error) {
	return s.SendMessageWithOptions(ctx, message, protocol.OutboundMessageOptions{})
}

// SendMessageWithOptions 发送一条带附加语义的强类型用户消息并返回本轮响应流。
func (s *Session) SendMessageWithOptions(ctx context.Context, message protocol.OutboundMessage, options protocol.OutboundMessageOptions) (*Stream, error) {
	if s == nil || s.core == nil {
		return nil, ErrNotConnected
	}
	if err := s.core.SendMessageWithOptions(ctx, message, "", options); err != nil {
		return nil, err
	}
	return &Stream{core: s.core}, nil
}

// SendRunningInput 把一条用户输入交给正在运行的一轮，需协商 CapabilityRunningInput。
// runtime 在下一次模型请求前追加该输入并回执 system/input_consumed；本轮 result 之前
// 没有回执的输入未被消费，runtime 会丢弃它，宿主负责保留并在之后重投。
func (s *Session) SendRunningInput(ctx context.Context, inputID string, message protocol.OutboundMessage) error {
	if s == nil || s.core == nil {
		return ErrNotConnected
	}
	if err := ctx.Err(); err != nil {
		return abortError(err)
	}
	return s.core.sendRunningInput(inputID, message)
}

// StreamInput 绑定一个持续输入通道，后续用户消息会按通道顺序进入会话。
func (s *Session) StreamInput(ctx context.Context, messages <-chan protocol.OutboundMessage) (*Stream, error) {
	if s == nil || s.core == nil {
		return nil, ErrNotConnected
	}
	if messages == nil {
		return nil, errors.New("client: message stream is required")
	}
	select {
	case <-ctx.Done():
		return nil, abortError(ctx.Err())
	default:
	}
	if err := s.core.ConnectWithMessages(ctx, messages); err != nil {
		return nil, abortError(err)
	}
	return &Stream{core: s.core}, nil
}

// ID 返回当前会话 ID；显式指定的 ID 在 runtime init 前即可用。
func (s *Session) ID() string {
	if s == nil || s.core == nil {
		return ""
	}
	sessionID := s.core.SessionID()
	if sessionID == "" {
		sessionID = strings.TrimSpace(s.core.optionsSnapshot().Session.ID)
	}
	if sessionID == defaultSessionID {
		return ""
	}
	return sessionID
}

// Close 等待会话退出与清理；执行退出码和读取诊断由 Wait 保留，真实清理失败仍返回错误。
func (s *Session) Close(ctx context.Context) error {
	if s == nil || s.core == nil {
		return nil
	}
	return s.core.Disconnect(ctx)
}

// Recv 读取会话底层下一条消息。
func (s *Session) Recv(ctx context.Context) (protocol.ReceivedMessage, error) {
	if s == nil || s.core == nil {
		return protocol.ReceivedMessage{}, ErrNotConnected
	}
	return (&Stream{core: s.core}).Recv(ctx)
}

// Wait 等待会话底层传输结束，并保留执行、读取与清理错误。
func (s *Session) Wait() error {
	if s == nil || s.core == nil {
		return nil
	}
	return abortError(s.core.Wait())
}

// Interrupt 中断当前执行。
func (s *Session) Interrupt(ctx context.Context) error {
	if s == nil || s.core == nil {
		return ErrNotConnected
	}
	return s.core.interrupt(ctx)
}

// InterruptWithReason 按指定原因中断当前执行。
func (s *Session) InterruptWithReason(ctx context.Context, reason string) error {
	if s == nil || s.core == nil {
		return ErrNotConnected
	}
	return s.core.interruptWithReason(ctx, reason)
}

// Control 返回当前会话的运行期控制能力。
func (s *Session) Control() *SessionControl {
	return &SessionControl{session: s}
}

// MCP 返回当前会话的 MCP 控制能力。
func (s *Session) MCP() *SessionMCP {
	return &SessionMCP{session: s}
}

func (s *Session) activeCore() (*sessionCore, error) {
	if s == nil || s.core == nil {
		return nil, ErrNotConnected
	}
	return s.core, nil
}

// SessionControl 承载会话运行期控制能力，具体 RPC 方法定义在 rpc.go。
type SessionControl struct {
	session *Session
}

func (c *SessionControl) activeCore() (*sessionCore, error) {
	if c == nil || c.session == nil {
		return nil, ErrNotConnected
	}
	return c.session.activeCore()
}

// SessionMCP 承载会话 MCP 控制能力，具体 RPC 方法定义在 rpc.go。
type SessionMCP struct {
	session *Session
}

func (m *SessionMCP) activeCore() (*sessionCore, error) {
	if m == nil || m.session == nil {
		return nil, ErrNotConnected
	}
	return m.session.activeCore()
}

// QueryRequest 表示一次性查询请求。
type QueryRequest struct {
	Prompt   string
	Messages <-chan protocol.OutboundMessage
	Options  Options
}

// PromptRequest 表示只关心最终 result 的一次性查询请求。
type PromptRequest struct {
	Prompt   string
	Messages <-chan protocol.OutboundMessage
	Options  Options
}

// Stream 表示 SDK 返回的消息流。
type Stream struct {
	core       *sessionCore
	ownsClient bool
	closeInput bool
}

// Query 创建新会话并执行一次性查询，调用方负责在读完后 Close。
func Query(ctx context.Context, request QueryRequest) (*Stream, error) {
	session, err := newSession(ctx, request.Options)
	if err != nil {
		return nil, abortError(err)
	}

	stream := &Stream{
		core:       session.core,
		ownsClient: true,
		closeInput: request.Messages == nil,
	}
	if request.Messages != nil {
		session.core.startMessageStream(request.Messages)
		return stream, nil
	}
	if err := session.core.Query(ctx, request.Prompt); err != nil {
		closeErr := session.core.Disconnect(context.WithoutCancel(ctx))
		return nil, abortError(joinErrors(err, closeErr))
	}
	go stream.closeInputAfterResult()
	return stream, nil
}

// Prompt 执行一次性查询并返回最终 result。
func Prompt(ctx context.Context, request PromptRequest) (result protocol.ResultMessage, err error) {
	stream, err := Query(ctx, QueryRequest{
		Prompt:   request.Prompt,
		Messages: request.Messages,
		Options:  request.Options,
	})
	if err != nil {
		return protocol.ResultMessage{}, err
	}
	defer func() {
		// 即便调用方 ctx 已取消或超时，仍须等待子进程清理完成，避免返回后泄漏孤儿进程。
		if closeErr := stream.Close(context.WithoutCancel(ctx)); closeErr != nil {
			err = joinErrors(err, closeErr)
		}
	}()
	return stream.Result(ctx)
}

// Recv 读取下一条 SDK 消息。
func (s *Stream) Recv(ctx context.Context) (protocol.ReceivedMessage, error) {
	if s == nil || s.core == nil {
		return protocol.ReceivedMessage{}, ErrNotConnected
	}

	messages := s.core.Messages()
	select {
	case <-ctx.Done():
		return protocol.ReceivedMessage{}, abortError(ctx.Err())
	case message, ok := <-messages:
		if !ok {
			return protocol.ReceivedMessage{}, io.EOF
		}
		return message, nil
	}
}

// Result 读取消息直到首个 result，并返回 result payload。
func (s *Stream) Result(ctx context.Context) (protocol.ResultMessage, error) {
	var lastMessage protocol.ReceivedMessage
	messagesSeen := 0
	diagnostics := streamDiagnosticsTracker{}
	for {
		message, err := s.Recv(ctx)
		if err != nil {
			if errors.Is(err, io.EOF) {
				if waitErr := s.core.Wait(); waitErr != nil {
					return protocol.ResultMessage{}, abortError(waitErr)
				}
				return protocol.ResultMessage{}, &StreamClosedBeforeTerminalError{
					LastMessageID:   lastMessage.UUID,
					LastMessageType: string(lastMessage.Type),
					LastStreamStop:  diagnostics.snapshot(messagesSeen),
					SessionID:       lastMessage.SessionID,
				}
			}
			return protocol.ResultMessage{}, err
		}
		lastMessage = message
		messagesSeen++
		diagnostics.observe(message, messagesSeen)
		if message.Type == protocol.MessageTypeResult {
			if message.Result == nil {
				return protocol.ResultMessage{}, ErrNoResult
			}
			return *message.Result, nil
		}
	}
}

// Close 释放一次性查询持有的底层会话。
func (s *Stream) Close(ctx context.Context) error {
	if s == nil || s.core == nil || !s.ownsClient {
		return nil
	}
	return s.core.Disconnect(ctx)
}

func (s *Stream) closeInputAfterResult() {
	if s == nil || s.core == nil || !s.closeInput {
		return
	}
	s.core.finishInputStream()
}
