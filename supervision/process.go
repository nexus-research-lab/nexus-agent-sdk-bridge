// INPUT: 可信宿主配置、显式执行输入、持久阶段适配、主进程观察和 exact 集合身份。
// OUTPUT: 类型化启动意图、不可重放的运行句柄、共享关闭结果、exact 集合回收事实和标准管道。
// POS: 宿主生命周期 API；主进程退出与完整集合回收分离，资源终态由 Host 持久确认，不接受模型直接调用或任意恢复登记。
package supervision

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"

	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/internal/supervise"
)

// ErrUnavailable 表示当前平台缺少精确监督能力，调用方不得据此降级执行。
var ErrUnavailable = supervise.ErrUnavailable

type Command = supervise.Launch
type Registration = supervise.Registration
type Exit = supervise.RootExit

// Intent 不包含任务正文、环境或命令参数；ID 必须绑定宿主自己的会话代次。
type Intent struct {
	Version      int
	ID           string
	BootID       string
	OwnerUID     uint32
	JobLabel     string
	HelperSHA256 string
}

type Paths struct {
	JobFile string
	Socket  string
}

type Evidence struct {
	Registration   Registration
	Reason         string
	ObservedBootID string
}

// Host 的所有输入来自可信调用方；实现必须将路径放在任务不可写的宿主目录。
// Reserve 先持久保存意图再返回私有路径；Publish 以固定目录句柄持久发布 job。
// Finish(nil) 只能撤销未登记意图；非 nil 必须核对原登记，不能顺带清除旧代次。
// Finish 还负责清除自身 job/socket 文件；结果未知时保留原记录，禁止自动重放。
type Host interface {
	Reserve(context.Context, Intent) (Paths, error)
	Publish(context.Context, Intent, []byte) error
	Register(context.Context, Intent, Registration) error
	ClaimRelease(context.Context, Intent) error
	Finish(context.Context, Intent, *Evidence) error
}

type Config struct {
	HelperPath   string
	HelperSHA256 string
	Host         Host
}

// Streams 的读端由消费者负责在读完后关闭；Start 失败会自行关闭已分配管道。
type Streams struct {
	Stdin  *os.File
	Stdout *os.File
	Stderr *os.File
}

// Purpose 区分正式会话与启动前无模型探测；每次调用都必须得到独立 Host 登记。
type Purpose string

const (
	Runtime               Purpose = "runtime"
	VersionProbe          Purpose = "version_probe"
	ClaudeRestrictedProbe Purpose = "claude_restricted_probe"
	ClaudeSandboxProbe    Purpose = "claude_sandbox_probe"
)

// Factory 在启动前由可信宿主创建新的配置。不得重用已经 Reserve 的 Host，
// 也不得在工厂中先执行任务；持久阶段由 Start 调用。失败时传输不降级到普通 exec。
type Factory func(context.Context, Purpose) (Config, error)

type Process struct {
	intent     Intent
	host       Host
	paths      Paths
	reserved   bool
	submitted  bool
	registered bool
	scope      *supervise.Scope
	monitor    *supervise.ExitMonitor
	streams    Streams
	childFiles [3]*os.File
	closeOnce  sync.Once
	closed     chan struct{}
	closeErr   error
	startErr   error
}

func (p *Process) Intent() Intent   { return p.intent }
func (p *Process) Streams() Streams { return p.streams }

// Wait 等主进程退出后再收口全部集合；退出码不能替代清理结果。
func (p *Process) Wait(ctx context.Context) (Exit, error) {
	if p.monitor == nil {
		return Exit{}, errors.Join(p.startErr, p.Close(ctx))
	}
	status, err := p.monitor.Wait(ctx)
	if err != nil {
		if ctx != nil && ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			return Exit{}, err
		}
		return Exit{}, errors.Join(err, p.Close(ctx))
	}
	return status, p.Close(ctx)
}

// Close 发起一次共享清理；调用者取消不撤销清理，失败结果不会被重复 Close 隐藏。
func (p *Process) Close(ctx context.Context) error {
	if ctx == nil {
		return errors.New("supervised close requires context")
	}
	p.closeOnce.Do(func() {
		go func() {
			defer close(p.closed)
			cleanup, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			p.closeErr = p.cleanup(cleanup)
		}()
	})
	select {
	case <-p.closed:
		return p.closeErr
	default:
	}
	select {
	case <-p.closed:
		return p.closeErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *Process) cleanup(ctx context.Context) error {
	if p.streams.Stdin != nil {
		_ = p.streams.Stdin.Close()
	}
	if p.startErr != nil {
		if p.streams.Stdout != nil {
			_ = p.streams.Stdout.Close()
		}
		if p.streams.Stderr != nil {
			_ = p.streams.Stderr.Close()
		}
	}

	for _, file := range p.childFiles {
		if file != nil {
			_ = file.Close()
		}
	}
	var cleanupErr error
	if p.submitted {
		cleanupErr = removeJob(ctx, p.intent)
	}
	var proof *Evidence
	if p.scope != nil {
		// 即使撤销失败也尽量停止原集合，但不得提交已回收终态或清除持久记录。
		observed, err := p.scope.Reap(ctx)
		cleanupErr = errors.Join(cleanupErr, err)
		if err == nil && p.registered {
			boot, err := supervise.CurrentBootID()
			cleanupErr = errors.Join(cleanupErr, err)
			if err == nil {
				proof = &Evidence{Registration: observed.Registration, Reason: observed.Reason, ObservedBootID: boot}
			}
		}
	}
	if p.monitor != nil {
		cleanupErr = errors.Join(cleanupErr, p.monitor.Close())
	}
	if cleanupErr == nil && p.reserved {
		// 给 Host.Finish 独立有界超时，避免前置 removeJob/Reap 耗尽剩余预算导致终态落盘超时。
		finishCtx, finishCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer finishCancel()
		cleanupErr = p.host.Finish(finishCtx, p.intent, proof)
	}
	return cleanupErr
}
