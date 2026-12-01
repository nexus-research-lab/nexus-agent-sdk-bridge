# Nexus Agent SDK Bridge

English | [简体中文](./README_zh.md)

Open-source Go client and protocol contract for connecting a host application
to a local Agent runtime over `stream-json`.

```text
Host application -> nexus-agent-sdk-bridge -> runtime process
```

The bridge starts or connects to a runtime, streams typed messages, and exposes
runtime controls. It does not implement the agent loop or include a model
runtime (the native `nxs` runtime is closed source and supplied separately).

## Install

Requires Go 1.24+ and a local runtime (`nxs` or Claude Code).

```bash
go get github.com/nexus-research-lab/nexus-agent-sdk-bridge@latest
```

## Choose a runtime

| Runtime | Configuration |
| --- | --- |
| Native `nxs` (default) | `NEXUS_NXS_COMMAND_PATH=/path/to/nxs` or `WithCLIPath(...)` |
| Claude Code | `client.NewOptions().WithRuntime(client.RuntimeClaude)` |
| Direct connect | `WithDirectConnect(...)` |
| Host-managed transport | `WithTransport(...)` |

## Quick start

One-shot prompt:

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
		Prompt:  "Summarize this project in one sentence.",
		Options: options,
	})
	if err != nil {
		log.Fatal(err)
	}

	fmt.Println(result.Result)
}
```

Persistent session:

```go
session, err := client.NewSession(ctx, options)
if err != nil {
	return err
}
defer session.Close(ctx)

stream, err := session.Send(ctx, "Prepare a concise implementation plan.")
if err != nil {
	return err
}

result, err := stream.Result(ctx) // or iterate with stream.Recv(ctx)
if err != nil {
	return err
}
fmt.Println(result.Result)
```

Check `session.Supports(capability)` before invoking optional runtime controls
instead of branching on runtime names. See the [runtime contract](./docs/runtime-contract.md)
for capability negotiation, sandbox contracts, lifecycle semantics, and macOS
host supervision.

## Public packages

| Package | Responsibility |
| --- | --- |
| `client` | Queries, sessions, options, transport selection, capabilities, and runtime control |
| `protocol` | Streamed messages, content blocks, lifecycle events, and control wire types |
| `supervision` | Explicit macOS supervised launches and recovery with durable host callbacks |
| `agent` | Subagent configuration types |
| `hook` | Runtime hook events, matchers, and callbacks |
| `permission` | Permission modes, requests, and decisions |
| `mcp` | MCP configuration and status types |
| `tools` | Go-native MCP tool and result helpers |
| `runtimes/nxs` | Native runtime path inspection and bounded local sandbox diagnostics |

Packages under `internal/` are implementation details and not supported imports.

## Documentation

- [Documentation index](./docs/README.md)
- [Runtime contract](./docs/runtime-contract.md)
- [Go package reference](https://pkg.go.dev/github.com/nexus-research-lab/nexus-agent-sdk-bridge)
- [Changelog](./CHANGELOG.md)

## Development

```bash
make test
```

## License

Apache License 2.0 · [LICENSE](./LICENSE)
