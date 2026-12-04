package client

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/hook"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/protocol"
)

type sessionLifecycle struct {
	connectedMu sync.RWMutex
	connected   bool

	stateMu            sync.RWMutex
	sessionID          string
	readErr            error
	lastErrorResult    string
	initializeResponse initializeSnapshot

	inputStreamMu     sync.RWMutex
	inputStreamActive bool
}

func (l *sessionLifecycle) lockConnection() {
	l.connectedMu.Lock()
}

func (l *sessionLifecycle) unlockConnection() {
	l.connectedMu.Unlock()
}

func (l *sessionLifecycle) connectedLocked() bool {
	return l.connected
}

func (l *sessionLifecycle) setConnectedLocked(connected bool) {
	l.connected = connected
}

func (l *sessionLifecycle) isConnected() bool {
	l.connectedMu.RLock()
	defer l.connectedMu.RUnlock()
	return l.connected
}

func (l *sessionLifecycle) setConnected(connected bool) {
	l.connectedMu.Lock()
	l.connected = connected
	l.connectedMu.Unlock()
}

func (l *sessionLifecycle) resetRuntimeState(sessionID string) {
	l.setInputStreamActive(false)
	l.stateMu.Lock()
	l.sessionID = sessionID
	l.readErr = nil
	l.lastErrorResult = ""
	l.initializeResponse = initializeSnapshot{}
	l.stateMu.Unlock()
}

func (l *sessionLifecycle) setReadError(err error) {
	l.stateMu.Lock()
	defer l.stateMu.Unlock()
	if l.readErr == nil {
		l.readErr = err
	}
}

func (l *sessionLifecycle) readError() error {
	l.stateMu.RLock()
	defer l.stateMu.RUnlock()
	return l.readErr
}

func (l *sessionLifecycle) setLastErrorResult(text string) {
	if text == "" {
		l.stateMu.RLock()
		empty := l.lastErrorResult == ""
		l.stateMu.RUnlock()
		if empty {
			return
		}
	}
	l.stateMu.Lock()
	l.lastErrorResult = text
	l.stateMu.Unlock()
}

func (l *sessionLifecycle) lastErrorResultValue() string {
	l.stateMu.RLock()
	defer l.stateMu.RUnlock()
	return l.lastErrorResult
}

func (l *sessionLifecycle) setSessionID(sessionID string) {
	l.stateMu.Lock()
	l.sessionID = sessionID
	l.stateMu.Unlock()
}

func (l *sessionLifecycle) sessionIDValue() string {
	l.stateMu.RLock()
	defer l.stateMu.RUnlock()
	return l.sessionID
}

func (l *sessionLifecycle) currentSessionID(defaultSessionID string, optionSessionID string, resumeSessionID string) string {
	l.stateMu.RLock()
	sessionID := l.sessionID
	l.stateMu.RUnlock()
	if sessionID != "" {
		return sessionID
	}
	if optionSessionID != "" {
		return optionSessionID
	}
	if resumeSessionID != "" {
		return resumeSessionID
	}
	return defaultSessionID
}

func (l *sessionLifecycle) setInitializeResponse(response initializeSnapshot) {
	l.stateMu.Lock()
	l.initializeResponse = response
	l.stateMu.Unlock()
}

func (l *sessionLifecycle) initializeResponseValue() initializeSnapshot {
	l.stateMu.RLock()
	defer l.stateMu.RUnlock()
	return l.initializeResponse
}

func (l *sessionLifecycle) setInputStreamActive(active bool) {
	l.inputStreamMu.Lock()
	l.inputStreamActive = active
	l.inputStreamMu.Unlock()
}

func (l *sessionLifecycle) inputStreamActiveValue() bool {
	l.inputStreamMu.RLock()
	defer l.inputStreamMu.RUnlock()
	return l.inputStreamActive
}

// sessionStreams 归属单次连接代次；重连时分配新实例，避免就地覆盖运行中的通道与 sync.Once。
type sessionStreams struct {
	buffer int

	emitMu         sync.RWMutex
	messagesClosed bool
	messages       chan protocol.ReceivedMessage

	readStop            chan struct{}
	readDone            chan struct{}
	readClaimed         bool // 连接锁保护；Start 受理后，读取循环或启动失败路径负责关闭 readDone。
	closeState          *sessionCloseState
	firstResult         chan struct{}
	runEnded            chan struct{}
	initialSessionReady chan struct{}
	inputClosed         chan struct{}

	runMu          sync.Mutex
	resultReceived bool
	sessionState   string
	inflightTasks  map[string]struct{}
	runEndTimer    *time.Timer
	runEndTimerGen uint64
	runEndedClosed bool

	inputCloseOnce   sync.Once
	firstResultOnce  sync.Once
	sessionReadyOnce sync.Once
}

const defaultRunEndCeiling = 15 * time.Second

// sessionCloseState 只属于创建它的 streams 代际。迟到的 Close 完成只写
// 自己的状态，不能污染重建后的新会话。
type sessionCloseState struct {
	done chan struct{}
	err  error
}

func newSessionStreams(buffer int) *sessionStreams {
	if buffer <= 0 {
		buffer = 64
	}
	return &sessionStreams{
		buffer:              buffer,
		messages:            make(chan protocol.ReceivedMessage, buffer),
		readStop:            make(chan struct{}),
		readDone:            make(chan struct{}),
		firstResult:         make(chan struct{}),
		runEnded:            make(chan struct{}),
		initialSessionReady: make(chan struct{}),
		inputClosed:         make(chan struct{}),
		inflightTasks:       map[string]struct{}{},
	}
}

// closeMessages 安全关闭消息通道，与并发 tryEmit 互斥。
func (s *sessionStreams) closeMessages() {
	s.emitMu.Lock()
	if !s.messagesClosed {
		s.messagesClosed = true
		close(s.messages)
	}
	s.emitMu.Unlock()
}

// tryEmit 非阻塞写入旁路消息（如 stderr 派生的 api_retry），通道关闭后直接丢弃。
func (s *sessionStreams) tryEmit(message protocol.ReceivedMessage) {
	s.emitMu.RLock()
	defer s.emitMu.RUnlock()
	if s.messagesClosed {
		return
	}
	select {
	case s.messages <- message:
	case <-s.readStop:
	case <-s.readDone:
	default:
	}
}

func (s *sessionStreams) signalFirstResult() {
	s.firstResultOnce.Do(func() {
		close(s.firstResult)
	})
}

func (s *sessionStreams) signalInitialSessionReady() {
	s.sessionReadyOnce.Do(func() {
		close(s.initialSessionReady)
	})
}

func (s *sessionStreams) closeInputOnce(fn func()) {
	s.inputCloseOnce.Do(fn)
}

// observeRunLifecycleMessage 跟踪后台任务与 session_state_changed，
// 避免一次性 Query 在仍有后台子任务或会话仍在运行时提前关闭 stdin；
// 同时用有界 ceiling 防止流无限期挂起。
func (s *sessionStreams) observeRunLifecycleMessage(message protocol.ReceivedMessage, ceiling time.Duration) {
	s.runMu.Lock()
	defer s.runMu.Unlock()
	if s.runEndedClosed {
		return
	}

	if started := taskStartedFromMessage(message); started != nil {
		if taskID := strings.TrimSpace(started.TaskID); taskID != "" && isDeferringTaskType(started.TaskType) {
			s.inflightTasks[taskID] = struct{}{}
		}
	}
	if notif := taskNotificationFromMessage(message); notif != nil {
		if taskID := strings.TrimSpace(notif.TaskID); taskID != "" {
			delete(s.inflightTasks, taskID)
		}
	}
	if message.Type == protocol.MessageTypeSystem && message.Subtype == "session_state_changed" {
		if rawState, ok := message.Raw["state"].(string); ok {
			s.sessionState = strings.ToLower(strings.TrimSpace(rawState))
		}
	}
	if message.Type == protocol.MessageTypeAssistant || message.Type == protocol.MessageTypeStreamEvent {
		// 新一轮已经开始，解除旧的空闲等待计时器，等本轮 result 到达再评估。
		s.cancelRunEndTimerLocked()
		s.resultReceived = false
		return
	}
	if message.Type == protocol.MessageTypeResult {
		s.resultReceived = true
	}
	if !s.resultReceived {
		return
	}
	if len(s.inflightTasks) == 0 && s.sessionState != "running" {
		s.finishRunLocked()
		return
	}
	s.armRunEndTimerLocked(ceiling)
}

func (s *sessionStreams) stopRunEndTimer() {
	s.runMu.Lock()
	defer s.runMu.Unlock()
	s.cancelRunEndTimerLocked()
}

func (s *sessionStreams) armRunEndTimerLocked(ceiling time.Duration) {
	if s.runEndTimer != nil {
		return
	}
	if ceiling <= 0 {
		ceiling = defaultRunEndCeiling
	}
	s.runEndTimerGen++
	gen := s.runEndTimerGen
	s.runEndTimer = time.AfterFunc(ceiling, func() {
		s.runMu.Lock()
		defer s.runMu.Unlock()
		if s.runEndedClosed || s.runEndTimerGen != gen {
			return
		}
		s.finishRunLocked()
	})
}

func (s *sessionStreams) cancelRunEndTimerLocked() {
	s.runEndTimerGen++
	if s.runEndTimer != nil {
		s.runEndTimer.Stop()
		s.runEndTimer = nil
	}
}

func (s *sessionStreams) finishRunLocked() {
	if s.runEndedClosed {
		return
	}
	s.cancelRunEndTimerLocked()
	s.runEndedClosed = true
	close(s.runEnded)
}

func taskStartedFromMessage(message protocol.ReceivedMessage) *protocol.TaskStartedMessage {
	if message.TaskStarted != nil {
		return message.TaskStarted
	}
	if message.System != nil {
		return message.System.TaskStarted
	}
	return nil
}

func taskNotificationFromMessage(message protocol.ReceivedMessage) *protocol.TaskNotificationMessage {
	if message.TaskNotification != nil {
		return message.TaskNotification
	}
	if message.System != nil {
		return message.System.TaskNotification
	}
	return nil
}

// isDeferringTaskType 识别在主轮 result 后仍可能经 stdin 发起控制请求的后台任务类型。
func isDeferringTaskType(taskType string) bool {
	switch strings.ToLower(strings.TrimSpace(taskType)) {
	case "", "local_agent", "remote_agent", "in_process_teammate", "local_workflow", "local_bash":
		return true
	default:
		return false
	}
}

type controlWaitResult struct {
	Response map[string]any
	Err      error
}

type pendingControlRequests struct {
	counter atomic.Uint64
	mu      sync.Mutex
	waiters map[string]chan controlWaitResult
}

func newPendingControlRequests() *pendingControlRequests {
	return &pendingControlRequests{
		waiters: map[string]chan controlWaitResult{},
	}
}

func (p *pendingControlRequests) nextID() string {
	return fmt.Sprintf("req_%d", p.counter.Add(1))
}

func (p *pendingControlRequests) register(requestID string) <-chan controlWaitResult {
	waiter := make(chan controlWaitResult, 1)
	p.mu.Lock()
	p.waiters[requestID] = waiter
	p.mu.Unlock()
	return waiter
}

func (p *pendingControlRequests) resolve(requestID string, result controlWaitResult) bool {
	p.mu.Lock()
	waiter, ok := p.waiters[requestID]
	if ok {
		delete(p.waiters, requestID)
	}
	p.mu.Unlock()
	if !ok {
		return false
	}
	waiter <- result
	return true
}

func (p *pendingControlRequests) delete(requestID string) bool {
	p.mu.Lock()
	_, ok := p.waiters[requestID]
	if ok {
		delete(p.waiters, requestID)
	}
	p.mu.Unlock()
	return ok
}

func (p *pendingControlRequests) rejectAll(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for requestID, waiter := range p.waiters {
		waiter <- controlWaitResult{Err: err}
		delete(p.waiters, requestID)
	}
}

type inflightControlRequests struct {
	mu      sync.Mutex
	cancels map[string]context.CancelFunc
}

func newInflightControlRequests() *inflightControlRequests {
	return &inflightControlRequests{
		cancels: map[string]context.CancelFunc{},
	}
}

func (i *inflightControlRequests) add(requestID string, cancel context.CancelFunc) {
	i.mu.Lock()
	i.cancels[requestID] = cancel
	i.mu.Unlock()
}

func (i *inflightControlRequests) remove(requestID string) {
	i.mu.Lock()
	delete(i.cancels, requestID)
	i.mu.Unlock()
}

func (i *inflightControlRequests) cancel(requestID string) bool {
	i.mu.Lock()
	cancel, ok := i.cancels[requestID]
	if ok {
		delete(i.cancels, requestID)
	}
	i.mu.Unlock()
	if ok {
		cancel()
	}
	return ok
}

// cancelAll 取消当前所有在途控制回调，防止断连后挂起的宿主回调泄漏 goroutine。
func (i *inflightControlRequests) cancelAll() {
	i.mu.Lock()
	if len(i.cancels) == 0 {
		i.mu.Unlock()
		return
	}
	cancels := make([]context.CancelFunc, 0, len(i.cancels))
	for requestID, cancel := range i.cancels {
		cancels = append(cancels, cancel)
		delete(i.cancels, requestID)
	}
	i.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

func (i *inflightControlRequests) reset() {
	i.cancelAll()
}

type registry[T any] struct {
	mu     sync.RWMutex
	values map[string]T
}

func newRegistry[T any]() *registry[T] {
	return &registry[T]{
		values: map[string]T{},
	}
}

func (r *registry[T]) replace(values map[string]T) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.values = make(map[string]T, len(values))
	for name, value := range values {
		r.values[name] = value
	}
}

func (r *registry[T]) snapshot() map[string]T {
	r.mu.RLock()
	defer r.mu.RUnlock()

	result := make(map[string]T, len(r.values))
	for name, value := range r.values {
		result[name] = value
	}
	return result
}

func (r *registry[T]) get(name string) (T, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	value, ok := r.values[name]
	return value, ok
}

func (r *registry[T]) set(name string, value T) {
	r.mu.Lock()
	r.values[name] = value
	r.mu.Unlock()
}

func (r *registry[T]) pop(name string) (T, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	value, ok := r.values[name]
	if ok {
		delete(r.values, name)
	}
	return value, ok
}

func (r *registry[T]) reset() {
	r.replace(nil)
}

type hookCallbackRegistry struct {
	counter atomic.Uint64
	mu      sync.RWMutex
	values  map[string]hook.Callback
}

func newHookCallbackRegistry() *hookCallbackRegistry {
	return &hookCallbackRegistry{
		values: map[string]hook.Callback{},
	}
}

func (h *hookCallbackRegistry) register(callback hook.Callback) string {
	if callback == nil {
		return ""
	}
	callbackID := fmt.Sprintf("hook_%d", h.counter.Add(1))
	h.mu.Lock()
	h.values[callbackID] = callback
	h.mu.Unlock()
	return callbackID
}

func (h *hookCallbackRegistry) get(callbackID string) (hook.Callback, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()

	callback, ok := h.values[callbackID]
	return callback, ok
}

func (h *hookCallbackRegistry) reset() {
	h.mu.Lock()
	h.values = map[string]hook.Callback{}
	h.mu.Unlock()
}

// Capability 表示当前会话后端公开的运行时能力。
type Capability string

// 支持的会话后端能力。
const (
	CapabilityRequiredSandbox       Capability = "required_sandbox"
	CapabilitySandboxFileTools      Capability = "sandbox_file_tools"
	CapabilitySandboxSearchTools    Capability = "sandbox_search_tools"
	CapabilitySandboxMediaFiles     Capability = "sandbox_media_files"
	CapabilitySandboxMediaNetwork   Capability = "sandbox_media_network"
	CapabilitySandboxMCPNetwork     Capability = "sandbox_mcp_network"
	CapabilitySandboxMCPHelpers     Capability = "sandbox_mcp_helpers"
	CapabilitySandboxMCPStdio       Capability = "sandbox_mcp_stdio"
	CapabilitySandboxNotebookFiles  Capability = "sandbox_notebook_files"
	CapabilitySandboxSkillFiles     Capability = "sandbox_skill_files"
	CapabilitySandboxContextFiles   Capability = "sandbox_context_files"
	CapabilitySandboxProjectFiles   Capability = "sandbox_project_files"
	CapabilitySandboxManagedPolicy  Capability = "sandbox_managed_policy"
	CapabilitySandboxSettingsFiles  Capability = "sandbox_settings_files"
	CapabilitySandboxSettingsWrites Capability = "sandbox_settings_writes"
	CapabilitySandboxResources      Capability = "sandbox_resources"
	// CapabilityClaudeRestricted 表示 Bridge 已为 Claude Code 安装原生
	// --restricted 启动合同。它不表示 nxs 的 required_sandbox_v1，也不
	// 代表 Claude SDK 的全部文件、网络或后台 IO 已隔离。
	CapabilityClaudeRestricted Capability = "claude_restricted"
	// CapabilityClaudeNativeSandbox 表示 Bridge 已安装 Claude 原生命令
	// sandbox settings；它独立于 nxs 的 required_sandbox_v1。
	CapabilityClaudeNativeSandbox    Capability = "claude_native_sandbox"
	CapabilityAutoReview             Capability = "auto_review"
	CapabilitySendOptions            Capability = "send_options"
	CapabilityInternalContext        Capability = "internal_context"
	CapabilityTypedUsage             Capability = "typed_usage"
	CapabilityTerminalCategory       Capability = "terminal_category"
	CapabilityStopTask               Capability = "stop_task"
	CapabilityInProcessMCP           Capability = "in_process_mcp"
	CapabilitySendTaskMessage        Capability = "send_task_message"
	CapabilityAutoDream              Capability = "auto_dream"
	CapabilityUpdateEnvironment      Capability = "update_environment"
	CapabilityHookResponseAck        Capability = "hook_response_ack"
	CapabilityMessageExecutionPolicy Capability = "message_execution_policy"
	CapabilityRuntimeLifecycle       Capability = "runtime_lifecycle"
	CapabilitySessionFork            Capability = "session_fork"
	CapabilitySubagentControl        Capability = "subagent_control"
	// CapabilityRunningInput 表示 runtime 接受运行中输入：在下一次模型请求前追加并逐条回执 input_consumed。
	CapabilityRunningInput Capability = "running_input"
	// CapabilityRuntimeConfig 表示 runtime 接受 initialize 携带的结构化非敏感运行配置（runtime_config_v1）。
	CapabilityRuntimeConfig Capability = "runtime_config"
	// CapabilityBaseSystemPrompt 表示 runtime 已按 SystemOptions.Base 替换内置静态底座（base_system_prompt_v1）。
	CapabilityBaseSystemPrompt Capability = "base_system_prompt"
)

const (
	subagentControlProtocolCapability        = "subagent_control_v1"
	autoReviewProtocolCapability             = "auto_review_v1"
	requiredSandboxProtocolCapability        = "required_sandbox_v1"
	sandboxFileToolsProtocolCapability       = "sandbox_file_tools_v1"
	sandboxSearchToolsProtocolCapability     = "sandbox_search_tools_v1"
	sandboxMediaFilesProtocolCapability      = "sandbox_media_files_v1"
	sandboxMediaNetworkProtocolCapability    = "sandbox_media_network_v1"
	sandboxMCPNetworkProtocolCapability      = "sandbox_mcp_network_v1"
	sandboxMCPHelpersProtocolCapability      = "sandbox_mcp_helpers_v1"
	sandboxMCPStdioProtocolCapability        = "sandbox_mcp_stdio_v1"
	sandboxNotebookFilesProtocolCapability   = "sandbox_notebook_files_v1"
	sandboxSkillFilesProtocolCapability      = "sandbox_skill_files_v1"
	sandboxContextFilesProtocolCapability    = "sandbox_context_files_v1"
	sandboxProjectFilesProtocolCapability    = "sandbox_project_files_v1"
	sandboxManagedPolicyProtocolCapability   = "sandbox_managed_policy_v1"
	sandboxSettingsFilesProtocolCapability   = "sandbox_settings_files_v1"
	sandboxSettingsWritesProtocolCapability  = protocol.CapabilitySandboxSettingsWritesV1
	sandboxResourcesProtocolCapability       = "sandbox_resources_v1"
	hookResponseAckProtocolCapability        = "hook_response_ack_v1"
	messageExecutionPolicyProtocolCapability = "message_execution_policy_v1"
	runningInputProtocolCapability           = "running_input_v1"
	runtimeConfigProtocolCapability          = protocol.CapabilityRuntimeConfigV1
	baseSystemPromptProtocolCapability       = protocol.CapabilityBaseSystemPromptV1
)

// InternalContextBlock 表示下一轮可注入的内部上下文块。
type InternalContextBlock struct {
	Name     string            `json:"name,omitempty"`
	Content  string            `json:"content,omitempty"`
	Priority int               `json:"priority,omitempty"`
	Metadata map[string]string `json:"metadata,omitempty"`
}

// Supports 判断当前会话是否支持某个能力。
func (s *Session) Supports(capability Capability) bool {
	if s == nil || s.core == nil {
		return false
	}
	return s.core.supports(capability)
}

func (c *sessionCore) supports(capability Capability) bool {
	opts := c.optionsSnapshot()
	kind := normalizedRuntimeKind(opts.Runtime.Kind)
	switch capability {
	case CapabilitySendOptions,
		CapabilityInternalContext,
		CapabilityTypedUsage,
		CapabilityTerminalCategory,
		CapabilityStopTask,
		CapabilityInProcessMCP,
		CapabilityRuntimeLifecycle,
		CapabilitySessionFork:
		return true
	case CapabilitySendTaskMessage, CapabilityAutoDream:
		return kind == RuntimeNXS
	case CapabilityUpdateEnvironment:
		return kind == RuntimeNXS
	case CapabilityClaudeRestricted:
		return kind == RuntimeClaude && claudeRestrictedRequired(opts)
	case CapabilityClaudeNativeSandbox:
		return kind == RuntimeClaude && claudeNativeSandboxRequired(opts)
	case CapabilityAutoReview:
		// Claude 使用原生控制确认模式；nxs 使用扩展协议协商。此能力不代表账号或模型可用性。
		return kind == RuntimeClaude || slices.Contains(c.lifecycle.initializeResponseValue().ProtocolCapabilities, autoReviewProtocolCapability)
	case CapabilityHookResponseAck:
		return slices.Contains(
			c.lifecycle.initializeResponseValue().ProtocolCapabilities,
			hookResponseAckProtocolCapability,
		)
	case CapabilitySubagentControl:
		return slices.Contains(c.lifecycle.initializeResponseValue().ProtocolCapabilities, subagentControlProtocolCapability)
	case CapabilityMessageExecutionPolicy:
		return slices.Contains(
			c.lifecycle.initializeResponseValue().ProtocolCapabilities,
			messageExecutionPolicyProtocolCapability,
		)
	case CapabilityRunningInput:
		return slices.Contains(c.lifecycle.initializeResponseValue().ProtocolCapabilities, runningInputProtocolCapability)
	case CapabilityRuntimeConfig:
		return kind == RuntimeNXS &&
			slices.Contains(c.lifecycle.initializeResponseValue().ProtocolCapabilities, runtimeConfigProtocolCapability)
	case CapabilityBaseSystemPrompt:
		return kind == RuntimeNXS &&
			slices.Contains(c.lifecycle.initializeResponseValue().ProtocolCapabilities, baseSystemPromptProtocolCapability)
	default:
		if protocolCapability, ok := nxsSandboxProtocolCapability(capability); ok {
			return kind == RuntimeNXS &&
				slices.Contains(c.lifecycle.initializeResponseValue().ProtocolCapabilities, protocolCapability)
		}
		return false
	}
}
