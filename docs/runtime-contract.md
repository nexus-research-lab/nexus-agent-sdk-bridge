# Runtime Contract

This document defines the bridge-side contract between a Go host and a runtime subprocess (`nxs` or Claude Code). Full Go API types live in package GoDoc; internal `nxs` implementation mechanics belong to the `nxs` repository, not this bridge.

## 1. Boundary & Compatibility

- Public packages (`client`, `protocol`, `supervision`, `runtimes/nxs`, `agent`, `hook`, `permission`, `mcp`, `tools`) are the supported API. `internal/*` is unsupported.
- Hosts own trust, executable selection (`NEXUS_NXS_COMMAND_PATH` / `WithCLIPath`), cross-UID PID validation (`WithProcessSignalHandler`), and product authorization. Bridge never enforces OS sandboxing or calls model providers.
- Every optional runtime control is gated by a public `Capability` checked via `Session.Supports(...)`. Never branch on runtime name in host code.
- Wire schema preserves Claude Code's native mixed-casing field-by-field; never normalize keys globally.

## 2. Process Lifecycle & Cleanup Non-Claims

- `Close`/`Disconnect` waits for transport close, child exit, and read-loop shutdown, surfacing cleanup failures via `ProcessCleanupError` across `Wait` and repeated `Close` calls.
- Unix session cleanup does not prove detached descendants or external host leases were reclaimed.
- Windows runtime and probe processes launch `CREATE_SUSPENDED`, bind a kill-on-close Job object, and resume only after bind succeeds. A host crash before Job bind can still leave a suspended process; creation and binding are not atomic.
- Explicit macOS process supervision (`Options.ProcessSupervision` / `supervision`) allocates an isolated host per session and per CLI probe, never falls back to plain exec on failure, and `supervision.Recover` only consumes trusted persistent registrations after boot-identity verification without replaying tasks.

## 3. Control Capabilities

| Capability | Wire / Protocol Capability | Bridge Contract |
| --- | --- | --- |
| `CapabilitySubagentControl` | `subagent_control_v1` | Active parent MCP identity at request root; bridge never runs an execution loop. |
| `CapabilityMessageExecutionPolicy` | `message_execution_policy_v1` | Carries single-message tool-access, output budget, and skip-auto-memory policy; bridge rejects restricted messages if unnegotiated. |
| `CapabilityRunningInput` | `running_input_v1` | Streams input with `input_id` while running; `input_consumed` is the sole consumption fact (unacknowledged before result = unconsumed). |
| `CapabilityInternalContext` | `SetNextTurnContext` | Deterministic ordering (priority desc → name → content → metadata). Delivered as hidden live-history reminder on `nxs` and via `UserPromptSubmit` `additionalContext` on Claude Code. |
| `CapabilityAutoReview` | `auto_review_v1` (nxs) / `set_permission_mode` (Claude) | `nxs` requires negotiated `auto_review_v1`; Claude requires explicit `mode=auto` confirmation. Bridge never runs a review model. |
| `CapabilityAutoDream` | `try_autodream` (nxs only) | Host triggers wakeup; runtime decides execution. Context cancellation propagates with the same `request_id`. |
| `CapabilityUpdateEnvironment` | `update_environment_variables` (nxs only) | Updates runtime process env map after connect; gated by `CapabilityUpdateEnvironment`. |
| `CapabilityRuntimeConfig` | `runtime_config_v1` (nxs only) | Structured non-sensitive runtime config sent in `initialize`. |
| `CapabilityHookResponseAck` | `hook_response_ack_v1` | Reliable hook response acknowledgement. |
| `CapabilitySessionFork` | `ForkSession` | Assigns an independent session ID on fork. |

## 4. Sandbox Contracts

### 4.1 `nxs` Sandbox Sub-Capabilities

Single source of truth: `nxsSandboxCapabilitySpecs` in `client/sandbox.go` (enforced by `TestSandboxSettingsSingleSourceOfTruth`). Every entry below is negotiated via `initialize`, fails closed before sending messages if unconfirmed, rejects `RuntimeClaude`, changes `OptionsFingerprint().SandboxContract`, and requires process replacement on change. All sub-capabilities except top-level `RequireSandbox` are excluded from `settings["sandbox"]` (`json:"-"`).

| `SandboxSettings` Field | Capability | Protocol Capability | Prerequisites |
| --- | --- | --- | --- |
| `RequireSandbox` | `CapabilityRequiredSandbox` | `required_sandbox_v1` | `RuntimeNXS` |
| `RequireFileTools` | `CapabilitySandboxFileTools` | `sandbox_file_tools_v1` | `RequireSandbox` |
| `RequireSearchTools` | `CapabilitySandboxSearchTools` | `sandbox_search_tools_v1` | `RequireSandbox`, `RequireFileTools` |
| `RequireMediaFiles` | `CapabilitySandboxMediaFiles` | `sandbox_media_files_v1` | `RequireSandbox`, `RequireFileTools` |
| `RequireMediaNetwork` | `CapabilitySandboxMediaNetwork` | `sandbox_media_network_v1` | `RequireSandbox`, `RequireFileTools`, `RequireMediaFiles` |
| `RequireMCPNetwork` | `CapabilitySandboxMCPNetwork` | `sandbox_mcp_network_v1` | `RequireSandbox`, `MCP.StrictConfig` |
| `RequireMCPHelpers` | `CapabilitySandboxMCPHelpers` | `sandbox_mcp_helpers_v1` | `RequireSandbox`, `MCP.StrictConfig` |
| `RequireMCPStdio` | `CapabilitySandboxMCPStdio` | `sandbox_mcp_stdio_v1` | `RequireSandbox`, `MCP.StrictConfig` |
| `RequireNotebookFiles` | `CapabilitySandboxNotebookFiles` | `sandbox_notebook_files_v1` | `RequireSandbox`, `RequireFileTools` |
| `RequireSkillFiles` | `CapabilitySandboxSkillFiles` | `sandbox_skill_files_v1` | `RequireSandbox`, `RequireFileTools` |
| `RequireContextFiles` | `CapabilitySandboxContextFiles` | `sandbox_context_files_v1` | `RequireSandbox`, `RequireFileTools` |
| `RequireProjectFiles` | `CapabilitySandboxProjectFiles` | `sandbox_project_files_v1` | `RequireSandbox`, `RequireFileTools` |
| `RequireManagedPolicy` | `CapabilitySandboxManagedPolicy` | `sandbox_managed_policy_v1` | `RequireSandbox`, `RequireFileTools` |
| `RequireSettingsFiles` | `CapabilitySandboxSettingsFiles` | `sandbox_settings_files_v1` | `RequireSandbox`, `RequireFileTools` |
| `RequireSettingsWrites` | `CapabilitySandboxSettingsWrites` | `sandbox_settings_writes_v1` | `RequireSandbox`, `RequireFileTools`, `RequireSettingsFiles` |
| `Resources` | `CapabilitySandboxResources` | `sandbox_resources_v1` | `RequireSandbox`, `RequireFileTools`, valid `SandboxResourcePolicy` |

### 4.2 Claude Code Sandbox Contracts

- `RequireClaudeNativeSandbox` (`CapabilityClaudeNativeSandbox`): installs Claude Code's native command sandbox settings (`json:"-"`). Independent of `nxs`'s `required_sandbox_v1`.
- `RequireClaudeRestricted` (`CapabilityClaudeRestricted`): launches Claude Code with `--restricted` (`json:"-"`). Not equivalent to `nxs` sandboxing and does not prove full SDK IO confinement.

## 5. Subagent Control & Managed Policy Integrity

- **Subagent control**: Only sent after `subagent_control_v1` negotiation with active parent MCP caller identity at request root; never substitutes for host authorization.
- **Managed policy integrity**: When `RequireManagedPolicy` is enabled, bridge negotiates `sandbox_managed_policy_v1` via `initialize`, fails closed if unconfirmed, and replaces the subprocess if toggled.
