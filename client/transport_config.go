// INPUT: 宿主提供的 transport、进程信号、显式监督工厂和 direct-connect 配置。
// OUTPUT: 公开 transport 选项与可匹配的进程清理错误。
// POS: 产品到 Bridge 传输生命周期的公开配置边界。
package client

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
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

func buildProcessTransportArgs(o Options, serializedMCP map[string]any) []string {
	args := []string{}
	if strings.TrimSpace(o.Executable) != "" {
		args = append(args, o.ExecutableArgs...)
		if scriptPath := processClaudeCodeScriptPath(o); scriptPath != "" {
			args = append(args, scriptPath)
		}
	}
	if normalizedRuntimeKind(o.Runtime.Kind) == RuntimeClaude {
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
	case strings.TrimSpace(o.System.File) != "":
		args = appendCLIFlagValue(args, "--system-prompt-file", o.System.File)
	case o.System.Preset != nil:
		if o.System.Preset.Append != "" {
			args = appendCLIFlagValue(args, "--append-system-prompt", o.System.Preset.Append)
		}
	default:
		args = appendCLIFlagValue(args, "--system-prompt", o.System.Text)
	}
	if _, materialized := o.ExtraArgs["append-system-prompt-file"]; !materialized {
		if appendPrompt := combinedSystemAppendPrompt(o.System); appendPrompt != "" {
			args = appendCLIFlagValue(args, "--append-system-prompt", appendPrompt)
		}
	}

	if o.Tools.Available != nil {
		args = append(args, "--tools", strings.Join(o.Tools.Available, ","))
	} else if o.Tools.Preset != nil {
		args = append(args, "--tools", "default")
	}
	if len(effectiveAllowedTools) > 0 {
		args = append(args, "--allowedTools", strings.Join(effectiveAllowedTools, ","))
	}
	if len(effectiveDisallowedTools) > 0 {
		args = append(args, "--disallowedTools", strings.Join(effectiveDisallowedTools, ","))
	}
	if o.Runtime.MaxTurns > 0 {
		args = append(args, "--max-turns", strconv.Itoa(o.Runtime.MaxTurns))
	}
	if o.Runtime.MaxBudgetUSD > 0 {
		args = append(args, "--max-budget-usd", strconv.FormatFloat(o.Runtime.MaxBudgetUSD, 'f', -1, 64))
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
	if o.Runtime.PermissionPromptToolName != "" {
		args = appendCLIFlagValue(args, "--permission-prompt-tool", o.Runtime.PermissionPromptToolName)
	}
	if o.Runtime.PermissionMode != "" {
		args = appendCLIFlagValue(args, "--permission-mode", string(o.Runtime.PermissionMode))
	}
	if o.allowsDangerouslySkipPermissions() {
		args = append(args, "--allow-dangerously-skip-permissions")
	}
	if o.Session.ContinueLatest {
		args = append(args, "--continue")
	}
	if o.Session.ResumeID != "" {
		args = appendCLIFlagValue(args, "--resume", processResumeValue(o))
	}
	if o.Session.ID != "" {
		args = appendCLIFlagValue(args, "--session-id", o.Session.ID)
	}
	if o.Session.ResumeAt != "" {
		args = appendCLIFlagValue(args, "--resume-session-at", o.Session.ResumeAt)
	}
	if o.Session.Dir != "" {
		args = appendCLIFlagValue(args, "--session-dir", o.Session.Dir)
	}
	if o.Session.Title != "" {
		args = appendCLIFlagValue(args, "--name", o.Session.Title)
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
	if mcpConfigValue := buildProcessTransportMCPConfigValue(o.MCP.Config, serializedMCP); mcpConfigValue != "" {
		args = appendCLIFlagValue(args, "--mcp-config", mcpConfigValue)
	}
	if o.Runtime.TaskBudget != nil && o.Runtime.TaskBudget.Total > 0 {
		args = append(args, "--task-budget", strconv.Itoa(o.Runtime.TaskBudget.Total))
	}
	if o.Runtime.Thinking != nil {
		switch o.Runtime.Thinking.Type {
		case ThinkingModeAdaptive:
			args = append(args, "--thinking", "adaptive")
		case ThinkingModeDisabled:
			args = append(args, "--thinking", "disabled")
		case ThinkingModeEnabled:
			args = append(args, "--max-thinking-tokens", strconv.Itoa(o.Runtime.Thinking.BudgetTokens))
		}
		if o.Runtime.Thinking.Type != ThinkingModeDisabled && o.Runtime.Thinking.Display != "" {
			args = append(args, "--thinking-display", string(o.Runtime.Thinking.Display))
		}
	} else if o.Runtime.MaxThinkingTokens > 0 {
		args = append(args, "--max-thinking-tokens", strconv.Itoa(o.Runtime.MaxThinkingTokens))
	}
	if o.Runtime.Effort != "" {
		args = appendCLIFlagValue(args, "--effort", string(o.Runtime.Effort))
	}
	if schema := o.outputSchema(); len(schema) > 0 {
		args = appendCLIFlagValue(args, "--json-schema", mustJSONString(schema))
	}
	if o.Session.Persist != nil && !*o.Session.Persist {
		args = append(args, "--no-session-persistence")
	}
	if o.Hooks.IncludeEvents {
		args = append(args, "--include-hook-events")
	}
	if o.MCP.StrictConfig {
		args = append(args, "--strict-mcp-config")
	}
	if o.IncludePartialMessages {
		args = append(args, "--include-partial-messages")
	}
	if o.Session.Fork {
		args = append(args, "--fork-session")
	}
	if o.System.ExcludeDynamicSections != nil && *o.System.ExcludeDynamicSections {
		args = append(args, "--exclude-dynamic-system-prompt-sections")
	}
	if o.Runtime.Debug {
		args = append(args, "--debug")
	}
	if o.Runtime.DebugFile != "" {
		args = appendCLIFlagValue(args, "--debug-file", o.Runtime.DebugFile)
	}

	boolArgKeys := slices.Clone(o.ExtraBoolArgs)
	sort.Strings(boolArgKeys)
	for _, key := range boolArgKeys {
		args = append(args, "--"+key)
	}
	for _, key := range slices.Sorted(maps.Keys(o.ExtraArgs)) {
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

func processResumeValue(o Options) string {
	resumeID := strings.TrimSpace(o.Session.ResumeID)
	if normalizedRuntimeKind(o.Runtime.Kind) != RuntimeClaude ||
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

func processCommandPath(o Options) string {
	if strings.TrimSpace(o.Executable) != "" {
		return o.Executable
	}
	if strings.TrimSpace(o.PathToExecutable) != "" {
		return o.PathToExecutable
	}
	return o.CLIPath
}

func processClaudeCodeScriptPath(o Options) string {
	if strings.TrimSpace(o.PathToExecutable) != "" {
		return o.PathToExecutable
	}
	return o.CLIPath
}

func processTransportSkillDefaults(o Options) ([]string, []string, []string) {
	allowedTools := slices.Clone(o.Tools.Allow)
	disallowedTools := slices.Clone(o.Tools.Deny)
	settingSources := slices.Clone(o.SettingSources)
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
	if slices.Contains(values, value) {
		return values
	}
	return append(values, value)
}

func buildProcessTransportSettingsValue(o Options) string {
	settings, ok, err := decodeInlineSettingsObject(o.Settings)
	if err != nil {
		return o.Settings
	}
	if !ok {
		settings = map[string]any{}
	}
	maps.Copy(settings, o.SettingsObject)
	if o.Sandbox != nil {
		settings["sandbox"] = sandboxSettingsMap(o.Sandbox)
	}
	if len(settings) == 0 {
		return o.Settings
	}
	return mustJSONString(settings)
}

func sandboxSettingsMap(settings *SandboxSettings) map[string]any {
	if settings == nil {
		return nil
	}
	// SandboxSettings/SandboxNetworkConfig/SandboxFilesystemConfig 的 MarshalJSON 已补齐必填空数组与 Extra。
	data, err := json.Marshal(settings)
	if err != nil {
		return map[string]any{}
	}
	value := map[string]any{}
	if err := json.Unmarshal(data, &value); err != nil {
		return map[string]any{}
	}
	return value
}

func buildProcessTransportMCPConfigValue(mcpConfig string, serializedMCP map[string]any) string {
	if strings.TrimSpace(mcpConfig) != "" {
		return mcpConfig
	}
	if len(serializedMCP) == 0 {
		return ""
	}
	return mustJSONString(map[string]any{
		"mcpServers": serializedMCP,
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

func buildDirectConnectTransportConfig(o Options) (transport.DirectConnectConfig, error) {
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
		PermissionMode:                  string(o.Runtime.PermissionMode),
		AllowDangerouslySkipPermissions: o.allowsDangerouslySkipPermissions(),
		DeleteSessionOnClose:            o.DirectConnect.DeleteSessionOnClose,
		HTTPClient:                      o.DirectConnect.HTTPClient,
		DialTimeout:                     o.DirectConnect.DialTimeout,
	}, nil
}

func buildProcessTransportConfig(o Options, serializedMCP map[string]any) transport.ProcessConfig {
	return transport.ProcessConfig{
		Supervision:    o.ProcessSupervision,
		CommandPath:    processCommandPath(o),
		CWD:            o.CWD,
		User:           o.User,
		MaxBufferSize:  o.MaxBufferSize,
		Args:           buildProcessTransportArgs(o, serializedMCP),
		Env:            buildProcessTransportEnv(o),
		EnvInheritance: string(o.EnvInheritance),
		UnsetEnv:       buildProcessTransportUnsetEnv(o),
		RequireClaudeRestricted: normalizedRuntimeKind(o.Runtime.Kind) == RuntimeClaude &&
			(o.Sandbox != nil && o.Sandbox.RequireClaudeRestricted),
		RequireClaudeNativeSandbox: normalizedRuntimeKind(o.Runtime.Kind) == RuntimeClaude &&
			(o.Sandbox != nil && o.Sandbox.RequireClaudeNativeSandbox),
		Stderr:             o.Callbacks.Stderr,
		Diagnostics:        processDiagnosticHandler(o.Callbacks.Diagnostics),
		SignalProcess:      o.Callbacks.ProcessSignalHandler,
		ControlWireDialect: processControlWireDialect(o),
	}
}

func buildProcessTransportEnv(o Options) map[string]string {
	processEnv := maps.Clone(o.Env)
	if processEnv == nil {
		processEnv = map[string]string{}
	}
	applyNXSRuntimeDefaultEnv(processEnv, o)
	configDir := resolveConfigDir(processEnv)
	processEnv[nexusConfigDirEnv] = configDir
	// 仅 Claude Code 需要 CLAUDE_CONFIG_DIR 契约变量；nxs 只读 NEXUS_CONFIG_DIR
	// （调用方若在 o.Env 中显式传入 CLAUDE_CONFIG_DIR 仍会原样保留）。
	if normalizedRuntimeKind(o.Runtime.Kind) == RuntimeClaude {
		processEnv[processConfigDirEnv] = configDir
	}
	if o.Runtime.EnableFileCheckpointing {
		processEnv[processFileCheckpointingEnv] = "true"
	}
	if o.Callbacks.OAuthTokenHandler != nil {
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

func buildProcessTransportUnsetEnv(o Options) []string {
	keys := slices.Clone(o.UnsetEnv)
	if normalizedRuntimeKind(o.Runtime.Kind) == RuntimeNXS {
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
	normalized := dedupTrimmedStrings(keys, false)
	sort.Strings(normalized)
	return normalized
}

func applyNXSRuntimeDefaultEnv(env map[string]string, o Options) {
	if normalizedRuntimeKind(o.Runtime.Kind) != RuntimeNXS {
		return
	}
	if o.RuntimeConfig == nil || o.RuntimeConfig.Diagnostics == nil || o.RuntimeConfig.Diagnostics.StreamProgress == nil {
		if _, exists := env[nxsAgentSDKDiagnosticsStreamProgressEnvName]; !exists {
			env[nxsAgentSDKDiagnosticsStreamProgressEnvName] = "0"
		}
	}
}

func processControlWireDialect(o Options) transport.ControlWireDialect {
	if normalizedRuntimeKind(o.Runtime.Kind) == RuntimeNXS {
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
