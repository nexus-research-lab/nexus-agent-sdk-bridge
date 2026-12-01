# Nexus Agent SDK Bridge

English | [简体中文](./README_zh.md)

Open-source Go client and protocol contract for connecting a host application
to a local Agent runtime over `stream-json`.

```text
Host application -> nexus-agent-sdk-bridge -> runtime process
```

The bridge starts or connects to a runtime, streams typed messages, and exposes
runtime controls. It does not implement the agent loop or include a model
runtime.

Hosts can use `Session.Control().ControlSubagent` after negotiating `CapabilitySubagentControl` with nxs. This control runs within an active parent MCP call; see the [runtime contract](docs/runtime-contract.md#subagent-control). Claude Code does not provide this extension.


Hosts may set `SandboxSettings.RequireSandbox` to require `required_sandbox_v1` from nxs before sending a task. Unsupported runtimes fail connection. This guarantees required execution handling, not platform backend availability; see [the contract](docs/runtime-contract.md#required-sandbox-execution).

Add `RequireFileTools: true` to require the separate `sandbox_file_tools_v1` contract for native Read/Write/Edit. A command-only runtime is rejected before receiving a task. This does not claim that all SDK IO is isolated; see [file-tool scope](docs/runtime-contract.md#native-file-tool-confinement).

Add `RequireSearchTools: true` alongside both requirements to require `sandbox_search_tools_v1` for Glob/Grep path checks, ripgrep and result metadata. Older file-only runtimes are rejected before tasks; see [search scope](docs/runtime-contract.md#search-tool-confinement).

Add `RequireMediaNetwork: true` with command, file and local media requirements to require per-request remote-image network checks, controlled redirects and URL materialization. See [remote image networking](docs/runtime-contract.md#remote-image-networking).

Add `RequireMediaFiles: true` with the command and file requirements to require local image confinement for ViewImage and model preprocessing. Older runtimes are rejected before task writes. Remote image networking is separate; see [media scope](docs/runtime-contract.md#local-media-file-confinement).

Add `RequireContextFiles: true` with the command and file requirements for startup instructions and compact file restoration. See [context scope](docs/runtime-contract.md#context-file-confinement).

Add `RequireSkillFiles: true` with the command and file requirements for Skill catalogs, bodies, dynamic discovery, Git ignore queries and memory-availability settings. Startup settings, hooks and background IO remain separate; see [Skill scope](docs/runtime-contract.md#skill-file-confinement).

`SandboxSettings.Resources` additionally requires `sandbox_resources_v1` to select a workspace write scope and a host-prepared private scratch directory. See [resource scope](docs/runtime-contract.md#host-resource-write-scope) for current macOS support and lifecycle limits.

For Claude Code's own restricted mode, set `SandboxSettings.RequireClaudeRestricted: true`. Bridge adds and checks the typed `--restricted` launch contract only for `RuntimeClaude`; Full Access does not require it. This is not nxs `required_sandbox_v1` and does not prove complete Claude SDK IO isolation; see [Claude native restricted launch](docs/runtime-contract.md#claude-native-restricted-launch).

## Requirements

- Go 1.24 or later
- One runtime:
  - Claude Code installed separately, or
  - an `nxs` executable supplied by an official Nexus distribution or another
    authorized source

The native `nxs` runtime is closed source and is not included, downloaded, or
built by this repository.

## Install

```bash
go get github.com/nexus-research-lab/nexus-agent-sdk-bridge@latest
```

## Choose a runtime

| Runtime | Configuration |
| --- | --- |
| Claude Code | `client.NewOptions().WithRuntime(client.RuntimeClaude)` |
| Native `nxs` | `NEXUS_NXS_COMMAND_PATH=/path/to/nxs` or `WithCLIPath(...)` |
| Direct connect | `WithDirectConnect(...)` |
| Host-managed transport | `WithTransport(...)` |

`nxs` is the default runtime kind, so standalone programs must provide its
command path. Claude Code is always an explicit compatibility runtime.

## Quick start with Claude Code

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

Claude Code discovery uses a native executable when available and safe
platform-specific wrappers otherwise. Set `NEXUS_CLAUDE_COMMAND_PATH` or
`WithCLIPath` to bypass discovery.

## Persistent sessions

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

result, err := stream.Result(ctx)
if err != nil {
	return err
}
fmt.Println(result.Result)
```

Use `stream.Recv` for incremental messages. Before exposing optional controls,
check `session.Supports(capability)` rather than branching on a runtime name.
When `client.CapabilityMessageExecutionPolicy` is negotiated, hosts may use
`OutboundMessageOptions.ToolAccess = "none"`, `MaxOutputTokens`, and
`SkipAutoMemory` to restrict one turn; unsupported runtimes must be rejected
rather than treated as safely restricted.
When `client.CapabilityRunningInput` is negotiated,
`Session.SendRunningInput` hands input to the running turn; the runtime
acknowledges it with `system/input_consumed` before the next model request,
and input without an acknowledgement by the turn's result was not consumed.
`Session.Control().SetNextTurnContext` accepts internal context blocks. The
bridge orders and binds them to the next user message. NXS retains the reminder
in live model history without writing it to the transcript. Claude Code's public
stdin schema has no attachment input, so the bridge returns it as native
`UserPromptSubmit` hook `additionalContext`; Claude Code creates the attachment.
`OutboundMessageOptions.MessageUUID` lets a host assign the transcript identity
needed to remove an uncommitted turn and its emitted messages with
`Session.Control().RemoveMessages`.
Use `client.ForkSession(ctx, sourceSessionID, completedMessageID, options)` to
start an independent session at an exact completed message boundary. Both
`nxs` and Claude Code advertise `client.CapabilitySessionFork`.
Hosts that run the child under another OS identity can use
`WithProcessSignalHandler` as the trusted, PID-validating boundary for
interrupt, shutdown, and descendant cleanup.
`Session.Close` waits for exit and cleanup; confirmed nonzero exit codes and prior
read errors remain available through `Wait` without making cleanup fail.
Custom transport errors and nonzero cleanup helpers still fail session cleanup.
`client.ProcessCleanupError` preserves cleanup failures through `Wait` and repeated
`Close`, including forced termination. The built-in Unix sweep covers visible
members of the original session. Windows runtimes and CLI probes start suspended
and resume only after joining a per-runtime kill-on-close Job Object. Native tests
cover immediate descendants, cancellation with inherited pipes and host termination
after admission. A host crash before Job assignment can still leave a suspended
process; atomic creation and durable resource recovery still require host/platform
evidence. See [lifecycle limits](docs/runtime-contract.md#session-lifecycle).

The explicit `supervision` package and `client.Options.ProcessSupervision` let
trusted hosts run macOS runtimes and CLI probes through the source-buildable
`cmd/nexus-runtime-bootstrap` helper with durable intent, protected job
publication, kernel audit-identity registration, once-only release, kqueue root
observation, exact coalition retirement, and `supervision.Recover` for
post-crash cleanup. Control sockets bind and connect relative to the
host-provided directory handle on a dedicated native thread so long state-root
paths do not require short aliases or shared temporary directories. This opt-in
path requires local same-user process transport and does not change the default
transport, grant sandbox permissions, or provide product packaging by itself.
See [explicit macOS host supervision](docs/runtime-contract.md#explicit-macos-host-supervision).

## Documentation

- [Documentation index](./docs/README.md)
- [Runtime contract](./docs/runtime-contract.md)
- [Go package reference](https://pkg.go.dev/github.com/nexus-research-lab/nexus-agent-sdk-bridge)
- [Changelog](./CHANGELOG.md)

## Public packages

| Package | Responsibility |
| --- | --- |
| `client` | Queries, sessions, options, transport selection, capabilities, and runtime control |
| `protocol` | Streamed messages, content blocks, lifecycle events, and control wire types |
| `supervision` | Explicit macOS supervised launches and recovery with durable host callbacks |
| `agent` | Sole public source of subagent configuration types |
| `hook` | Runtime hook events, matchers, and callbacks |
| `permission` | Permission modes, requests, and decisions |
| `mcp` | MCP configuration and status types |
| `tools` | Go-native MCP tool and result helpers |
| `runtimes/nxs` | Native runtime path inspection and bounded local sandbox diagnostics |

Packages under `internal/` are implementation details and are not supported
imports.

## Development

```bash
make test
```

## License

Apache License 2.0 · [LICENSE](./LICENSE)
