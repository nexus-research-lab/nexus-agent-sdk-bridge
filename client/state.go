package client

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/hook"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/internal/runtimeinfo"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/protocol"
)

type sessionLifecycle struct {
	connectedMu sync.RWMutex
	connected   bool

	stateMu            sync.RWMutex
	sessionID          string
	readErr            error
	lastErrorResult    string
	initializeResponse runtimeinfo.InitializeResponse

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
	l.initializeResponse = runtimeinfo.InitializeResponse{}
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

func (l *sessionLifecycle) setInitializeResponse(response runtimeinfo.InitializeResponse) {
	l.stateMu.Lock()
	l.initializeResponse = response
	l.stateMu.Unlock()
}

func (l *sessionLifecycle) initializeResponseValue() runtimeinfo.InitializeResponse {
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
	initialSessionReady chan struct{}
	inputClosed         chan struct{}

	inputCloseOnce   sync.Once
	firstResultOnce  sync.Once
	sessionReadyOnce sync.Once
}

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
		initialSessionReady: make(chan struct{}),
		inputClosed:         make(chan struct{}),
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

func (p *pendingControlRequests) reset() {
	p.mu.Lock()
	p.waiters = map[string]chan controlWaitResult{}
	p.mu.Unlock()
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
