// Package supervise 提供 macOS 可信引导进程协议、coalition 观察与 audit-token 精确清理组件，供 supervision transport 使用。
//
// L2 | 父级: AGENTS.md
// 引导协议（launch.go / helper_darwin.go / socket_darwin.go / wire_darwin.go）：核验宿主后通过三条标准管道接收闭合启动输入并原地 exec；
// 作用域与退出观察（scope.go / peer.go / exit.go / exit_darwin.go / kernel_darwin.go / native_darwin.c）：
// 持有登记身份、内核 peer 双向核验、根进程 kqueue 退出事件绑定、恢复校验与有界精确清理；
// 不支持原生接口的构建统一由 unavailable.go 返回 ErrUnavailable。
package supervise
