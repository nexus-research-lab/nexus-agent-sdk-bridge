// INPUT: 可信引导进程、连接的内核身份、可信启动参数携带的观察者身份，或由可信存储恢复的执行登记。
// OUTPUT: 同 boot/coalition 的观察、内核连接双向核验、主进程退出观察契约与精确终止及内核回收证明。
// POS: 进程生命周期与身份观察核心组件；主进程退出与集合回收独立，不授予额外执行权限。
package supervise

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"syscall"
	"time"
)

var (
	ErrUnavailable        = errors.New("exact process scope supervision is unavailable")
	ErrGone               = errors.New("kernel process identity no longer exists")
	ErrObservationStopped = errors.New("root exit observation stopped without exit evidence")
)

// Registration 只能由 Capture 产生并在执行前持久保存，不能作为外部授权输入。
type Registration struct {
	Version     int    `json:"version"`
	BootID      string `json:"boot_id"`
	CoalitionID uint64 `json:"coalition_id"`
	OwnerUID    uint32 `json:"owner_uid"`
}

// Evidence 只证明原登记范围已经消失；不证明工具副作用已经回滚或可以重放。
type Evidence struct {
	Registration Registration
	Reason       string
}

type process struct {
	coalition uint64
	audit     [8]uint32
}

type kernel interface {
	available() error
	bootID() (string, error)
	self() (process, error)
	inspect(int) (process, error)
	peer(int) ([8]uint32, error)
	exists(uint64) error
	members(uint64) ([]process, error)
	signal(process, int) error
}

// Scope 只持有一个已登记集合。gate 串行化本对象清理，取消的等待者不能发信号。
type Scope struct {
	registration Registration
	kernel       kernel
	gate         chan struct{}
}

// Capture 在可信 helper 仍存活、且尚未执行任务时核验原生身份。
func Capture(pid int) (*Scope, error) { return capture(newKernel(), pid) }

// CapturePeer 将控制连接的内核 audit identity 绑定到引导进程登记。
// expectedPID 必须由可信 launcher 确定；此函数不验证可执行文件或 job 来源。
// 调用者必须在确认登记持久化之前保持引导进程等待，不得放行任务。
func CapturePeer(conn *net.UnixConn, expectedPID int) (*Scope, error) {
	if conn == nil {
		return nil, errors.New("bootstrap control connection is required")
	}
	raw, err := conn.SyscallConn()
	if err != nil {
		return nil, err
	}
	var scope *Scope
	var observed error
	if err := raw.Control(func(fd uintptr) { scope, observed = capturePeer(newKernel(), int(fd), expectedPID) }); err != nil {
		return nil, err
	}
	return scope, observed
}

func capturePeer(k kernel, fd, expectedPID int) (*Scope, error) {
	if err := k.available(); err != nil {
		return nil, err
	}
	identity, err := k.peer(fd)
	if err != nil {
		return nil, fmt.Errorf("observe bootstrap peer: %w", err)
	}
	return captureIdentity(k, expectedPID, &identity)
}

func capture(k kernel, pid int) (*Scope, error) {
	return captureIdentity(k, pid, nil)
}

func captureIdentity(k kernel, pid int, expected *[8]uint32) (*Scope, error) {
	if pid <= 1 || pid > 1<<31-1 {
		return nil, errors.New("invalid bootstrap process identity")
	}
	if expected != nil && (expected[5] != uint32(pid) || expected[7] == 0) {
		return nil, errors.New("control peer does not match expected bootstrap process")
	}
	if err := k.available(); err != nil {
		return nil, err
	}
	boot, err := k.bootID()
	if err != nil {
		return nil, err
	}
	self, err := k.self()
	if err != nil {
		return nil, err
	}
	root, err := k.inspect(pid)
	if err != nil {
		return nil, err
	}
	if expected != nil && root.audit != *expected {
		return nil, errors.New("bootstrap process no longer matches control peer identity")
	}
	if root.audit[5] != uint32(pid) || root.audit[7] == 0 || root.audit[1] != self.audit[1] || root.coalition == 0 || root.coalition == self.coalition {
		return nil, errors.New("bootstrap does not own a distinct same-user process scope")
	}
	if err := k.exists(root.coalition); err != nil {
		return nil, err
	}
	return restore(k, Registration{Version: 1, BootID: boot, CoalitionID: root.coalition, OwnerUID: root.audit[1]})
}

// Restore 不把任意不存在的 ID 当作退出证据；调用者必须保证输入来自可信原登记。
func Restore(registration Registration) (*Scope, error) { return restore(newKernel(), registration) }

func restore(k kernel, r Registration) (*Scope, error) {
	if r.Version != 1 || r.CoalitionID == 0 || !validBootID(r.BootID) {
		return nil, errors.New("invalid stored process scope registration")
	}
	r.BootID = strings.ToLower(r.BootID)
	if err := k.available(); err != nil {
		return nil, err
	}
	self, err := k.self()
	if err != nil {
		return nil, err
	}
	boot, err := k.bootID()
	if err != nil {
		return nil, err
	}
	if !validBootID(boot) {
		return nil, errors.New("invalid current boot identity")
	}
	if self.audit[1] != r.OwnerUID || (strings.EqualFold(boot, r.BootID) && self.coalition == r.CoalitionID) {
		return nil, errors.New("stored scope conflicts with observer identity")
	}
	return &Scope{registration: r, kernel: k, gate: make(chan struct{}, 1)}, nil
}

// Registration 返回不可变登记副本；持久层仍负责 owner/session/generation 绑定。
func (s *Scope) Registration() Registration { return s.registration }

// Reap 只在原 coalition 被内核回收或可信 boot identity 改变后返回成功。
// 调用者应先撤销其 launchd job 的新启动权；空枚举或资源计数绝不表示完成。
func (s *Scope) Reap(ctx context.Context) (Evidence, error) {
	if ctx == nil {
		return Evidence{}, errors.New("process scope cleanup requires context")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	select {
	case s.gate <- struct{}{}:
		defer func() { <-s.gate }()
	case <-ctx.Done():
		return Evidence{}, ctx.Err()
	}
	for {
		if err := ctx.Err(); err != nil {
			return Evidence{}, err
		}
		boot, err := s.kernel.bootID()
		if err != nil {
			return Evidence{}, fmt.Errorf("observe boot: %w", err)
		}
		if !validBootID(boot) {
			return Evidence{}, errors.New("invalid current boot identity")
		}
		if !strings.EqualFold(boot, s.registration.BootID) {
			return Evidence{s.registration, "boot_changed"}, nil
		}
		if err := s.kernel.exists(s.registration.CoalitionID); errors.Is(err, ErrGone) {
			return Evidence{s.registration, "coalition_reaped"}, nil
		} else if err != nil {
			return Evidence{}, fmt.Errorf("observe scope: %w", err)
		}
		members, err := s.kernel.members(s.registration.CoalitionID)
		if err != nil {
			return Evidence{}, fmt.Errorf("observe members: %w", err)
		}
		for _, member := range members {
			if err := ctx.Err(); err != nil {
				return Evidence{}, err
			}
			if member.coalition != s.registration.CoalitionID || member.audit[5] <= 1 || member.audit[5] > 1<<31-1 || member.audit[7] == 0 || member.audit[1] != s.registration.OwnerUID {
				return Evidence{}, errors.New("observed member identity conflicts with registered scope")
			}
			if err := s.kernel.signal(member, int(syscall.SIGKILL)); err != nil && !errors.Is(err, ErrGone) {
				return Evidence{}, fmt.Errorf("terminate exact member: %w", err)
			}
		}
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return Evidence{}, ctx.Err()
		case <-timer.C:
		}
	}
}

// validBootID 拒绝缺失和任意字符串，boot 变更不能由墙钟或 PID 推断。
func validBootID(value string) bool {
	if len(value) != 36 || value[8] != '-' || value[13] != '-' || value[18] != '-' || value[23] != '-' {
		return false
	}
	_, err := hex.DecodeString(strings.ReplaceAll(value, "-", ""))
	return err == nil
}

// ObserverIdentity 返回当前进程完整 audit token 的固定编码，仅用于启动身份绑定。
func ObserverIdentity() (string, error) {
	k := newKernel()
	if err := k.available(); err != nil {
		return "", err
	}
	self, err := k.self()
	if err != nil {
		return "", err
	}
	var encoded [32]byte
	for i, value := range self.audit {
		binary.BigEndian.PutUint32(encoded[i*4:], value)
	}
	return hex.EncodeToString(encoded[:]), nil
}

// VerifyObserver 验证连接对端是启动时指定的同用户宿主。
// expected 必须来自可信 launcher 的固定启动参数，不能来自对端发来的正文。
func VerifyObserver(conn *net.UnixConn, expected string) error {
	identity, err := decodeIdentity(expected)
	if err != nil {
		return err
	}
	if conn == nil {
		return errors.New("observer connection is required")
	}
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var observed error
	if err := raw.Control(func(fd uintptr) { observed = verifyObserver(newKernel(), int(fd), identity) }); err != nil {
		return err
	}
	return observed
}

func decodeIdentity(value string) ([8]uint32, error) {
	var result [8]uint32
	if len(value) != 64 {
		return result, errors.New("invalid observer identity encoding")
	}
	data, err := hex.DecodeString(value)
	if err != nil {
		return result, errors.New("invalid observer identity encoding")
	}
	for i := range result {
		result[i] = binary.BigEndian.Uint32(data[i*4:])
	}
	if result[5] <= 1 || result[5] > 1<<31-1 || result[7] == 0 {
		return [8]uint32{}, errors.New("invalid observer process identity")
	}
	return result, nil
}

func verifyObserver(k kernel, fd int, expected [8]uint32) error {
	if err := k.available(); err != nil {
		return err
	}
	self, err := k.self()
	if err != nil {
		return err
	}
	peer, err := k.peer(fd)
	if err != nil {
		return err
	}
	if peer != expected || peer[1] != self.audit[1] {
		return errors.New("control connection does not match trusted observer")
	}
	return nil
}

// Observer 保存同一次启动使用的宿主内核身份，不是执行授权。
type Observer struct {
	Identity string
	BootID   string
	UID      uint32
}

func ObserveSelf() (Observer, error) {
	identity, err := ObserverIdentity()
	if err != nil {
		return Observer{}, err
	}
	token, err := decodeIdentity(identity)
	if err != nil {
		return Observer{}, err
	}
	boot, err := CurrentBootID()
	if err != nil {
		return Observer{}, err
	}
	return Observer{Identity: identity, BootID: boot, UID: token[1]}, nil
}

// CurrentBootID 只接受内核启动 UUID，不能用时间或 PID 推断重启。
func CurrentBootID() (string, error) {
	boot, err := newKernel().bootID()
	if err != nil {
		return "", err
	}
	if !validBootID(boot) {
		return "", errors.New("invalid current boot identity")
	}
	return strings.ToLower(boot), nil
}

// RootExit 只描述被登记主进程；Code 为正常退出码，Signal 为终止信号，两者互斥。
// 主进程生命周期与集合回收独立，RootExit 不能授权 scratch 回收。
type RootExit struct {
	PID    int
	Code   int
	Signal int
}

// ExitMonitor 的内核等待由组件拥有，调用者取消不取消共享观察。
type ExitMonitor struct {
	mu     sync.Mutex
	fd     int
	pid    int
	done   chan struct{}
	result RootExit
	err    error
}

// Wait 只取消本次等待；已捕获的退出事实可被后续调用继续读取。
func (m *ExitMonitor) Wait(ctx context.Context) (RootExit, error) {
	if ctx == nil {
		return RootExit{}, errors.New("root exit wait requires context")
	}
	select {
	case <-m.done:
		return m.result, m.err
	default:
	}
	select {
	case <-m.done:
		return m.result, m.err
	case <-ctx.Done():
		return RootExit{}, ctx.Err()
	}
}
