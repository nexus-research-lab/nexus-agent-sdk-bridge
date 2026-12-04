package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/agent"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/hook"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/internal/jsonvalue"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/internal/mcpbridge"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/mcp"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/permission"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/protocol"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/supervision"
)

var errTransportDirectConnectConflict = errors.New("client: transport and direct connect cannot both be configured")

// ElicitationHandler 负责处理 MCP elicitation 请求。
type ElicitationHandler func(context.Context, protocol.ElicitationRequest) (protocol.ElicitationResponse, error)

// UserDialogHandler 负责处理 CLI transport 发起的阻塞式用户对话请求。
type UserDialogHandler func(context.Context, protocol.UserDialogRequest) (protocol.UserDialogResponse, error)

// OAuthTokenHandler 负责按需刷新 Nexus OAuth access token。
type OAuthTokenHandler func(context.Context) (string, error)

// DiagnosticEvent 表示 SDK transport 产生的一条诊断事件。
type DiagnosticEvent struct {
	Component  string
	Event      string
	Attributes map[string]any
}

// DiagnosticHandler 接收 SDK 内部诊断事件。
type DiagnosticHandler func(DiagnosticEvent)

// SandboxNetworkConfig 表示 sandbox 网络配置。
type SandboxNetworkConfig struct {
	AllowedDomains          []string                `json:"allowedDomains,omitempty"`
	DeniedDomains           []string                `json:"deniedDomains,omitempty"`
	AllowManagedDomainsOnly *bool                   `json:"allowManagedDomainsOnly,omitempty"`
	AllowUnixSockets        []string                `json:"allowUnixSockets,omitempty"`
	AllowAllUnixSockets     *bool                   `json:"allowAllUnixSockets,omitempty"`
	AllowLocalBinding       *bool                   `json:"allowLocalBinding,omitempty"`
	AllowMachLookup         []string                `json:"allowMachLookup,omitempty"`
	HTTPProxyPort           *int                    `json:"httpProxyPort,omitempty"`
	SOCKSProxyPort          *int                    `json:"socksProxyPort,omitempty"`
	MITMProxy               *SandboxMITMProxyConfig `json:"mitmProxy,omitempty"`
}

// MarshalJSON 保留 CC 的 network presence 语义：只要调用方创建了
// SandboxNetworkConfig，对应的 allowed/denied 列表就会显式下发；空
// allowedDomains 表示拒绝全部外部域名，而不是“没有配置网络限制”。
func (n SandboxNetworkConfig) MarshalJSON() ([]byte, error) {
	type networkAlias SandboxNetworkConfig
	data, err := json.Marshal(networkAlias(n))
	if err != nil {
		return nil, err
	}
	value := map[string]any{}
	if err := json.Unmarshal(data, &value); err != nil {
		return nil, err
	}
	if _, ok := value["allowedDomains"]; !ok {
		value["allowedDomains"] = []string{}
	}
	if _, ok := value["deniedDomains"]; !ok {
		value["deniedDomains"] = []string{}
	}
	return json.Marshal(value)
}

// SandboxMITMProxyConfig 描述按域名转发到宿主 MITM 代理的 Unix socket。
type SandboxMITMProxyConfig struct {
	SocketPath string   `json:"socketPath"`
	Domains    []string `json:"domains"`
}

// SandboxFilesystemConfig 表示 sandbox 文件系统配置。
type SandboxFilesystemConfig struct {
	AllowWrite                []string `json:"allowWrite,omitempty"`
	DenyWrite                 []string `json:"denyWrite,omitempty"`
	DenyRead                  []string `json:"denyRead,omitempty"`
	AllowRead                 []string `json:"allowRead,omitempty"`
	AllowManagedReadPathsOnly *bool    `json:"allowManagedReadPathsOnly,omitempty"`
	AllowGitConfig            *bool    `json:"allowGitConfig,omitempty"`
}

// MarshalJSON 保留 CC filesystem schema 的四个必填数组；显式空数组是
// 有意义的配置，不能被 omitempty 折叠掉。
func (f SandboxFilesystemConfig) MarshalJSON() ([]byte, error) {
	type filesystemAlias SandboxFilesystemConfig
	data, err := json.Marshal(filesystemAlias(f))
	if err != nil {
		return nil, err
	}
	value := map[string]any{}
	if err := json.Unmarshal(data, &value); err != nil {
		return nil, err
	}
	for _, key := range []string{"allowRead", "allowWrite", "denyRead", "denyWrite"} {
		if _, ok := value[key]; !ok {
			value[key] = []string{}
		}
	}
	return json.Marshal(value)
}

// SandboxRipgrepConfig 表示 sandbox 内 ripgrep 配置。
type SandboxRipgrepConfig struct {
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"`
	Argv0   string   `json:"argv0,omitempty"`
}

// SandboxSeccompConfig 描述 Linux seccomp 辅助文件的位置。
type SandboxSeccompConfig struct {
	BPFPath   string `json:"bpfPath,omitempty"`
	ApplyPath string `json:"applyPath,omitempty"`
}

// SandboxSettings 表示命令执行隔离配置。
type SandboxSettings struct {
	// Resources 只走独立 initialize 合同，要求命令与文件能力；变化必须替换进程。
	Resources *SandboxResourcePolicy `json:"-"`
	// RequireClaudeRestricted 要求 Claude Code 以原生 --restricted 启动。
	// 这是 Claude 专属的宿主准入合同，不冒用 nxs 的 required_sandbox_v1，
	// 也不代表 Claude 的整个 SDK IO 已经完成隔离验收。
	RequireClaudeRestricted bool `json:"-"`
	// RequireClaudeNativeSandbox 要求 Claude Code 使用其原生 sandbox
	// settings 保留 Bash/构建命令，同时由 Claude 的 OS 后端限制命令。
	// 该字段只由宿主 typed contract 设置，不进入普通 settings JSON。
	RequireClaudeNativeSandbox bool `json:"-"`
	// RequireFileTools 单独要求原生 Read/Write/Edit 隔离；必须同时设置 RequireSandbox。
	// 只通过 nxs initialize 传递，不能作为普通 settings 或其他 runtime 的保证。
	RequireFileTools bool `json:"-"`
	// RequireSearchTools 单独要求 Glob/Grep 受限执行；依赖 RequireSandbox 和 RequireFileTools。
	RequireSearchTools bool `json:"-"`
	// RequireMediaFiles 要求 ViewImage 与图片预处理的本地读取受限；依赖命令和文件合同。
	RequireMediaFiles bool `json:"-"`
	// RequireMediaNetwork 要求远程图片逐请求准入并物化，依赖命令、文件和媒体文件合同。
	RequireMediaNetwork bool `json:"-"`
	// RequireMCPNetwork 要求显式远端 MCP 的端点专用网络，依赖必需沙箱及 StrictConfig。
	RequireMCPNetwork bool `json:"-"`
	// RequireMCPHelpers 要求显式认证命令复用当前沙箱并有界结束。
	RequireMCPHelpers bool `json:"-"`
	// RequireMCPStdio 要求显式 stdio MCP 复用命令沙箱并等待进程清理。
	RequireMCPStdio bool `json:"-"`
	// RequireNotebookFiles 要求 Notebook 内容与 cell output 的本地读取受限；依赖命令和文件合同。
	RequireNotebookFiles bool `json:"-"`
	// RequireSkillFiles 要求 Skill 发现、正文与其设置读取受限；依赖命令和文件合同。
	RequireSkillFiles bool `json:"-"`
	// RequireContextFiles 要求启动指令、指令排除配置及 compact 文件读取受限。
	RequireContextFiles bool `json:"-"`
	// RequireProjectFiles 要求项目 Agent/命令/Skill 和 hook 设置读取受限。
	RequireProjectFiles bool `json:"-"`
	// RequireManagedPolicy 要求托管来源固定，执行前核对完整性。
	RequireManagedPolicy bool `json:"-"`
	// RequireSettingsFiles 要求普通配置受限读取和完整性核验，不代表凭据或持久化保证。
	RequireSettingsFiles bool `json:"-"`
	// RequireSettingsWrites 要求普通配置写入走受控持久化边界；依赖普通配置读取合同。
	RequireSettingsWrites bool `json:"-"`
	// RequireSandbox 要求协商宿主执行保证；不代表当前平台已有可用后端。
	RequireSandbox               bool                     `json:"requireSandbox,omitempty"`
	Enabled                      *bool                    `json:"enabled,omitempty"`
	FailIfUnavailable            *bool                    `json:"failIfUnavailable,omitempty"`
	AutoAllowBashIfSandboxed     *bool                    `json:"autoAllowBashIfSandboxed,omitempty"`
	AllowUnsandboxedCommands     *bool                    `json:"allowUnsandboxedCommands,omitempty"`
	EnabledPlatforms             []string                 `json:"enabledPlatforms,omitempty"`
	Network                      *SandboxNetworkConfig    `json:"network,omitempty"`
	Filesystem                   *SandboxFilesystemConfig `json:"filesystem,omitempty"`
	IgnoreViolations             map[string][]string      `json:"ignoreViolations,omitempty"`
	EnableWeakerNestedSandbox    *bool                    `json:"enableWeakerNestedSandbox,omitempty"`
	EnableWeakerNetworkIsolation *bool                    `json:"enableWeakerNetworkIsolation,omitempty"`
	AllowAppleEvents             *bool                    `json:"allowAppleEvents,omitempty"`
	ExcludedCommands             []string                 `json:"excludedCommands,omitempty"`
	Ripgrep                      *SandboxRipgrepConfig    `json:"ripgrep,omitempty"`
	MandatoryDenySearchDepth     *int                     `json:"mandatoryDenySearchDepth,omitempty"`
	AllowPty                     *bool                    `json:"allowPty,omitempty"`
	Seccomp                      *SandboxSeccompConfig    `json:"seccomp,omitempty"`
	Extra                        map[string]any           `json:"-"`
}

// MarshalJSON 保留显式空 enabledPlatforms，并把 Extra 作为 passthrough
// 字段合并，和 Claude Code 的 settings schema 一样不丢未知扩展项。
func (s SandboxSettings) MarshalJSON() ([]byte, error) {
	type settingsAlias SandboxSettings
	data, err := json.Marshal(settingsAlias(s))
	if err != nil {
		return nil, err
	}
	value := map[string]any{}
	if err := json.Unmarshal(data, &value); err != nil {
		return nil, err
	}
	if s.EnabledPlatforms != nil {
		value["enabledPlatforms"] = append([]string{}, s.EnabledPlatforms...)
	}
	mergeSandboxExtra(value, s.Extra)
	return json.Marshal(value)
}

// mergeSandboxExtra 只透传未知字段。已知 sandbox 字段由强类型结构负责，
// 不能被 Extra 中同名值覆盖，否则 bridge 会把调用方明确设置的安全边界
// 静默改写成另一份 JSON。
func mergeSandboxExtra(value map[string]any, extra map[string]any) {
	known := map[string]struct{}{
		"resources": {}, "requireClaudeRestricted": {}, "requireClaudeNativeSandbox": {}, "requireSandbox": {}, "requireFileTools": {}, "requireSearchTools": {}, "requireMediaFiles": {}, "requireMediaNetwork": {}, "requireMCPNetwork": {}, "requireMCPHelpers": {}, "requireMCPStdio": {}, "requireNotebookFiles": {}, "requireSkillFiles": {}, "requireContextFiles": {}, "requireProjectFiles": {}, "requireManagedPolicy": {}, "requireSettingsFiles": {}, "requireSettingsWrites": {}, "enabled": {}, "failIfUnavailable": {}, "autoAllowBashIfSandboxed": {},
		"allowUnsandboxedCommands": {}, "enabledPlatforms": {}, "network": {},
		"filesystem": {}, "ignoreViolations": {}, "enableWeakerNestedSandbox": {},
		"enableWeakerNetworkIsolation": {}, "allowAppleEvents": {},
		"excludedCommands": {}, "ripgrep": {}, "mandatoryDenySearchDepth": {},
		"allowPty": {}, "seccomp": {},
	}
	for key, item := range extra {
		if _, exists := known[key]; exists {
			continue
		}
		value[key] = item
	}
}

// QuestionPreviewFormat 表示 AskUserQuestion preview 字段格式。
type QuestionPreviewFormat string

const (
	// QuestionPreviewFormatMarkdown 表示 Markdown/ASCII preview。
	QuestionPreviewFormatMarkdown QuestionPreviewFormat = "markdown"
	// QuestionPreviewFormatHTML 表示自包含 HTML 片段 preview。
	QuestionPreviewFormatHTML QuestionPreviewFormat = "html"
)

// AskUserQuestionToolConfig 表示 AskUserQuestion 工具配置。
type AskUserQuestionToolConfig struct {
	PreviewFormat QuestionPreviewFormat `json:"previewFormat,omitempty"`
}

// ToolConfig 表示内置工具配置；是否生效取决于连接的 bridge runtime 是否支持该字段。
type ToolConfig struct {
	AskUserQuestion *AskUserQuestionToolConfig `json:"askUserQuestion,omitempty"`
	Extra           map[string]any             `json:"-"`
}

const (
	defaultInitializeTimeout = time.Minute
	diagnosticsEnv           = "NEXUS_AGENT_SDK_DIAGNOSTICS"
	debugEnv                 = "NEXUS_AGENT_SDK_DEBUG"
	streamCloseTimeoutEnv    = "NEXUS_AGENT_SDK_STREAM_CLOSE_TIMEOUT"
)

// SystemPromptPreset 表示内置 preset system prompt 配置。
type SystemPromptPreset struct {
	Preset                 string
	Append                 string
	ExcludeDynamicSections *bool
}

// SystemOptions 表示系统提示词与初始化展示偏好。
type SystemOptions struct {
	Text   string
	File   string
	Preset *SystemPromptPreset
	// Base 只替换 nxs 内置的静态底座提示词，保留其记忆、环境等动态段与 Append 段；
	// 仅 nxs runtime 支持（base_system_prompt_v1），Claude runtime 忽略。Text 设置时不生效。
	Base   string
	Append string
	// AppendStatic 与 AppendDynamic 分别进入 prompt cache 的稳定段和动态段。
	AppendStatic           string
	AppendDynamic          string
	AgentProgressSummaries *bool
	ExcludeDynamicSections *bool
}

// combinedSystemAppendPrompt 为不支持分段 prompt 的进程 runtime 生成兼容串。
func combinedSystemAppendPrompt(system SystemOptions) string {
	if system.Append != "" {
		return system.Append
	}
	parts := make([]string, 0, 3)
	for _, value := range []string{system.AppendStatic, system.AppendDynamic} {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	return strings.Join(parts, "\n\n")
}

// ToolsPreset 表示内置 tools preset 配置。
type ToolsPreset struct {
	Preset string
}

// ThinkingMode 表示思考模式。
type ThinkingMode string

const (
	// ThinkingModeAdaptive 表示自适应思考。
	ThinkingModeAdaptive ThinkingMode = "adaptive"
	// ThinkingModeEnabled 表示启用思考预算。
	ThinkingModeEnabled ThinkingMode = "enabled"
	// ThinkingModeDisabled 表示关闭思考。
	ThinkingModeDisabled ThinkingMode = "disabled"
)

// ThinkingDisplay 表示是否输出 thinking 文本。
type ThinkingDisplay string

const (
	// ThinkingDisplaySummarized 表示输出摘要版 thinking 文本。
	ThinkingDisplaySummarized ThinkingDisplay = "summarized"
	// ThinkingDisplayOmitted 表示省略 thinking 文本，只保留签名。
	ThinkingDisplayOmitted ThinkingDisplay = "omitted"
)

// ThinkingConfig 表示思考参数。
type ThinkingConfig struct {
	Type         ThinkingMode
	BudgetTokens int
	Display      ThinkingDisplay
}

// EffortLevel 表示思考深度。
type EffortLevel string

const (
	// EffortLevelLow 表示低推理强度。
	EffortLevelLow EffortLevel = "low"
	// EffortLevelMedium 表示中等推理强度。
	EffortLevelMedium EffortLevel = "medium"
	// EffortLevelHigh 表示高推理强度。
	EffortLevelHigh EffortLevel = "high"
	// EffortLevelXHigh 表示扩展高推理强度。
	EffortLevelXHigh EffortLevel = "xhigh"
	// EffortLevelMax 表示最大推理强度。
	EffortLevelMax EffortLevel = "max"
)

// ParseEffortLevel 把宿主输入归一化为 EffortLevel；空串表示回到模型默认值。
func ParseEffortLevel(raw string) (EffortLevel, error) {
	switch level := EffortLevel(strings.ToLower(strings.TrimSpace(raw))); level {
	case "", EffortLevelLow, EffortLevelMedium, EffortLevelHigh, EffortLevelXHigh, EffortLevelMax:
		return level, nil
	default:
		return "", fmt.Errorf("client: unsupported effort level %q", raw)
	}
}

// OutputFormatType 表示结构化输出类型。
type OutputFormatType string

const (
	// OutputFormatTypeJSONSchema 表示 JSON Schema 输出。
	OutputFormatTypeJSONSchema OutputFormatType = "json_schema"
)

// OutputFormat 表示结构化输出格式。
type OutputFormat struct {
	Type   OutputFormatType
	Schema map[string]any
}

// TaskBudget 表示 API 侧任务预算。
type TaskBudget struct {
	Total int
}

// ToolOptions 表示 agent 可见工具和权限规则配置。
type ToolOptions struct {
	Available []string
	Preset    *ToolsPreset
	Allow     []string
	Deny      []string
}

// SkillMode 表示主会话 skill 选择模式。
type SkillMode string

const (
	// SkillModeDefault 表示使用 CLI 默认 skill 发现策略。
	SkillModeDefault SkillMode = ""
	// SkillModeAll 表示允许本会话使用所有已发现 skills。
	SkillModeAll SkillMode = "all"
	// SkillModeOnly 表示只允许本会话使用 Names 中列出的 skills。
	SkillModeOnly SkillMode = "only"
	// SkillModeNone 表示关闭本会话 skills。
	SkillModeNone SkillMode = "none"
)

// SkillOptions 表示主会话 Skill 工具可见的 skill 集合。
type SkillOptions struct {
	Mode          SkillMode
	Names         []string
	DisabledNames []string
}

// SessionOptions 表示 transcript 恢复、继续、fork 与持久化配置。
type SessionOptions struct {
	ContinueLatest bool
	ResumeID       string
	ID             string
	ResumeAt       string
	Title          string
	Persist        *bool
	Fork           bool
}

// RuntimeKind 表示 bridge 要启动的本地 Agent runtime 类型。
type RuntimeKind string

const (
	// RuntimeClaude 表示兼容 Claude Code CLI 的显式 runtime。
	RuntimeClaude RuntimeKind = "claude"
	// RuntimeNXS 表示 bridge 默认的 Nexus 原生 nxs runtime。
	RuntimeNXS RuntimeKind = "nxs"
)

// RuntimeOptions 表示运行期权限、预算、thinking 与 checkpoint 配置。
type RuntimeOptions struct {
	Kind                            RuntimeKind
	PermissionMode                  permission.Mode
	AllowDangerouslySkipPermissions bool
	PermissionPromptToolName        string
	MaxTurns                        int
	MaxBudgetUSD                    float64
	TaskBudget                      *TaskBudget
	MaxThinkingTokens               int
	Thinking                        *ThinkingConfig
	Effort                          EffortLevel
	EnableFileCheckpointing         bool
	InitializeTimeout               time.Duration
	// VerbatimPrompts 为所有出站 user 消息附加 client_composed=true，阻止 CLI 做 slash 命令分发或 @path 展开。
	VerbatimPrompts bool
	// RunEndCeiling 控制一次性 Query 在 result 到达但仍有后台任务/会话仍在运行时，关闭 stdin 前的最长等待上限；
	// 零值使用默认有界上限（15s）。
	RunEndCeiling time.Duration
	Debug         bool
	DebugFile     string
}

// TraceContext 表示跨进程传播的 W3C Trace Context（零外部依赖）。
type TraceContext struct {
	TraceParent string
	TraceState  string
}

// MCPOptions 表示外部 MCP 配置与进程内 SDK MCP server。
type MCPOptions struct {
	Servers      map[string]mcp.ServerConfig
	Config       string
	SDKServers   map[string]mcp.SDKMCPServer
	StrictConfig bool
}

// HookOptions 表示 hook matcher 配置与 hook 事件输出开关。
type HookOptions struct {
	Matchers      map[hook.Event][]hook.Matcher
	IncludeEvents bool
}

// CallbackOptions 表示宿主注入的回调和外部运行边界。
type CallbackOptions struct {
	PermissionHandler    permission.Handler
	ElicitationHandler   ElicitationHandler
	UserDialogHandler    UserDialogHandler
	OAuthTokenHandler    OAuthTokenHandler
	Stderr               func(string)
	Diagnostics          DiagnosticHandler
	ProcessSignalHandler ProcessSignalHandler
}

// EnvInheritance 控制子进程如何继承宿主进程的环境变量。
type EnvInheritance string

const (
	// EnvInheritDefault 继承宿主全部非凭据环境变量（默认，向后兼容）。
	EnvInheritDefault EnvInheritance = ""
	// EnvInheritMinimal 仅继承跨平台必需的 OS 基础变量（如 PATH/HOME/LANG/TMPDIR/Windows SystemRoot 等），
	// 配合显式 Options.Env 与 UnsetEnv 彻底避免宿主壳层变量污染子进程。
	EnvInheritMinimal EnvInheritance = "minimal"
	// EnvInheritNone 不继承任何宿主环境变量，子进程只接收显式 Options.Env 与 SDK 入口标记。
	EnvInheritNone EnvInheritance = "none"
)

// RuntimeConfig 及子配置类型是 protocol 中 runtime_config_v1 契约的公开别名。
type (
	RuntimeConfig                  = protocol.RuntimeConfig
	RuntimeModelMetadataConfig     = protocol.RuntimeModelMetadataConfig
	RuntimeContextCacheConfig      = protocol.RuntimeContextCacheConfig
	RuntimeMemoryConfig            = protocol.RuntimeMemoryConfig
	RuntimeInstructionsToolsConfig = protocol.RuntimeInstructionsToolsConfig
	RuntimeDiagnosticsConfig       = protocol.RuntimeDiagnosticsConfig
)

// Options 表示 Nexus Agent SDK Go 客户端选项。
type Options struct {
	// ProcessSupervision 显式启用本机 macOS 精确生命周期。宿主为每个探测和正式
	// 进程提供独立持久 Host；不兼容自定义 transport、远端连接或跨用户信号回调。
	ProcessSupervision     supervision.Factory
	CLIPath                string
	Transport              Transport
	DirectConnect          *DirectConnectOptions
	CWD                    string
	User                   string
	MaxBufferSize          int
	System                 SystemOptions
	Tools                  ToolOptions
	Skills                 SkillOptions
	Session                SessionOptions
	Runtime                RuntimeOptions
	RuntimeConfig          *RuntimeConfig
	Agent                  string
	Agents                 map[string]agent.Definition
	Model                  string
	FallbackModel          string
	Betas                  []string
	Settings               string
	SettingSources         []string
	OutputFormat           *OutputFormat
	AdditionalDirectories  []string
	MCP                    MCPOptions
	Sandbox                *SandboxSettings
	SettingsObject         map[string]any
	ToolConfig             *ToolConfig
	Env                    map[string]string
	EnvInheritance         EnvInheritance
	UnsetEnv               []string
	TraceContext           *TraceContext
	Executable             string
	ExecutableArgs         []string
	PathToExecutable       string
	ExtraArgs              map[string]string
	ExtraBoolArgs          []string
	IncludePartialMessages bool
	Hooks                  HookOptions
	Callbacks              CallbackOptions
}

// NewOptions 创建一份可链式构造的空选项。
func NewOptions() Options {
	return Options{}
}

func cloneStringMap(input map[string]string) map[string]string {
	if len(input) == 0 {
		return nil
	}
	return jsonvalue.CloneStringMap(input)
}

func cloneAnyMap(input map[string]any) map[string]any {
	if len(input) == 0 {
		return nil
	}
	return jsonvalue.CloneMap(input)
}

func cloneAgentDefinitions(input map[string]agent.Definition) map[string]agent.Definition {
	if len(input) == 0 {
		return nil
	}
	result := make(map[string]agent.Definition, len(input))
	for key, value := range input {
		result[key] = value.Clone()
	}
	return result
}

func cloneMCPServerConfigs(input map[string]mcp.ServerConfig) map[string]mcp.ServerConfig {
	return mcpbridge.CloneServerConfigs(input)
}

func cloneSDKMCPServers(input map[string]mcp.SDKMCPServer) map[string]mcp.SDKMCPServer {
	return mcpbridge.CloneSDKServers(input)
}

func cloneHooks(input map[hook.Event][]hook.Matcher) map[hook.Event][]hook.Matcher {
	if len(input) == 0 {
		return nil
	}
	result := make(map[hook.Event][]hook.Matcher, len(input))
	for key, value := range input {
		result[key] = append([]hook.Matcher(nil), value...)
	}
	return result
}

func cloneThinkingConfig(input *ThinkingConfig) *ThinkingConfig {
	if input == nil {
		return nil
	}
	result := *input
	return &result
}

func cloneOutputFormat(input *OutputFormat) *OutputFormat {
	if input == nil {
		return nil
	}
	result := *input
	result.Schema = cloneAnyMap(input.Schema)
	return &result
}

func cloneSandboxSettings(input *SandboxSettings) *SandboxSettings {
	if input == nil {
		return nil
	}
	result := *input
	if input.Resources != nil {
		resources := *input.Resources
		result.Resources = &resources
	}
	if input.Network != nil {
		network := *input.Network
		network.AllowedDomains = append([]string(nil), input.Network.AllowedDomains...)
		network.DeniedDomains = append([]string(nil), input.Network.DeniedDomains...)
		network.AllowManagedDomainsOnly = cloneBoolPointer(input.Network.AllowManagedDomainsOnly)
		network.AllowUnixSockets = append([]string(nil), input.Network.AllowUnixSockets...)
		network.AllowAllUnixSockets = cloneBoolPointer(input.Network.AllowAllUnixSockets)
		network.AllowLocalBinding = cloneBoolPointer(input.Network.AllowLocalBinding)
		network.AllowMachLookup = append([]string(nil), input.Network.AllowMachLookup...)
		network.HTTPProxyPort = cloneIntPointer(input.Network.HTTPProxyPort)
		network.SOCKSProxyPort = cloneIntPointer(input.Network.SOCKSProxyPort)
		if input.Network.MITMProxy != nil {
			mitm := *input.Network.MITMProxy
			mitm.Domains = append([]string(nil), input.Network.MITMProxy.Domains...)
			network.MITMProxy = &mitm
		}
		result.Network = &network
	}
	if input.Filesystem != nil {
		filesystem := *input.Filesystem
		filesystem.AllowWrite = append([]string(nil), input.Filesystem.AllowWrite...)
		filesystem.DenyWrite = append([]string(nil), input.Filesystem.DenyWrite...)
		filesystem.DenyRead = append([]string(nil), input.Filesystem.DenyRead...)
		filesystem.AllowRead = append([]string(nil), input.Filesystem.AllowRead...)
		filesystem.AllowManagedReadPathsOnly = cloneBoolPointer(input.Filesystem.AllowManagedReadPathsOnly)
		filesystem.AllowGitConfig = cloneBoolPointer(input.Filesystem.AllowGitConfig)
		result.Filesystem = &filesystem
	}
	if len(input.IgnoreViolations) > 0 {
		result.IgnoreViolations = make(map[string][]string, len(input.IgnoreViolations))
		for key, value := range input.IgnoreViolations {
			result.IgnoreViolations[key] = append([]string(nil), value...)
		}
	}
	if input.Ripgrep != nil {
		ripgrep := *input.Ripgrep
		ripgrep.Args = append([]string(nil), input.Ripgrep.Args...)
		result.Ripgrep = &ripgrep
	}
	if input.Seccomp != nil {
		seccomp := *input.Seccomp
		result.Seccomp = &seccomp
	}
	result.Enabled = cloneBoolPointer(input.Enabled)
	result.FailIfUnavailable = cloneBoolPointer(input.FailIfUnavailable)
	result.AutoAllowBashIfSandboxed = cloneBoolPointer(input.AutoAllowBashIfSandboxed)
	result.AllowUnsandboxedCommands = cloneBoolPointer(input.AllowUnsandboxedCommands)
	result.MandatoryDenySearchDepth = cloneIntPointer(input.MandatoryDenySearchDepth)
	result.AllowPty = cloneBoolPointer(input.AllowPty)
	if input.EnabledPlatforms != nil {
		result.EnabledPlatforms = append([]string{}, input.EnabledPlatforms...)
	}
	result.EnableWeakerNestedSandbox = cloneBoolPointer(input.EnableWeakerNestedSandbox)
	result.EnableWeakerNetworkIsolation = cloneBoolPointer(input.EnableWeakerNetworkIsolation)
	result.AllowAppleEvents = cloneBoolPointer(input.AllowAppleEvents)
	result.ExcludedCommands = append([]string(nil), input.ExcludedCommands...)
	result.Extra = jsonvalue.CloneMapPreserveTypedSlices(input.Extra)
	return &result
}

func cloneToolConfig(input *ToolConfig) *ToolConfig {
	if input == nil {
		return nil
	}
	result := *input
	if input.AskUserQuestion != nil {
		ask := *input.AskUserQuestion
		result.AskUserQuestion = &ask
	}
	result.Extra = jsonvalue.CloneMapPreserveTypedSlices(input.Extra)
	return &result
}

func cloneDirectConnectOptions(input *DirectConnectOptions) *DirectConnectOptions {
	if input == nil {
		return nil
	}
	result := *input
	return &result
}

func cloneBoolPointer(input *bool) *bool {
	if input == nil {
		return nil
	}
	result := *input
	return &result
}

func cloneIntPointer(input *int) *int {
	if input == nil {
		return nil
	}
	result := *input
	return &result
}
