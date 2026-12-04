# Runtime 契约

本文档定义 Go 宿主与 runtime 子进程（`nxs` 或 Claude Code）之间的 bridge 侧契约。完整 Go 类型见包 GoDoc；`nxs` 内部沙箱或审核实现归属 `nxs` 仓库，不在本仓库重复描述。

## 1. 边界与兼容性

- 公开包（`client`、`protocol`、`supervision`、`runtimes/nxs`、`agent`、`hook`、`permission`、`mcp`、`tools`）是唯一受支持 API；`internal/*` 不对外承诺稳定。
- 宿主拥有信任边界、可执行文件选择（`NEXUS_NXS_COMMAND_PATH` / `WithCLIPath`）、跨 UID PID 校验（`WithProcessSignalHandler`）和产品授权；bridge 不执行 OS 沙箱，也不调用模型 Provider。
- 所有可选 runtime 控制必须先定义公开 `Capability` 并通过 `Session.Supports(...)` 判断；宿主不得按 runtime 名称猜测能力。
- 线格式逐字段保留 Claude Code 原生 mixed-casing，禁止引入全局 snake/camel 转换层。

## 2. 进程生命周期与清理边界声明

- `Close`/`Disconnect` 等待传输关闭、子进程退出与读循环结束，并通过 `ProcessCleanupError` 在 `Wait` 与重复 `Close` 中保留清理失败。
- Unix session 清理不证明已脱离会话的后代进程或宿主外部资源租约已全部回收。
- Windows runtime 与 probe 进程均以 `CREATE_SUSPENDED` 创建，绑定 kill-on-close Job 后再恢复初始线程；绑定前宿主崩溃仍可能遗留挂起进程，不能宣称创建与绑定原子。
- macOS 显式进程监督（`Options.ProcessSupervision` / `supervision`）为每个正式会话与 CLI probe 分配独立 Host，失败不回退普通 exec；`supervision.Recover` 仅消费可信持久原登记，先校验 boot 身份再撤销/回收，不重放任务。

## 3. 控制能力矩阵

| 能力 | 协议标识 / 入口 | Bridge 契约 |
| --- | --- | --- |
| `CapabilitySubagentControl` | `subagent_control_v1` | 活跃父 MCP 身份置顶在请求根部；bridge 不实现执行循环。 |
| `CapabilityMessageExecutionPolicy` | `message_execution_policy_v1` | 单条消息的无工具、输出预算与跳过自动记忆策略；未协商时必须拒绝受限消息。 |
| `CapabilityRunningInput` | `running_input_v1` | 运行中携带 `input_id` 注入输入；`input_consumed` 是唯一消费事实（result 前未回执即未消费）。 |
| `CapabilityInternalContext` | `SetNextTurnContext` | 确定性排序（priority 降序 → name → content → metadata）；nxs 走隐藏 live-history reminder，Claude Code 走 `UserPromptSubmit` `additionalContext`。 |
| `CapabilityAutoReview` | `auto_review_v1`（nxs）/ `set_permission_mode`（Claude） | nxs 须协商 `auto_review_v1`；Claude 须确认返回 `mode=auto`。bridge 不执行审核模型。 |
| `CapabilityAutoDream` | `try_autodream`（仅 nxs） | 宿主触发唤醒，runtime 决定是否执行；context 取消携带同一 `request_id` 传播。 |
| `CapabilityUpdateEnvironment` | `update_environment_variables`（仅 nxs） | 连接后更新 runtime 环境变量，经 `CapabilityUpdateEnvironment` 守卫。 |
| `CapabilityRuntimeConfig` | `runtime_config_v1`（仅 nxs） | 通过 `initialize` 传递结构化非敏感运行配置。 |
| `CapabilityHookResponseAck` | `hook_response_ack_v1` | 可靠的 hook 响应回执。 |
| `CapabilitySessionFork` | `ForkSession` | 分叉会话时分配独立 session ID。 |

## 4. 沙箱契约

### 4.1 `nxs` 沙箱分项能力

唯一真相源：`client/sandbox.go` 的 `nxsSandboxCapabilitySpecs`（由 `TestSandboxSettingsSingleSourceOfTruth` 反射门禁）。以下每项均通过 `initialize` 独立协商、未确认即在发消息前 fail closed、拒绝 `RuntimeClaude`、改变 `OptionsFingerprint().SandboxContract` 并在变更时触发进程替换；除顶层 `RequireSandbox` 外均不进入普通 `settings["sandbox"]`（`json:"-"`）。

| `SandboxSettings` 字段 | 公开能力 | 协议能力 | 前置依赖 |
| --- | --- | --- | --- |
| `RequireSandbox` | `CapabilityRequiredSandbox` | `required_sandbox_v1` | `RuntimeNXS` |
| `RequireFileTools` | `CapabilitySandboxFileTools` | `sandbox_file_tools_v1` | `RequireSandbox` |
| `RequireSearchTools` | `CapabilitySandboxSearchTools` | `sandbox_search_tools_v1` | `RequireSandbox`、`RequireFileTools` |
| `RequireMediaFiles` | `CapabilitySandboxMediaFiles` | `sandbox_media_files_v1` | `RequireSandbox`、`RequireFileTools` |
| `RequireMediaNetwork` | `CapabilitySandboxMediaNetwork` | `sandbox_media_network_v1` | `RequireSandbox`、`RequireFileTools`、`RequireMediaFiles` |
| `RequireMCPNetwork` | `CapabilitySandboxMCPNetwork` | `sandbox_mcp_network_v1` | `RequireSandbox`、`MCP.StrictConfig` |
| `RequireMCPHelpers` | `CapabilitySandboxMCPHelpers` | `sandbox_mcp_helpers_v1` | `RequireSandbox`、`MCP.StrictConfig` |
| `RequireMCPStdio` | `CapabilitySandboxMCPStdio` | `sandbox_mcp_stdio_v1` | `RequireSandbox`、`MCP.StrictConfig` |
| `RequireNotebookFiles` | `CapabilitySandboxNotebookFiles` | `sandbox_notebook_files_v1` | `RequireSandbox`、`RequireFileTools` |
| `RequireSkillFiles` | `CapabilitySandboxSkillFiles` | `sandbox_skill_files_v1` | `RequireSandbox`、`RequireFileTools` |
| `RequireContextFiles` | `CapabilitySandboxContextFiles` | `sandbox_context_files_v1` | `RequireSandbox`、`RequireFileTools` |
| `RequireProjectFiles` | `CapabilitySandboxProjectFiles` | `sandbox_project_files_v1` | `RequireSandbox`、`RequireFileTools` |
| `RequireManagedPolicy` | `CapabilitySandboxManagedPolicy` | `sandbox_managed_policy_v1` | `RequireSandbox`、`RequireFileTools` |
| `RequireSettingsFiles` | `CapabilitySandboxSettingsFiles` | `sandbox_settings_files_v1` | `RequireSandbox`、`RequireFileTools` |
| `RequireSettingsWrites` | `CapabilitySandboxSettingsWrites` | `sandbox_settings_writes_v1` | `RequireSandbox`、`RequireFileTools`、`RequireSettingsFiles` |
| `Resources` | `CapabilitySandboxResources` | `sandbox_resources_v1` | `RequireSandbox`、`RequireFileTools`、合法 `SandboxResourcePolicy` |

### 4.2 Claude Code 沙箱契约

- `RequireClaudeNativeSandbox`（`CapabilityClaudeNativeSandbox`）：启用 Claude 原生命令 sandbox settings（`json:"-"`），独立于 `nxs` 的 `required_sandbox_v1`。
- `RequireClaudeRestricted`（`CapabilityClaudeRestricted`）：以 `--restricted` 启动 Claude Code（`json:"-"`），不等价于 `nxs` 沙箱，不代表全部 SDK IO 已隔离。

## 5. Subagent 控制与托管策略完整性

- **Subagent 控制**：仅在协商 `subagent_control_v1` 后发送，请求根部携带活跃父 MCP 调用方身份，不替代宿主授权。
- **托管策略完整性**：启用 `RequireManagedPolicy` 时经 `initialize` 协商 `sandbox_managed_policy_v1`，未确认即 fail closed，开关变化必须替换进程。
