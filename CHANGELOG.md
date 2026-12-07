# Changelog

All notable changes to this project are documented in this file.

## [Unreleased]

## [0.3.2] - 2026-12-07

### Added

- Add `SessionOptions.Dir` / `Options.WithSessionDir` for nxs. The bridge passes it as `--session-dir`, so nxs stores the session transcript and its files in that directory instead of under the working directory's `projects/<slug>`, and resume keeps working after the working directory changes. The path must be absolute. The Claude runtime and direct connect cannot honour it and are rejected with `UnsupportedCapabilityError{CapabilitySessionDir}`. `Connect` also stops before the first message when nxs does not acknowledge the new `session_dir_v1` capability, because older nxs builds ignore the flag.
- Add `SystemOptions.Base` / `Options.WithBaseSystemPrompt` and `protocol.ControlRequest.BaseSystemPrompt`. For nxs, the base prompt goes out in `initialize` as `baseSystemPrompt` and replaces only nxs's built-in static base prompt. nxs keeps its memory, environment and other dynamic sections and the append sections. `client.CapabilityBaseSystemPrompt` (`base_system_prompt_v1`) reports whether the runtime applied it. A full `System.Text` takes precedence. The Claude runtime ignores the base prompt.

## [0.3.1] - 2026-12-02

### Added

- Add `SessionControl.SetEffort(ctx, EffortLevel)` and `client.ParseEffortLevel` along with `protocol.ControlRequest.Effort` (`*string`) so hosts can change or reset (`""`) session-level reasoning effort mid-session via `set_effort`, persist the updated level into session options for reconnects, and surface errors cleanly when a runtime does not support `set_effort`.
- Add running input: with `client.CapabilityRunningInput` (`running_input_v1`) negotiated, `Session.SendRunningInput` sends a `user` message with an `input_id` to the running turn without starting a new one. The runtime adds it before the next model request and acknowledges it with the new `system/input_consumed` message (`SystemMessage.InputConsumed`). Input not acknowledged before the turn's result was not consumed and is discarded by the runtime; the host keeps it for redelivery. nxs is offered the capability during initialization; Claude Code does not advertise it.
- Add first-class child-process environment isolation (`Options.EnvInheritance` with `EnvInheritDefault` / `EnvInheritMinimal` / `EnvInheritNone` and `Options.UnsetEnv` via `WithEnvInheritance` / `WithUnsetEnv` / `AddUnsetEnv`) and structured `initialize` configuration (`client.CapabilityRuntimeConfig` / `runtime_config_v1` with `Options.RuntimeConfig` / `WithRuntimeConfig`). Both are reflected in `OptionsFingerprint` (`ProcessEnv`, `RestartSensitive`, `Launch`) and `RuntimeLaunchSnapshot` (`EnvInheritance`, `EmptyEnvKeys`, `UnsetEnvKeys`).
- Add zero-dependency W3C Trace Context propagation (`Options.TraceContext` / `WithTraceContext`) while scrubbing stale ambient `TRACEPARENT`/`TRACESTATE` from inherited host environments, `OutboundMessageOptions.ClientComposed` + `Options.Runtime.VerbatimPrompts` (`WithVerbatimPrompts`) to stamp `client_composed: true` on host-composed prompts, `ShadowedPermissionTools` lint + `permission_handler_shadowed` connect diagnostic, and bounded one-shot run-end coordination (`Options.Runtime.RunEndCeiling` / `WithRunEndCeiling`) honoring in-flight background tasks and `session_state_changed`.

### Changed

- Clean up runtime launch diagnostics and default env injection: separate non-empty `EnvKeys` from `EmptyEnvKeys` and `UnsetEnvKeys` in `RuntimeLaunchSnapshot`, redact sensitive CLI flag values (`--system-prompt*`, `--append-system-prompt*`, `--settings`, `--mcp-config`, `--json-schema`, `--add-dir`, `--debug-file`) in both `RuntimeLaunchSnapshot` and `process_start` diagnostics, include `stderr_tail` in supervised `process_exit` diagnostics, scrub default `nxs` debug env vars via `UnsetEnv` instead of injecting empty-string placeholders, and stop forcing `CLAUDE_CONFIG_DIR` for `RuntimeNXS` when unrequested.
- Stop injecting `NEXUS_API_CLEAR_TOOL_RESULTS`, `NEXUS_API_CLEAR_TOOL_USES` and `NEXUS_API_LOCAL_CLEAR_TOOL_HISTORY` for `RuntimeNXS`; nxs now owns these defaults, and older nxs versions without them are no longer supported. `RuntimeConfig.Clone` uses a JSON round trip, and launch snapshots share the `process_start` argument redaction list.
- Optimize stream-json decoding, transport reading, and session history hot paths while bounding memory growth: short-circuit nil/scalar values in `jsonvalue.AnyMap`, remove redundant per-block and hook payload deep copies, use 64 KiB `bufio.Reader` with zero-copy fast-path line reads and bounded stderr line reading, cap `tools.NewHostCommandTool` stdout/stderr buffers, clear hook callback state on reconnect, read targeted `InitializationResult` slices without full-struct cloning, and paginate `GetSessionMessages` with early stop and direct `<sessionID>.jsonl` lookup.
- Clean up dead code, unused `golang.org/x/text` dependency, and the obsolete `docs/history/desktop-sandbox-drafts-2026-09-27/` archive; consolidate the 16 nxs sandbox sub-contracts into a single declarative spec table; add missing package `doc.go` files; synchronize `README.md`, `README_zh.md`, and `docs/runtime-contract*.md`; and add `gofmt`, `go vet`, and `go mod tidy -diff` gates to CI.

### Fixed

- Fix `resultErrorText` precedence so error results with `subtype: "success"` surface `result` text (or `"unknown error"`) instead of reporting `"success"`.
- Bind dash-leading CLI option values with `--flag=value` and validate `ExtraArgs` / `ExtraBoolArgs` flag names to prevent argument injection.
- Require runtime restart in `Session.Reconfigure` when `RuntimeConfig` (`RestartReasonRuntimeConfigChanged`), `EnvInheritance`, `UnsetEnv`, or `TraceContext` (`RestartReasonProcessEnvChanged`) changes.
- Report the intended output-limit error in `nxs.RuntimeInspector.SandboxStatus` when `--sandbox-status` output exceeds 16 KiB instead of masking it behind the generic unavailable error.
- Fix `ProcessManager` `WriteJSON` + `Close` deadlock on full stdin pipes, synchronize `Start`/`Close`/`Wait`/`ReadJSON` so `Wait` does not truncate buffered stdout, preserve `*ProcessCleanupError` and caller cancellation across kill failures and version probes, detect `--settings=<value>` overrides, and scrub `_PRIVATE_KEY`/`SSH_AUTH_SOCK` from CLI probes.
- Harden `DirectConnectManager`: raise WebSocket read limit to match `MaxBufferSize` (default 1 MiB), synchronize `Start`/`Close` against closed-channel races, persist `Close` errors across repeated calls, escape session IDs and bound `DELETE` / write / error-body timeouts, flush trailing partial JSON on EOF, and surface JSON decode errors.
- Fix platform process-scope & supervision lifecycle bugs: query Windows Job Object `ActiveProcesses` via `QueryInformationJobObject`, filter macOS `kern.proc.all` by current UID and stop Unix cleanup early on `EPERM`, distinguish exited/zombie processes from `EACCES` and retry `ENOBUFS` in macOS `processscope`, gate `supervision` `Finish` evidence on successful `Register`, give `Host.Finish` its own timeout budget, retry transient `launchctl bootout`, still reap live coalitions on `Recover` revoke failure, and stop wrapping benign `ErrObservationStopped` as `*ProcessCleanupError`.
- Make `Options.normalized()` pure (deep-cloning caller maps/presets and deferring process arg-file materialization to transport creation) so `Reconfigure`, `OptionsFingerprint`, and `RuntimeLaunchSnapshot` retain MCP server definitions without disk side effects, and refresh arg-file mtime on reuse.
- Fix `client` session concurrency and lifecycle bugs: allocate a fresh per-connection stream generation on reconnect without mutating live `sync.Once`/channels or double-wrapping stderr callbacks, guard `runner.options`/`streams`/`transport` access, cancel in-flight control callbacks and unblock pending control requests on disconnect, preserve `nextTurnContext` when send preconditions fail, avoid `ReceiveResponse` goroutine leaks on full buffers, and wait for teardown with `context.WithoutCancel` on `Connect`/`Query`/`Prompt` failures.
- Forward `AcceptFeedback` and cloned `ContentBlocks` on permission decisions, harden Claude native sandbox/restricted validation against `=` args and runtime `ModeBypassPermissions` escalation, keep empty non-terminal `task_updated`/`structured_output` statuses as progress, reject NaN/Inf and non-numeric values in strict integer coercion, enforce directory filtering in `findSessionRecord`, guard recursive schemas and nil MCP `content`, and clean up Unix process groups in `tools.NewHostCommandTool`.

## [0.3.0] - 2026-11-24

### Changed

- **Breaking:** `protocol.ToolResultBlock.Content` is now the decoded content (`any`, shared with `RawPayload()["content"]`, read-only) instead of a pre-encoded `json.RawMessage`, matching the outbound `ToolResultContent.Content`. Decoding a message no longer marshals every tool result body: a 256 KiB tool result now decodes in about 0.9 µs with 1 KB allocated, down from about 535 µs and 420 KB. `ContentString()` returns string content directly, `DecodeContent()` encodes only when called, and the new `ContentJSON()` returns the JSON bytes on demand. Blocks built by hand may still set `Content` to a `json.RawMessage`. The stream-json wire format is unchanged.

## [0.2.10] - 2026-11-18

### Fixed

- Expose the optional run generation and status on task message acknowledgements and decode `run_generation` on both `task_updated` and `task_notification`, so hosts can match late terminal events to the correct run.

- Separate session cleanup from execution failure: `Session.Close` still waits for transport exit and the read loop, but confirmed nonzero process exits and prior read errors no longer report cleanup failure. `Wait` retains execution diagnostics; nonzero cleanup helpers, descendant cleanup failures and opaque transport errors remain errors across repeated closes.

- Ignore zombie processes when checking a runtime session for leftover descendants on Linux and macOS. A killed descendant whose orphan reaper (for example a container PID 1) does not wait on it no longer turns a successful cleanup into `still has descendants after cleanup` and keeps the session closing.

## [0.2.7] - 2026-11-04

- Align the Bridge release with Nexus and nxs v0.2.7, including capability-negotiated sandbox controls and supervised runtime lifecycle support from v0.1.35.
- This coordinated version retains the existing control wire and capability negotiation.

## [0.1.35] - 2026-10-20

### Changed

- Bind/connect macOS bootstrap sockets relative to their original parent directory handle on a dedicated native thread. Long state-root paths no longer require a short alias or shared temporary socket. Keep the process working directory unchanged, retain host-owned unlink semantics, and fail when thread-local cwd support is unavailable. Native long-path launch and cleanup tests pass on the current arm64 host; supported-version acceptance remains separate.

### Added

- Add explicit recovery from a trusted persisted launch registration. Validate observer and original identity before revoking the job, require exact collection-retirement evidence, and leave failed recovery unresolved. A changed boot never authorizes revoking a new same-name job. Native tests recover a running launch after its original host exits without cleanup; host lifecycle exclusion and product recovery wiring remain the caller’s responsibility.

### Added

- Opt-in `Options.ProcessSupervision` connects local stdio transport and all version/Claude admission probes to the macOS supervisor. Each launch requests a separate durable Host; failed admission never falls back to ordinary exec. Root exit, descendant retirement and repeated Close preserve cleanup errors. Interrupt uses the existing runtime control protocol rather than a bare PID signal. Custom/remote transports and user/signal overrides cannot combine with this option.


- Add an explicit macOS `supervision` launcher with durable host callbacks for intent reservation, protected job publication, exact registration, once-only release and final retirement. It observes root exit and independently reaps the coalition, including detached output holders. Native race tests cover stage failures, a lost release response, canceled close waiters and sticky finalization failure. Default client transport, Nexus database adaptation, restart recovery and App packaging remain separate integration work.

- Observe the authenticated macOS bootstrap root with kqueue before admission and preserve its exit status through in-place exec. Caller cancellation does not discard the shared observation; stopping the observer is not process-exit evidence. Native fixtures independently verify root exit and surviving detached descendants. The observer remains internal and is not yet wired into default transport.

- Add a macOS bootstrap helper that authenticates the fixed host audit identity, receives a bounded launch request and three directional standard pipes, then replaces itself with the runtime using an explicit environment. Native tests verify admission failure, exec identity, streams, control socket closure and exit status. Reject excess descriptors without retaining pipe writers. Host launchd orchestration, durable registration, transport integration and product packaging remain pending.

- Bind internal macOS process-scope registration to the Unix control connection kernel audit identity. Reject mismatched PID versions and closed connections before admission; the native fixture now waits for registration before release over the connection. Launcher/job authentication and product integration remain pending.

- Add an internal macOS process-scope component with boot/coalition registration, audit-token termination and kernel retirement evidence. Native tests cover detached descendants, restoration and an unaffected control process. This component is not wired into transport or scratch recovery; missing native APIs fail unavailable, including the unresolved macOS 14.0 compatibility path.

- Add `RequireMCPStdio` and `CapabilitySandboxMCPStdio` for confined macOS stdio services. Require explicit configuration, confirm the capability before prompts, and include changes in runtime replacement.

- Add independent `RequireMCPHelpers` negotiation for confined macOS authentication commands. Require mandatory sandboxing and explicit MCP configuration, confirm support before prompts, and replace the runtime when the requirement changes. Stdio and detached-descendant cleanup remain outside this capability.

- Add `RequireMCPNetwork` and `CapabilitySandboxMCPNetwork` for explicit HTTP/SSE endpoint confinement. Validate strict configuration before startup, negotiate the independent capability before prompts, and replace the process when the requirement changes.

- Create Windows runtime and CLI probe processes suspended, assign their kill-on-close Job before resuming the initial thread, and reject ambiguous thread ownership or resume failures. Native tests cover immediate descendants, cancellation with inherited pipes and host termination. Bound probe pipe waits and apply the same cleanup and scrubbed environment to version checks. A host crash before Job assignment can still leave a suspended process; atomic creation and host resource recovery remain separate acceptance work.

- Add `RequireMediaNetwork` and `CapabilitySandboxMediaNetwork` to require nxs remote-image network admission and URL materialization before task writes. Missing command/file/media prerequisites fail before startup, old runtimes are rejected, and requirement changes replace the process. This is independent of Claude, model Provider transport, and external MCP egress.

- Consolidate sandbox development on `codex/desktop-sandbox-approvals` and
  preserve the unfinished receipt-store experiment in
  [a non-executable history archive](docs/history/desktop-sandbox-drafts-2026-09-27/README.md).
  The draft is not a public API and is not part of the runtime contract.

- Before a required Claude native sandbox session starts, probe the exact resolved CLI with the generated `--settings` JSON and `--help`, using a scrubbed environment and bounded output/time. Reject CLIs that do not accept the settings entry point; this remains a launch-contract check and does not claim that Claude's OS sandbox has enforced a command.

- Add a typed `RequireClaudeNativeSandbox` contract for Claude Code. The Bridge
  now requires generated `sandbox.enabled=true`, `failIfUnavailable=true`, and
  `allowUnsandboxedCommands=false` settings before starting the stream-json
  process, while preserving Claude's Bash/build tools. This is separate from
  the older `--restricted` tool-removal mode and from nxs capabilities; actual
  native OS enforcement still requires runtime evidence on each supported
  platform.

- Probe the exact resolved Claude CLI with `--restricted --help` before admitting
  a restricted stream-json session. Require a successful exit and an advertised
  flag, bound probe output/time, and scrub common Provider/proxy secret variables
  from the probe environment. This is still a CLI launch-contract check, not
  evidence of Claude's complete OS, Provider, network, or SDK IO isolation.

- Add the typed `SandboxSettings.RequireClaudeRestricted` and `CapabilityClaudeRestricted` contract. Claude Code receives exactly one `--restricted` launch flag; nxs `required_sandbox_v1` is not reused, Full Access needs no contract, and invalid runtime/bypass/untyped flag combinations fail closed. This proves only Bridge argument admission; Claude CLI version, OS enforcement and complete SDK IO isolation remain separate acceptance work.

- Establish a Windows per-runtime Job Object with `KILL_ON_JOB_CLOSE` before session admission, wait for it to become empty during cleanup, and reject startup if the descendant boundary cannot be created or assigned. Host signal handlers remain an additional boundary; clean-host Windows acceptance and durable scratch recovery are still separate evidence.

- Add host-only `RequireSettingsWrites` and `CapabilitySandboxSettingsWrites`. Require the command, file-tool, settings-read and independent nxs settings-write acknowledgements before task admission; keep the requirement out of ordinary settings, include it in restart fingerprints, and reject Claude or older nxs runtimes without sending a task. The current contract covers the macOS nxs Config and permission persistence boundary, not cross-process CAS, multi-document atomicity, directory fsync, durable receipts or restart reconciliation.

- Add host-only `RequireSettingsFiles` and `CapabilitySandboxSettingsFiles`. Require separate nxs acknowledgement of confined ordinary settings reads and checked snapshots before task admission; replace the process when the requirement changes. This does not claim credential separation or atomic settings persistence.

- Add host-only `RequireManagedPolicy` and `CapabilitySandboxManagedPolicy`. Require separate nxs acknowledgement of fixed managed-policy sources and integrity checks before task writes; replace the process when the requirement changes. Ordinary configuration, credentials and persistence remain separate contracts.

- Require a separate nxs `sandbox_project_files_v1` acknowledgement for project definitions and hook-setting reads. Keep the requirement host-only, reject old runtimes before task writes, and replace the process when it changes.


### Added

- Add host-only `RequireContextFiles` and `CapabilitySandboxContextFiles` for startup/dynamic instructions and compact file reads. Require independent nxs acknowledgement before every task write; preserve process replacement and reject older runtimes. Global configuration, background IO and Claude adaptation remain separate.

- Add host-only `RequireSkillFiles` and `CapabilitySandboxSkillFiles` for nxs Skill discovery, bodies, Git ignore queries and memory-availability settings. Require separate Skill, command and file acknowledgements before tasks; changed requirements replace the process. Startup settings, hooks, background IO and Claude native adaptation remain separate contracts.

- Add `RequireMediaFiles` and `CapabilitySandboxMediaFiles` for local image reads in nxs ViewImage and model preprocessing. Require the separate media, command and file acknowledgements before task writes, reject contradictory options before transport startup, and replace the process when the requirement changes. This does not claim remote media network confinement or Claude support.

- Add host-only `RequireSearchTools` and `CapabilitySandboxSearchTools` for nxs Glob/Grep confinement. Require separate search, file and command acknowledgements before task writes; reject contradictory settings before transport, and replace the process when this requirement changes. Claude native sandbox adaptation remains independent.

- Add host-only `SandboxSettings.Resources`, independent `sandbox_resources_v1` admission and the typed initialize resource policy. Require command and file acknowledgement as well; reject contradictory scopes before transport and require process replacement for resource changes. Scratch ownership and platform enforcement remain runtime/host responsibilities.

- Add `SandboxSettings.RequireFileTools` and `CapabilitySandboxFileTools` for native nxs Read/Write/Edit confinement. Missing file capability rejects initialization and all task writes independently of command sandbox support; ordinary settings do not carry this requirement.

- Add bounded `RuntimeInspector.SandboxStatus` queries against the explicitly configured nxs, preserving unknown results and independent runtime-path availability.

- Preserve one-connection sandbox network approval boundaries through the permission transport.

### Changed

- Return typed process cleanup failures through Wait, forced shutdown and repeated Close. Reject failed process observations or residual Unix session members; the session sweep does not cover detached sessions or prove scratch reclamation.

- Finish cleanup for sessions rejected before transport startup without waiting for a read loop that was never started; retain transport exit and active-read-loop fences.

- Preserve typed sandbox-escape approval boundaries and reject unknown classifications before invoking host approval callbacks.

- Wait for transport/process exit after Close, including failed termination attempts, before releasing the session cleanup fence. Preserve both termination and exit diagnostics.
- Return sandbox_policy_changed before applying any hot controls when Sandbox configuration changes; require process replacement instead of silently saving an unapplied policy.
- Block concurrent raw, user and internal continuation messages until the required sandbox capability has been acknowledged for the current connection.
- Negotiate opt-in required sandbox execution before sending tasks; reject unsupported runtimes and missing nxs acknowledgement instead of silently ignoring the requirement.

### Fixed

- Preserve runtime MCP tool-use metadata in SDK-hosted tool callbacks instead of discarding it.

## [0.1.33] - 2026-09-10

### Added

- Added capability-negotiated subagent control with active parent MCP identity and cancellation over the existing control transport.
- Added automatic permission review negotiation and structured review evidence on human approval requests.

### Changed

- Integrated Claude Code native automatic permission mode with explicit runtime confirmation on connection and mode changes, preserving errors and rejecting silent downgrades.


## [0.1.32] - 2026-09-04

### Added

- Added a per-message option for skipping native AutoMemory extraction without disabling the turn's tools or other memory maintenance.

## [0.1.31] - 2026-08-31

### Fixed

- Resolved Claude Code resumes to the existing shared transcript JSONL so NXS and Claude runtime switches keep the same session outside Claude's current project directory.
- Normalized internal-context blocks into a deterministic order; nxs keeps them in non-persistent live history, while Claude Code receives them through its native `UserPromptSubmit` hook attachment path.

## [0.1.30] - 2026-08-24

### Added

- Added capability-negotiated per-message execution policies for disabling runtime tools and bounding output tokens.
- Added host-assigned outbound message UUIDs so speculative turns can be removed from runtime history before commit.

## [0.1.29] - 2026-08-19

### Added

- Added a capability-negotiated `ForkSession` constructor for creating an independent runtime session at an exact completed message boundary.

### Fixed

- Preserved empty successful control responses as JSON objects so no-op Claude Code hooks pass callback validation.
- Allowed hosts with isolated runtime identities to provide the trusted process-signal boundary used by interrupt, shutdown, and descendant cleanup.

### Changed

- Removed transitional tool, error, and agent-definition compatibility APIs; callers now use the canonical typed-tool, structured-error, and `agent.Definition` surfaces.
- Reworked the public documentation around an executable quick start, the open-source bridge boundary, runtime capability negotiation, and the separately distributed closed-source `nxs` executable.

## [0.1.28] - 2026-08-10

### Added

- Added provider-neutral runtime lifecycle projection for tool and subagent runs, allowing hosts to build durable execution graphs without model-authored status calls.

### Fixed

- Normalized native Agent progress and structured completion attachments into the same Subagent runtime lifecycle used by typed task events, preserving exact launch ToolUse and task identity without copying prompts or outputs.
- Prevented process-launched runtimes from exposing generated or inline MCP configuration credentials in process arguments by materializing the configuration in permission-restricted argument files on every supported OS.

## [0.1.27] - 2026-08-05

### Added

- Added structured permission denial error codes across control responses and tool-result messages, including bridge-side correlation for runtimes that do not echo the optional field.

## [0.1.26] - 2026-08-03

### Fixed

- Terminated runtime-owned descendant processes when an `nxs` or Claude Code process exits unexpectedly on macOS or Linux.

## [0.1.25] - 2026-08-01

### Added

- Added an optional `recall_query` message field so hosts can provide native runtimes with the user's unwrapped memory-recall intent.

### Fixed

- Secured Windows runtime startup across batch and PowerShell shims, case-insensitive environment overrides, argument forwarding, and version checks.
- Preserved Windows sessions when users interrupt an active turn by routing stop requests through the runtime control protocol.
- Bounded transport shutdown and message draining, isolated close generations, and prevented blocked disconnects from racing later reconnects.

## [0.1.24] - 2026-07-31

### Added

- Added `Session.Control().ClearNextTurnContext` so hosts can send atomic Slash text without
  leaking pending internal context from an interrupted turn into a later message.

### Fixed

- Added Claude Code's required headless `--print` flag when launching a `stream-json`
  process, allowing initialization and Slash command execution to complete on current releases.

## [0.1.23] - 2026-07-29

### Changed

- Clarified `SupportedCommands` against the runtime initialization contract: the runtime owns headless dispatchability, while the current product-facing projection uses the canonical name, description, and argument hint.

## [0.1.22] - 2026-07-29

### Changed

- Exposed runtime attachment messages through a typed protocol surface while preserving their complete payload for host projections.
- Added an explicit disabled-Skill runtime signal so Agent-level Skill switches remain effective during dynamic project Skill discovery.

## [0.1.21] - 2026-07-23

### Changed

- Restart active nxs and Claude sessions when their Skill allowlist, setting sources, or additional discovery roots change, so Agent Skill installation takes effect without retaining stale runtime configuration.
- Exposed the terminal runtime fast-mode state on parsed result messages for host-side projection.
- Added stable and dynamic system-prompt append fields to the `nxs` initialize wire while flattening them for Claude Code process runtimes.
- Decoded the canonical `nxs` message fields and Claude Code's public mixed-case fields into one typed message surface without applying a global casing transform.

### Fixed

- Classified Claude Code `error_*` results and `success` results carrying `is_error: true` by their effective terminal outcome.

## [0.1.20] - 2026-07-19

### Added

- Added `Session.Control().UpdateEnvironment` for hot-applying environment-backed configuration to active `nxs` sessions without restarting them.
- Added regression coverage for OpenAI Responses and Azure provider environment variables across initial `nxs` process launch and live `update_environment_variables` reconfiguration.
- Added an opt-in real-process test that hot-switches a local `nxs` from Chat Completions to Responses and verifies the upstream `/v1/responses` request.
- Added negotiated `hook_response_ack_v1` support and `hook.Output.OnApplied` so hosts can commit queued input only after a runtime has applied the hook response.
- Completed sandbox policy forwarding with platform gates, denied domains, Mach lookup, Apple Events, managed-policy fields, and explicit Git-config policy.

### Changed

- Aligned control and persisted session metadata with Claude Code's exact mixed wire schema, removing the duplicate casing codec and legacy snake_case fallback.

### Changed

- Clarified that the bridge remains provider-neutral: it forwards `NEXUS_OPENAI_PROTOCOL=responses` and OpenAI provider variables, while `nxs` owns endpoint normalization, request translation, streaming, cache accounting, and Azure compatibility.

## [0.1.19] - 2026-07-13

### Added

- Added in-process MCP capability negotiation so hosts can expose product-owned tools without coupling them to a runtime kernel.
- Added native `nxs` AutoDream controls and typed `system/memory_saved` events for observable memory maintenance.
- Added explicit subagent task capabilities and typed child-session metadata for observation, stopping, and native thread continuation.

### Changed

- Moved durable scheduling ownership to host products and removed the legacy scheduled-task observer.
- Removed obsolete plugin controls and teammate idle hooks from the public bridge surface.

### Fixed

- Forwarded canceled control request IDs to runtimes so long-running native maintenance can stop with its caller context.
- Preserved recent runtime stderr output on process exit errors and diagnostics so hosts can surface native runtime panic details.
- Kept Claude Code `stop_task.task_id` in the snake-case wire shape accepted by the current CLI.

## [0.1.18] - 2026-07-08

### Changed

- Moved shared agent definition types into the public `agent` package and aligned bridge runtime options with the updated agent definition surface.

## [0.1.17] - 2026-07-05

### Fixed

- Forwarded interrupt reasons through bridge client control requests so hosts can distinguish user stops, aborts, and other cancellation paths.
- Refined runtime command resolver test coverage while preserving the existing command resolution behavior.

## [0.1.16] - 2026-07-04

### Fixed

- Set `NEXUS` as the runtime entrypoint for `nxs` sessions.
- Isolated entrypoint environment propagation so bridge-managed process launches do not leak runtime hints across entrypoints.

## [0.1.15] - 2026-06-29

### Added

- Added forward-compatible parsing for Claude Agent SDK `system/task_updated` events while preserving unknown SDK message wire types.
- Added `Session.Control().SendTaskMessage` for queueing follow-up messages to running native subagent tasks.

### Fixed

- Included recent runtime stderr diagnostics in startup timeout errors so hosts can surface provider overloads instead of bare context deadlines.
- Forwarded runtime API retry attempts as structured `system/api_retry` messages.
- Stopped defaulting `RuntimeNXS` launches to `NEXUS_PROMPT_CACHE_1H_ELIGIBLE=1`; hosts must now pass explicit prompt-cache eligibility to enable 1h TTL writes.
- Stopped defaulting `RuntimeNXS` launches to `NEXUS_CACHED_MICROCOMPACT=1`; hosts must now opt in before native cache-editing payloads are sent.

## [0.1.12] - 2026-06-18

### Added

- Added `tools.NewHostCommandTool` so bridge-owned MCP servers can expose explicit host command tools for capabilities removed from SDK-core env-command fallbacks.
- Added bridge-owned scheduled task observer helpers: `client.WatchScheduledTasks` and `client.BuildMissedTaskNotification`.

## [0.1.11] - 2026-06-10

### Changed

- Changed the default runtime to `RuntimeNXS` while keeping Claude Code available through explicit `RuntimeClaude` configuration.
- Unified Claude-compatible transcript project hashing and config root propagation for Nexus native runtime sessions.

### Fixed

- Fixed `RuntimeNXS` command resolution so hosts must provide an explicit `NEXUS_NXS_COMMAND_PATH` or `WithCLIPath` value instead of relying on runtime downloads, app-root scans, or `PATH` fallback.

## [0.1.10] - 2026-06-09

### Fixed

- Fixed Windows process launch options for `RuntimeNXS` sessions that use SDK-hosted MCP servers, preserving the in-memory SDK MCP registry after MCP config arg-file materialization.
- Fixed Windows process command discovery for npm-installed Claude Code shims such as `claude.cmd`.
- Fixed Claude Code 2.x session startup by allowing the first user message to trigger `system init` when the initialize control response does not include a session id.
- Fixed process close/wait teardown so inherited stderr pipes cannot block session cleanup.
- Fixed `nxs` runtime inspector executability checks when tests override the target platform on Windows hosts.

## [0.1.9] - 2026-06-08

### Added

- Added runtime launch snapshots, option fingerprints, and hot reconfiguration support so hosts can inspect and update active runtime sessions without leaking secrets.
- Added the `runtimes/nxs` runtime inspector API for checking packaged, environment-provided, and cached `nxs` executables before triggering downloads.

### Changed

- Moved process runtime command resolution, launch argument construction, and runtime restart decisions into the bridge client layer.

## [0.1.8] - 2026-06-06

### Changed

- Ignored macOS `.DS_Store` metadata files in the repository.

## [0.1.7] - 2026-06-05

### Changed

- Changed the default `RuntimeNXS` resolver to read the `nxs-stable` runtime channel and choose the newest runtime compatible with the linked bridge module version.
- Kept explicit runtime release and manifest overrides available for hosts that need to pin a specific `nxs` runtime.

## [0.1.6] - 2026-06-05

### Changed

- Updated the default `RuntimeNXS` release manifest to `nxs-v0.1.2`.

### Fixed

- Fixed `RuntimeNXS` command resolution so release-backed runtime download/cache failures surface as explicit resolver errors instead of silently falling back to a bare `nxs` command in `PATH`.

## [0.1.5] - 2026-06-04

### Added

- Added `client.NewOptions().WithRuntime(client.RuntimeNXS)` so development hosts can run the native Nexus runtime without depending on the private Go SDK checkout.
- Added a release-backed `nxs` runtime resolver that downloads platform assets from a bridge runtime release manifest, verifies SHA-256, and caches the executable locally.

## [0.1.4] - 2026-06-02

### Changed

- Documented `client.NewOptions().WithCLIPath("nxs")` as the supported way to run the Go-native Nexus runtime executable while keeping default Claude Code command discovery unchanged.

### Fixed

- Fixed process transport teardown so inherited stderr pipes and failed control response writes cannot leave SDK sessions stuck after hook callback stream closure.

## [0.1.3] - 2026-06-01

### Added

- Runtime primitives for long-running host features: typed token usage helpers, terminal result classification, outbound send options, capability detection, and structured stream-close errors.
- Additive session APIs for meta/synthetic outbound messages via `SendWithOptions` and `SendMessageWithOptions`.
- `SetNextTurnContext` now binds runtime-owned context to the next user message as a Claude Code `<system-reminder>` block instead of forcing hosts to prepend their own fallback text.

## [0.1.2] - 2026-05-30

### Changed

- Added `client.ErrAborted` as the Go sentinel equivalent of the official SDK `AbortError`; cancellation and interrupt paths keep `context.Canceled` discoverable through `errors.Is`.
- Added `client.SessionMutationOptions` and changed `RenameSession` / `TagSession` to use it instead of lookup options, matching the native Go SDK API shape.

## [0.1.1] - 2026-05-29

### Changed

- Moved public agent definitions and runtime control result types out of `protocol`: agent definitions and control results now belong to `client`, while MCP status and set-servers results belong to `mcp`.
- Kept runtime initialization, slash command, model, agent, and account snapshots internal to the bridge client lifecycle instead of exporting them as protocol API.
- Exposed runtime initialization snapshots, supported commands/models/agents, account info, task stop, flag settings, streaming input, and MCP reconnect/toggle through `client.Session` capability objects.
- Moved SDK MCP server and typed tool builders fully into `tools`; `mcp` now only carries MCP server configuration, status models, and the SDK server interface.
- Added official-style process options for explicit runtime executable wiring, fixed session IDs, resume-at-message, sandbox inline settings, structured settings, debug/debug-file, load timeout aliases, and built-in tool configuration validation.
- Replaced the old execution selector layer with official-style transport configuration: `WithCLIPath`, `WithTransport`, and `WithDirectConnect`. Error types now use `CLINotFoundError`, `CLIConnectionError`, `ProcessError`, and `CLIJSONDecodeError`.
- Reorganized `client` internals so public session facades, active session lifecycle, control RPC, session history, transport config, and option resolution each live in focused files.
- Narrowed public protocol message models to official SDK-facing messages while keeping task progress and notification messages strongly typed; bridge-private stream markers now remain available through raw payloads without becoming exported API.
- Removed host adapter and product callback types from the public `tools` package so it only represents SDK-hosted custom tools and SDK MCP helpers.
- Removed the unsupported WebSocket MCP config from the public bridge API; supported server config types are stdio, SSE, HTTP, and SDK-hosted servers.
- Aligned public hook event constants with the installed official SDK hook table, including `PostCompact`, `TaskCreated`, `Elicitation`, `ElicitationResult`, `InstructionsLoaded`, `CwdChanged`, and `FileChanged`, while dropping non-public bridge-specific event constants.

## [0.1.0] - 2026-05-15

Initial public release of the Nexus Agent SDK Bridge for Go.

### Added

- Go client API for one-shot queries, streaming sessions, session resume, and runtime control.
- Transport configuration for local process, direct-connect, and host-provided transports.
- Protocol models for streamed messages, content blocks, control operations, and structured results.
- MCP configuration helpers and in-process SDK MCP server support.
- Go-native custom tool definitions, permission handling, hook callbacks, diagnostics, and host integration callbacks.
- Tag-based GitHub Release workflow with changelog-driven release notes.

### Notes

- Releases are versioned as Go module tags, with a source archive and checksum attached to GitHub Release.
- The bridge package focuses on host-facing SDK integration; Nexus native runtime internals remain outside this module.
