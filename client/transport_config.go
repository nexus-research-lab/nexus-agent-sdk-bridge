// INPUT: 宿主提供的 transport、进程信号、显式监督工厂和 direct-connect 配置。
// OUTPUT: 公开 transport 选项与可匹配的进程清理错误。
// POS: 产品到 Bridge 传输生命周期的公开配置边界。
package client

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/internal/transport"
)

// Transport 表示可替换的 SDK 底层通信实现。
type Transport = transport.Transport

// ProcessSignal 表示宿主请求的进程生命周期信号。
type ProcessSignal = transport.ProcessSignal

const (
	ProcessSignalInterrupt = transport.ProcessSignalInterrupt
	ProcessSignalTerminate = transport.ProcessSignalTerminate
	ProcessSignalKill      = transport.ProcessSignalKill
)

// ProcessSignalHandler 允许宿主跨 OS 身份边界发送进程信号。
type ProcessSignalHandler = transport.ProcessSignalHandler

// ProcessCleanupError 表示后代清理失败，不能因主进程退出而忽略。
type ProcessCleanupError = transport.ProcessCleanupError

// DirectConnectOptions 表示 direct-connect transport 配置。
type DirectConnectOptions struct {
	URL                  string
	SessionKey           string
	DeleteSessionOnClose bool
	DialTimeout          time.Duration
	HTTPClient           *http.Client
}

// DirectConnectEndpoint 表示解析后的 direct-connect 地址。
type DirectConnectEndpoint struct {
	ServerURL string
	AuthToken string
}

// DirectConnectError 暴露底层 direct-connect 传输错误类型。
type DirectConnectError = transport.DirectConnectError

// ParseDirectConnectURL 解析官方 TS SDK 同款 direct-connect 地址格式。
func ParseDirectConnectURL(raw string) (DirectConnectEndpoint, error) {
	endpoint, err := transport.ParseDirectConnectURL(raw)
	if err != nil {
		return DirectConnectEndpoint{}, err
	}
	return DirectConnectEndpoint{
		ServerURL: endpoint.ServerURL,
		AuthToken: endpoint.AuthToken,
	}, nil
}

func buildProcessTransportArgs(o resolvedOptions) []string {
	args := []string{}
	if strings.TrimSpace(o.Executable) != "" {
		args = append(args, o.ExecutableArgs...)
		if scriptPath := processClaudeCodeScriptPath(o); scriptPath != "" {
			args = append(args, scriptPath)
		}
	}
	if normalizedRuntimeKind(o.RuntimeKind) == RuntimeClaude {
		// Claude Code 的 stream-json stdin 是 headless print 模式的一部分；
		// 显式携带该标记，避免 CLI 在读取 initialize control 前直接退出。
		args = append(args, "--print")
		// --restricted 是 Claude Code 的工具裁剪模式。只有宿主通过
		// RequireClaudeRestricted 明确要求时才安装；它不是原生命令沙箱，
		// 后者通过 typed RequireClaudeNativeSandbox + settings 配置。
		if o.Sandbox != nil && o.Sandbox.RequireClaudeRestricted {
			args = append(args, "--restricted")
		}
	}
	args = append(args,
		"--output-format", "stream-json",
		"--verbose",
		"--input-format", "stream-json",
	)
	effectiveAllowedTools, effectiveDisallowedTools, effectiveSettingSources := processTransportSkillDefaults(o)

	switch {
	case strings.TrimSpace(o.SystemPromptFile) != "":
		args = appendCLIFlagValue(args, "--system-prompt-file", o.SystemPromptFile)
	case o.SystemPromptPreset != nil:
		if o.SystemPromptPreset.Append != "" {
			args = appendCLIFlagValue(args, "--append-system-prompt", o.SystemPromptPreset.Append)
		}
	default:
		args = appendCLIFlagValue(args, "--system-prompt", o.SystemPrompt)
	}
	if o.AppendSystemPrompt != "" {
		args = appendCLIFlagValue(args, "--append-system-prompt", o.AppendSystemPrompt)
	}

	if o.Tools != nil {
		args = append(args, "--tools", strings.Join(o.Tools, ","))
	} else if o.ToolsPreset != nil {
		args = append(args, "--tools", "default")
	}
	if len(effectiveAllowedTools) > 0 {
		args = append(args, "--allowedTools", strings.Join(effectiveAllowedTools, ","))
	}
	if len(effectiveDisallowedTools) > 0 {
		args = append(args, "--disallowedTools", strings.Join(effectiveDisallowedTools, ","))
	}
	if o.MaxTurns > 0 {
		args = append(args, "--max-turns", strconv.Itoa(o.MaxTurns))
	}
	if o.MaxBudgetUSD > 0 {
		args = append(args, "--max-budget-usd", strconv.FormatFloat(o.MaxBudgetUSD, 'f', -1, 64))
	}
	if o.Model != "" {
		args = appendCLIFlagValue(args, "--model", o.Model)
	}
	if o.FallbackModel != "" {
		args = appendCLIFlagValue(args, "--fallback-model", o.FallbackModel)
	}
	if len(o.Betas) > 0 {
		args = append(args, "--betas", strings.Join(o.Betas, ","))
	}
	if o.PermissionPromptToolName != "" {
		args = appendCLIFlagValue(args, "--permission-prompt-tool", o.PermissionPromptToolName)
	}
	if o.PermissionMode != "" {
		args = appendCLIFlagValue(args, "--permission-mode", string(o.PermissionMode))
	}
	if o.AllowsDangerouslySkipPermissions() {
		args = append(args, "--allow-dangerously-skip-permissions")
	}
	if o.ContinueConversation {
		args = append(args, "--continue")
	}
	if o.Resume != "" {
		args = appendCLIFlagValue(args, "--resume", processResumeValue(o))
	}
	if o.SessionID != "" {
		args = appendCLIFlagValue(args, "--session-id", o.SessionID)
	}
	if o.ResumeSessionAt != "" {
		args = appendCLIFlagValue(args, "--resume-session-at", o.ResumeSessionAt)
	}
	if o.SessionTitle != "" {
		args = appendCLIFlagValue(args, "--name", o.SessionTitle)
	}
	if o.Agent != "" {
		args = appendCLIFlagValue(args, "--agent", o.Agent)
	}
	if settingsValue := buildProcessTransportSettingsValue(o); settingsValue != "" {
		args = appendCLIFlagValue(args, "--settings", settingsValue)
	}
	if len(effectiveSettingSources) > 0 {
		args = append(args, "--setting-sources", strings.Join(effectiveSettingSources, ","))
	}
	for _, directory := range o.AdditionalDirectories {
		args = appendCLIFlagValue(args, "--add-dir", directory)
	}
	if mcpConfigValue := buildProcessTransportMCPConfigValue(o); mcpConfigValue != "" {
		args = appendCLIFlagValue(args, "--mcp-config", mcpConfigValue)
	}
	if o.TaskBudget != nil && o.TaskBudget.Total > 0 {
		args = append(args, "--task-budget", strconv.Itoa(o.TaskBudget.Total))
	}
	if o.Thinking != nil {
		switch o.Thinking.Type {
		case "adaptive":
			args = append(args, "--thinking", "adaptive")
		case "disabled":
			args = append(args, "--thinking", "disabled")
		case "enabled":
			args = append(args, "--max-thinking-tokens", strconv.Itoa(o.Thinking.BudgetTokens))
		}
		if o.Thinking.Type != "disabled" && o.Thinking.Display != "" {
			args = append(args, "--thinking-display", o.Thinking.Display)
		}
	} else if o.MaxThinkingTokens > 0 {
		args = append(args, "--max-thinking-tokens", strconv.Itoa(o.MaxThinkingTokens))
	}
	if o.Effort != "" {
		args = appendCLIFlagValue(args, "--effort", o.Effort)
	}
	if schema := o.OutputSchema(); len(schema) > 0 {
		args = appendCLIFlagValue(args, "--json-schema", mustJSONString(schema))
	}
	if o.PersistSession != nil && !*o.PersistSession {
		args = append(args, "--no-session-persistence")
	}
	if o.IncludeHookEvents {
		args = append(args, "--include-hook-events")
	}
	if o.StrictMCPConfig {
		args = append(args, "--strict-mcp-config")
	}
	if o.IncludePartialMessages {
		args = append(args, "--include-partial-messages")
	}
	if o.ForkSession {
		args = append(args, "--fork-session")
	}
	if o.ExcludeDynamicSections != nil && *o.ExcludeDynamicSections {
		args = append(args, "--exclude-dynamic-system-prompt-sections")
	}
	if o.Debug {
		args = append(args, "--debug")
	}
	if o.DebugFile != "" {
		args = appendCLIFlagValue(args, "--debug-file", o.DebugFile)
	}

	boolArgKeys := append([]string(nil), o.ExtraBoolArgs...)
	sort.Strings(boolArgKeys)
	for _, key := range boolArgKeys {
		args = append(args, "--"+key)
	}

	extraArgKeys := make([]string, 0, len(o.ExtraArgs))
	for key := range o.ExtraArgs {
		extraArgKeys = append(extraArgKeys, key)
	}
	sort.Strings(extraArgKeys)
	for _, key := range extraArgKeys {
		args = appendCLIFlagValue(args, "--"+key, o.ExtraArgs[key])
	}

	return args
}

// appendCLIFlagValue 在值以 "-" 开头时改用 "--flag=value" 形式绑定，
// 防止带可选参数的 CLI flag（如 --resume）把 "-" 开头的值误判为独立 flag。
func appendCLIFlagValue(args []string, flag string, value string) []string {
	if strings.HasPrefix(value, "-") {
		return append(args, flag+"="+value)
	}
	return append(args, flag, value)
}

func processResumeValue(o resolvedOptions) string {
	resumeID := strings.TrimSpace(o.Resume)
	if normalizedRuntimeKind(o.RuntimeKind) != RuntimeClaude ||
		resumeID == "" ||
		len(resumeID) != 36 ||
		strings.HasSuffix(strings.ToLower(resumeID), ".jsonl") ||
		strings.ContainsAny(resumeID, `/\`) {
		return resumeID
	}

	projectsRoot := filepath.Join(resolveConfigDir(o.Env), "projects")
	entries, err := os.ReadDir(projectsRoot)
	if err != nil {
		return resumeID
	}
	var newestPath string
	var newestTime time.Time
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(projectsRoot, entry.Name(), resumeID+".jsonl")
		info, statErr := os.Stat(path)
		if statErr != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			continue
		}
		if newestPath == "" || info.ModTime().After(newestTime) {
			newestPath = path
			newestTime = info.ModTime()
		}
	}
	if newestPath != "" {
		return newestPath
	}
	return resumeID
}

func processCommandPath(o resolvedOptions) string {
	if strings.TrimSpace(o.Executable) != "" {
		return o.Executable
	}
	if strings.TrimSpace(o.PathToExecutable) != "" {
		return o.PathToExecutable
	}
	return o.CommandPath
}

func processClaudeCodeScriptPath(o resolvedOptions) string {
	if strings.TrimSpace(o.PathToExecutable) != "" {
		return o.PathToExecutable
	}
	return o.CommandPath
}

func processTransportSkillDefaults(o resolvedOptions) ([]string, []string, []string) {
	allowedTools := append([]string(nil), o.AllowedTools...)
	disallowedTools := append([]string(nil), o.DisallowedTools...)
	settingSources := append([]string(nil), o.SettingSources...)
	for _, name := range o.Skills.DisabledNames {
		if name == "" {
			continue
		}
		disallowedTools = appendStringOnce(disallowedTools, "Skill("+name+")")
	}

	switch o.Skills.Mode {
	case SkillModeAll:
		allowedTools = appendStringOnce(allowedTools, "Skill")
	case SkillModeOnly:
		for _, name := range o.Skills.Names {
			if name == "" {
				continue
			}
			allowedTools = appendStringOnce(allowedTools, "Skill("+name+")")
		}
	case SkillModeNone:
	default:
		return allowedTools, disallowedTools, settingSources
	}

	if len(settingSources) == 0 {
		settingSources = []string{"user", "project"}
	}
	return allowedTools, disallowedTools, settingSources
}

func appendStringOnce(values []string, value string) []string {
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}
func buildProcessTransportSettingsValue(o resolvedOptions) string {
	settings, ok, err := decodeInlineSettingsObject(o.Settings)
	if err != nil {
		return o.Settings
	}
	if !ok {
		settings = map[string]any{}
	}
	mergeAnyMap(settings, o.SettingsObject)
	if o.Sandbox != nil {
		settings["sandbox"] = sandboxSettingsMap(o.Sandbox)
	}
	if len(settings) == 0 {
		return o.Settings
	}
	return mustJSONString(settings)
}

func mergeAnyMap(dst map[string]any, src map[string]any) {
	for key, value := range src {
		dst[key] = value
	}
}

func sandboxSettingsMap(settings *SandboxSettings) map[string]any {
	if settings == nil {
		return nil
	}
	// SandboxSettings.MarshalJSON 已保留显式空 enabledPlatforms 并合并受控 Extra 字段。
	data, err := json.Marshal(settings)
	if err != nil {
		return map[string]any{}
	}
	value := map[string]any{}
	if err := json.Unmarshal(data, &value); err != nil {
		return map[string]any{}
	}
	// CC 将 network.allowedDomains 的“显式空数组”解释为拒绝全部网络。
	// Go 的切片无法区分 nil 与空数组，因此只要调用方提供了 network
	// 对象，就把缺省列表补成空数组，避免序列化后意外退化为放行全部。
	if settings.Network != nil {
		network, ok := value["network"].(map[string]any)
		if !ok {
			network = map[string]any{}
			value["network"] = network
		}
		if _, exists := network["allowedDomains"]; !exists {
			network["allowedDomains"] = []string{}
		}
		if _, exists := network["deniedDomains"]; !exists {
			network["deniedDomains"] = []string{}
		}
	}
	return value
}

func buildProcessTransportMCPConfigValue(o resolvedOptions) string {
	if strings.TrimSpace(o.MCPConfig) != "" {
		return o.MCPConfig
	}
	if len(o.MCPSerialized) == 0 {
		return ""
	}
	return mustJSONString(map[string]any{
		"mcpServers": o.MCPSerialized,
	})
}

func mustJSONString(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		return "{}"
	}
	return string(data)
}

const (
	nexusConfigDirEnv           = "NEXUS_CONFIG_DIR"
	processConfigDirEnv         = "CLAUDE_CONFIG_DIR"
	processFileCheckpointingEnv = "CLAUDE_CODE_ENABLE_SDK_FILE_CHECKPOINTING"
	processOAuthRefreshEnv      = "CLAUDE_CODE_SDK_HAS_OAUTH_REFRESH"

	nxsAgentSDKDiagnosticsEnvName               = "NEXUS_AGENT_SDK_DIAGNOSTICS"
	nxsAgentSDKDiagnosticsStreamProgressEnvName = "NEXUS_AGENT_SDK_DIAGNOSTICS_STREAM_PROGRESS"
	nxsAgentSDKDebugEnvName                     = "NEXUS_AGENT_SDK_DEBUG"
	nxsAgentSDKProviderDebugBodyEnvName         = "NEXUS_AGENT_SDK_PROVIDER_DEBUG_BODY"
)

func buildDirectConnectTransportConfig(o resolvedOptions) (transport.DirectConnectConfig, error) {
	if o.DirectConnect == nil {
		return transport.DirectConnectConfig{}, errors.New("client: direct connect config is not configured")
	}

	endpoint, err := transport.ParseDirectConnectURL(o.DirectConnect.URL)
	if err != nil {
		return transport.DirectConnectConfig{}, err
	}

	return transport.DirectConnectConfig{
		ServerURL:                       endpoint.ServerURL,
		AuthToken:                       endpoint.AuthToken,
		SessionKey:                      o.DirectConnect.SessionKey,
		CWD:                             o.CWD,
		PermissionMode:                  string(o.PermissionMode),
		AllowDangerouslySkipPermissions: o.AllowsDangerouslySkipPermissions(),
		DeleteSessionOnClose:            o.DirectConnect.DeleteSessionOnClose,
		HTTPClient:                      o.DirectConnect.HTTPClient,
		DialTimeout:                     o.DirectConnect.DialTimeout,
	}, nil
}

func buildProcessTransportConfig(o resolvedOptions) transport.ProcessConfig {
	processEnv := buildProcessTransportEnv(o)
	return transport.ProcessConfig{
		Supervision:    o.ProcessSupervision,
		CommandPath:    processCommandPath(o),
		CWD:            o.CWD,
		User:           o.User,
		MaxBufferSize:  o.MaxBufferSize,
		Args:           buildProcessTransportArgs(o),
		Env:            processEnv,
		EnvInheritance: string(o.EnvInheritance),
		UnsetEnv:       buildProcessTransportUnsetEnv(o),
		RequireClaudeRestricted: normalizedRuntimeKind(o.RuntimeKind) == RuntimeClaude &&
			(o.Sandbox != nil && o.Sandbox.RequireClaudeRestricted),
		RequireClaudeNativeSandbox: normalizedRuntimeKind(o.RuntimeKind) == RuntimeClaude &&
			(o.Sandbox != nil && o.Sandbox.RequireClaudeNativeSandbox),
		Stderr:             o.Stderr,
		Diagnostics:        processDiagnosticHandler(o.Diagnostics),
		SignalProcess:      o.ProcessSignalHandler,
		ControlWireDialect: processControlWireDialect(o),
	}
}

func buildProcessTransportEnv(o resolvedOptions) map[string]string {
	processEnv := map[string]string{}
	for key, value := range o.Env {
		processEnv[key] = value
	}
	applyNXSRuntimeDefaultEnv(processEnv, o)
	configDir := resolveConfigDir(processEnv)
	processEnv[nexusConfigDirEnv] = configDir
	// 仅 Claude Code 需要 CLAUDE_CONFIG_DIR 契约变量；nxs 只读 NEXUS_CONFIG_DIR
	// （调用方若在 o.Env 中显式传入 CLAUDE_CONFIG_DIR 仍会原样保留）。
	if normalizedRuntimeKind(o.RuntimeKind) == RuntimeClaude {
		processEnv[processConfigDirEnv] = configDir
	}
	if o.EnableFileCheckpointing {
		processEnv[processFileCheckpointingEnv] = "true"
	}
	if o.OAuthTokenHandler != nil {
		processEnv[processOAuthRefreshEnv] = "1"
	}
	if o.TraceContext != nil {
		if o.TraceContext.TraceParent != "" {
			processEnv["TRACEPARENT"] = o.TraceContext.TraceParent
		}
		if o.TraceContext.TraceState != "" {
			processEnv["TRACESTATE"] = o.TraceContext.TraceState
		}
	}
	return processEnv
}

func buildProcessTransportUnsetEnv(o resolvedOptions) []string {
	keys := append([]string(nil), o.UnsetEnv...)
	if normalizedRuntimeKind(o.RuntimeKind) == RuntimeNXS {
		// 通过真正的 UnsetEnv 移除宿主继承的调试开关，而不是注入空字符串占位污染子进程环境。
		for _, key := range []string{
			nxsAgentSDKDiagnosticsEnvName,
			nxsAgentSDKDebugEnvName,
			nxsAgentSDKProviderDebugBodyEnvName,
		} {
			if _, explicit := o.Env[key]; !explicit {
				keys = append(keys, key)
			}
		}
	}
	normalized := normalizeEnvKeyList(keys)
	sort.Strings(normalized)
	return normalized
}

func applyNXSRuntimeDefaultEnv(env map[string]string, o resolvedOptions) {
	if normalizedRuntimeKind(o.RuntimeKind) != RuntimeNXS {
		return
	}
	if o.RuntimeConfig == nil || o.RuntimeConfig.Diagnostics == nil || o.RuntimeConfig.Diagnostics.StreamProgress == nil {
		setDefaultProcessEnv(env, nxsAgentSDKDiagnosticsStreamProgressEnvName, "0")
	}
}

func setDefaultProcessEnv(env map[string]string, key string, value string) {
	if _, exists := env[key]; exists {
		return
	}
	env[key] = value
}

func processControlWireDialect(o resolvedOptions) transport.ControlWireDialect {
	if normalizedRuntimeKind(o.RuntimeKind) == RuntimeNXS {
		return transport.ControlWireDialectNXS
	}
	return transport.ControlWireDialectClaude
}

func resolveConfigDir(env map[string]string) string {
	if value := strings.TrimSpace(env[nexusConfigDirEnv]); value != "" {
		return value
	}
	if value := strings.TrimSpace(env[processConfigDirEnv]); value != "" {
		return value
	}
	if value := strings.TrimSpace(os.Getenv(nexusConfigDirEnv)); value != "" {
		return value
	}
	if value := strings.TrimSpace(os.Getenv(processConfigDirEnv)); value != "" {
		return value
	}
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".", ".nexus")
	}
	return filepath.Join(homeDir, ".nexus")
}

func processDiagnosticHandler(handler DiagnosticHandler) func(transport.ProcessDiagnosticEvent) {
	if handler == nil {
		return nil
	}
	return func(event transport.ProcessDiagnosticEvent) {
		handler(DiagnosticEvent{
			Component:  event.Component,
			Event:      event.Event,
			Attributes: cloneAnyMap(event.Attributes),
		})
	}
}
