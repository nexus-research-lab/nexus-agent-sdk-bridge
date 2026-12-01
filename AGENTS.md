# AGENTS.md

## 项目定位

本仓库是 Nexus 开源 runtime bridge。它只承载 Go 宿主与 runtime 子进程之间的公开契约、进程生命周期和 stdio `stream-json` 传输，不实现 agent loop，也不 import 闭源 `nexus-agent-sdk-go`。

```
Nexus product
  -> nexus-agent-sdk-bridge
       -> exec nxs 或 Claude Code
```

## 包布局与边界约定

### 公开包

- `client/`：Query、Session、Options、能力发现、runtime control、沙箱准入与消息投影
- `protocol/`：stdio control/message wire 真相源
  - 直接承载 Claude Code 的 mixed-casing control wire；不要再引入全局 snake/camel 转换层。工具参数、hook 输入和 provider payload 各自遵循所属协议（例如 Agent 的 `subagent_type`、Bash 的 `run_in_background`、Read 的 `file_path` 仍为 CC 原生 snake_case），不能按字段外观批量改名。
- `supervision/`：显式 macOS 宿主启动器，串联持久意图、受保护 job 发布、内核身份、原集合登记、一次性放行、根退出与集合回收；由显式监督 transport 调用，普通调用方默认不启用，也不授予沙箱或工具能力。`Recover` 仅消费可信持久原登记，先校验再撤销/回收，不重放任务；boot 改变时不碰新 boot 的同名 job。
- `runtimes/nxs/`：原生 runtime 路径检查与有界本地沙箱诊断
- `agent/`、`hook/`、`permission/`、`mcp/`、`tools/`：公开类型与工具辅助
- `cmd/nexus-runtime-bootstrap/`：macOS 独立引导进程入口
- `docs/`：面向开源使用者的文档索引与 runtime 契约，不收录宿主产品内部设计

### 内部包 (`internal/`)

- `internal/transport/`：子进程、DirectConnect 与 CLI probe 传输实现，不向产品泄漏；显式 `Options.ProcessSupervision` 为正式会话与每个 CLI probe 申请独立 Host，清理失败保留类型化错误，禁止跨用户/裸 PID 信号覆盖，失败不回退普通 exec。
- `internal/supervise/`：macOS 独立引导协议（限长启动输入、三条标准管道、专用原生线程相对目录句柄绑定/连接 socket，禁止进程级 `chdir`/短路径别名/共享临时目录）与 coalition 观察/audit-token 精确清理/kqueue 根退出事件组件；不支持的构建统一返回 `ErrUnavailable`。
- `internal/mcpbridge/`：进程内 SDK MCP server JSON-RPC 分发、Go 类型 Schema 推导及 MCP server 线格式配置/状态编解码。
- `internal/jsonvalue/`：JSON 值类型收敛、集合提取与深拷贝辅助。

## 核心协议不变量

- **能力先于控制**：新能力必须先定义 `Capability`；产品不能按 runtime 名称猜测 control 是否存在。
- **沙箱分项合同（单一真相源见 `client/sandbox.go` `nxsSandboxCapabilitySpecs`）**：
  - `RequireSandbox`、`RequireFileTools`、`RequireSearchTools`、`RequireMediaFiles`、`RequireMediaNetwork`、`RequireMCPNetwork`、`RequireMCPHelpers`、`RequireMCPStdio`、`RequireNotebookFiles`、`RequireSkillFiles`、`RequireContextFiles`、`RequireProjectFiles`、`RequireManagedPolicy`、`RequireSettingsFiles`、`RequireSettingsWrites` 及 `Resources` 均通过 `initialize` 独立协商，不进入普通 settings，变更必须触发进程替换与指纹变化，不借用 Claude 原生沙箱声明。
  - `RequireClaudeRestricted` 仅适用于 `RuntimeClaude` 的 `--restricted` 启动合同，不等价于 nxs 沙箱。
  - 详细覆盖范围与依赖链见 `docs/runtime-contract.md`。
- **执行与输入控制**：
  - `CapabilitySubagentControl` 只在 `subagent_control_v1` 协商后按活跃父 MCP identity 调用，不实现执行循环。
  - 单条消息的无工具与输出预算共用 `message_execution_policy_v1`；未协商时宿主必须拒绝受限消息。
  - 运行中输入只在 `running_input_v1` 协商后发送；`input_consumed` 是唯一消费事实，result 前未回执即未消费，bridge 不维护未消费列表。
  - 下一条消息的宿主上下文由 bridge 确定性排序；nxs 将其作为只进 live model history、不落 transcript 的隐藏 reminder，Claude Code 通过 `UserPromptSubmit` hook 的 `additionalContext` 生成同语义 attachment。
  - nxs 自动审核必须协商 `auto_review_v1`；Claude 使用原生 `set_permission_mode` 并明确确认 `mode=auto`。bridge 不执行审核模型。
  - AutoDream 只由原生 nxs 提供；宿主负责唤醒，nxs 负责最终执行判断。
  - 长时 control 的 context 取消必须携带同一 `request_id` 传播到 runtime。
- **进程生命周期**：
  - 进程清理错误通过 `ProcessCleanupError` 穿过 `Wait` 与重复 `Close`；Unix session 清理不代表全部脱离后代或宿主资源租约已经回收。
  - Windows runtime/CLI probe 必须 `CREATE_SUSPENDED`，在绑定 kill-on-close Job 后校验并恢复初始线程；probe 取消先清后代再等待管道，版本预检同样清理并裁剪环境。Job 绑定前宿主崩溃仍可能留下挂起进程，不能声称创建/绑定原子性。

## 开发约定

- 用户可见能力、协议或路径变化同步更新 `CHANGELOG.md`、英文 README 与中文 README
- README 只保留安装、可运行示例和公开边界；完整类型以 GoDoc 为准，Runtime 差异以 `docs/runtime-contract.md` 为准
- 注释使用中文，解释意图和边界
- Go 代码执行 `gofmt`，实现遵循 Google Go Style
- 全量验证使用 `go test ./...`（含 `CGO_ENABLED=0` 与多平台交叉编译检查）
- 提交使用 emoji 前缀和英文摘要，例如 `:sparkles: Add native AutoDream control`
