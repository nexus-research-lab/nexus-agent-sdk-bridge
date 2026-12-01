# Nexus Agent SDK Bridge

[English](./README.md) | 简体中文

开源 Go client 与协议契约，用于让宿主应用通过 `stream-json` 连接本地 Agent runtime。

```text
宿主应用 -> nexus-agent-sdk-bridge -> runtime 子进程
```

Bridge 负责启动或连接 runtime、传递类型化消息并暴露运行期控制。它不实现 agent loop，
也不包含模型 runtime（原生 `nxs` 为闭源程序，需单独提供）。

## 安装

需要 Go 1.24+ 及本地 runtime（`nxs` 或 Claude Code）。

```bash
go get github.com/nexus-research-lab/nexus-agent-sdk-bridge@latest
```

## 选择 Runtime

| Runtime | 配置方式 |
| --- | --- |
| 原生 `nxs`（默认） | `NEXUS_NXS_COMMAND_PATH=/path/to/nxs` 或 `WithCLIPath(...)` |
| Claude Code | `client.NewOptions().WithRuntime(client.RuntimeClaude)` |
| Direct connect | `WithDirectConnect(...)` |
| 宿主管理 transport | `WithTransport(...)` |

## 快速开始

单次调用：

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/client"
)

func main() {
	ctx := context.Background()
	options := client.NewOptions().
		WithRuntime(client.RuntimeClaude).
		WithCWD(".")

	result, err := client.Prompt(ctx, client.PromptRequest{
		Prompt:  "用一句话概括这个项目。",
		Options: options,
	})
	if err != nil {
		log.Fatal(err)
	}

	fmt.Println(result.Result)
}
```

持久 Session：

```go
session, err := client.NewSession(ctx, options)
if err != nil {
	return err
}
defer session.Close(ctx)

stream, err := session.Send(ctx, "给出一份简洁的实现计划。")
if err != nil {
	return err
}

result, err := stream.Result(ctx) // 或使用 stream.Recv(ctx) 增量消费
if err != nil {
	return err
}
fmt.Println(result.Result)
```

调用可选控制面能力前请先检查 `session.Supports(capability)`，不要按 runtime 名称猜测。
完整能力协商、沙箱合同、生命周期边界与 macOS 宿主进程监督详见
[Runtime 契约](./docs/runtime-contract.zh-CN.md)。

## 公开 Package

| Package | 职责 |
| --- | --- |
| `client` | Query、Session、Options、transport 选择、capability 与 runtime control |
| `protocol` | 流式消息、content block、lifecycle event 与 control wire 类型 |
| `supervision` | 显式 macOS 进程监督启动与恢复，依赖宿主持久回调 |
| `agent` | Subagent 配置类型 |
| `hook` | Runtime Hook 事件、匹配器与回调 |
| `permission` | 权限模式、请求与决策 |
| `mcp` | MCP 配置与状态类型 |
| `tools` | Go 原生 MCP tool 与结果辅助函数 |
| `runtimes/nxs` | 原生 runtime 路径检查与有界本地沙箱诊断 |

`internal/` 下的 package 属于实现细节，不是受支持的导入路径。

## 文档

- [文档索引](./docs/README.md)
- [Runtime 契约](./docs/runtime-contract.zh-CN.md)
- [Go package reference](https://pkg.go.dev/github.com/nexus-research-lab/nexus-agent-sdk-bridge)
- [变更记录](./CHANGELOG.md)

## 开发

```bash
make test
```

## 许可证

Apache License 2.0 · [LICENSE](./LICENSE)
