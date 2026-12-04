package client

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/agent"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/hook"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/internal/jsonvalue"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/internal/mcpbridge"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/internal/transport"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/mcp"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/permission"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/supervision"
)

const (
	nxsCommandPathEnvName  = "NEXUS_NXS_COMMAND_PATH"
	maxW3CTraceStateLength = 512
)

func defaultInitializeTimeoutFromEnv() time.Duration {
	raw := strings.TrimSpace(os.Getenv(streamCloseTimeoutEnv))
	if raw == "" {
		return defaultInitializeTimeout
	}
	milliseconds, err := strconv.Atoi(raw)
	if err != nil || milliseconds <= 0 {
		return defaultInitializeTimeout
	}
	timeout := time.Duration(milliseconds) * time.Millisecond
	if timeout < defaultInitializeTimeout {
		return defaultInitializeTimeout
	}
	return timeout
}

func lookupOptionEnv(env map[string]string, key string) string {
	if value, ok := env[key]; ok {
		return value
	}
	return os.Getenv(key)
}

func diagnosticsToStderrEnabled(env map[string]string) bool {
	switch strings.ToLower(strings.TrimSpace(lookupOptionEnv(env, diagnosticsEnv))) {
	case "1", "true", "yes", "on", "stderr", "terminal", "debug":
		return true
	}
	switch strings.ToLower(strings.TrimSpace(lookupOptionEnv(env, debugEnv))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func stderrDiagnosticHandler(event DiagnosticEvent) {
	attributes := "{}"
	if len(event.Attributes) > 0 {
		if payload, err := json.Marshal(event.Attributes); err == nil {
			attributes = string(payload)
		}
	}
	fmt.Fprintf(
		os.Stderr,
		"[nexus-agent-sdk] component=%s event=%s attrs=%s\n",
		strings.TrimSpace(event.Component),
		strings.TrimSpace(event.Event),
		attributes,
	)
}

func hasStructuredSettings(o Options) bool {
	return len(o.SettingsObject) > 0 || o.Sandbox != nil
}

func decodeInlineSettingsObject(raw string) (map[string]any, bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, false, nil
	}
	if !strings.HasPrefix(trimmed, "{") {
		return nil, false, nil
	}
	var value map[string]any
	decoder := json.NewDecoder(strings.NewReader(trimmed))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return nil, true, fmt.Errorf("client: settings inline object is invalid JSON: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, true, fmt.Errorf("client: settings inline object contains trailing JSON values")
	}
	return value, true, nil
}

func (o Options) normalized() (Options, error) {
	result := o
	result.DirectConnect = cloneDirectConnectOptions(result.DirectConnect)
	result.Session.ID = strings.TrimSpace(result.Session.ID)
	result.System.File = strings.TrimSpace(result.System.File)
	result.MCP.Config = strings.TrimSpace(result.MCP.Config)
	result.Settings = strings.TrimSpace(result.Settings)
	result.Executable = strings.TrimSpace(result.Executable)
	result.PathToExecutable = strings.TrimSpace(result.PathToExecutable)
	result.CLIPath = strings.TrimSpace(result.CLIPath)
	if result.DirectConnect != nil {
		result.DirectConnect.URL = strings.TrimSpace(result.DirectConnect.URL)
	}
	if result.Runtime.InitializeTimeout <= 0 {
		result.Runtime.InitializeTimeout = defaultInitializeTimeoutFromEnv()
	}
	if result.Callbacks.Diagnostics == nil && diagnosticsToStderrEnabled(result.Env) {
		result.Callbacks.Diagnostics = stderrDiagnosticHandler
	}
	if err := result.resolveRuntimeCommand(); err != nil {
		return Options{}, err
	}
	if result.Runtime.Kind == RuntimeClaude && result.Session.Fork && result.Session.ID == "" {
		id, err := newSessionUUID()
		if err != nil {
			return Options{}, err
		}
		result.Session.ID = id
	}
	if result.System.Text != "" && result.System.File != "" {
		return Options{}, fmt.Errorf("client: system prompt text and system prompt file cannot be used together")
	}
	if result.System.Text != "" && result.System.Preset != nil {
		return Options{}, fmt.Errorf("client: system prompt text and system prompt preset cannot be used together")
	}
	if result.System.File != "" && result.System.Preset != nil {
		return Options{}, fmt.Errorf("client: system prompt file and system prompt preset cannot be used together")
	}
	if result.System.Preset != nil {
		preset := *result.System.Preset
		if preset.Preset == "" {
			preset.Preset = "nexus"
		}
		if preset.Preset != "nexus" {
			return Options{}, fmt.Errorf("client: unsupported system prompt preset %q", preset.Preset)
		}
		result.System.Preset = &preset
		if result.System.ExcludeDynamicSections == nil && preset.ExcludeDynamicSections != nil {
			value := *preset.ExcludeDynamicSections
			result.System.ExcludeDynamicSections = &value
		}
	}
	if result.Tools.Available != nil && result.Tools.Preset != nil {
		return Options{}, fmt.Errorf("client: tools and tools preset cannot be used together")
	}
	if result.Tools.Preset != nil {
		preset := *result.Tools.Preset
		if preset.Preset == "" {
			preset.Preset = "nexus"
		}
		if preset.Preset != "nexus" {
			return Options{}, fmt.Errorf("client: unsupported tools preset %q", preset.Preset)
		}
		result.Tools.Preset = &preset
	}
	skills, err := result.Skills.normalized()
	if err != nil {
		return Options{}, err
	}
	result.Skills = skills

	if result.Callbacks.PermissionHandler != nil {
		if result.Runtime.PermissionPromptToolName != "" && result.Runtime.PermissionPromptToolName != "stdio" {
			return Options{}, fmt.Errorf("client: permission handler requires permission prompt tool stdio")
		}
		result.Runtime.PermissionPromptToolName = "stdio"
	}
	if result.Runtime.PermissionMode == permission.ModeBypassPermissions {
		result.Runtime.AllowDangerouslySkipPermissions = true
	}
	if err := validateClaudeRestrictedOptions(result); err != nil {
		return Options{}, err
	}

	result.Env = cloneStringMap(result.Env)
	if result.Env == nil {
		result.Env = map[string]string{}
	}
	switch EnvInheritance(strings.TrimSpace(string(result.EnvInheritance))) {
	case EnvInheritDefault:
		result.EnvInheritance = EnvInheritDefault
	case EnvInheritMinimal:
		result.EnvInheritance = EnvInheritMinimal
	case EnvInheritNone:
		result.EnvInheritance = EnvInheritNone
	default:
		return Options{}, fmt.Errorf("client: unsupported env inheritance mode %q", result.EnvInheritance)
	}
	result.UnsetEnv = normalizeEnvKeyList(result.UnsetEnv)
	traceContext, err := normalizeTraceContext(result.TraceContext)
	if err != nil {
		return Options{}, err
	}
	result.TraceContext = traceContext
	if result.Runtime.RunEndCeiling < 0 {
		return Options{}, fmt.Errorf("client: run end ceiling cannot be negative")
	}
	if result.RuntimeConfig != nil {
		cfg := result.RuntimeConfig.Clone()
		if cfg.Version == 0 {
			cfg.Version = 1
		}
		if cfg.Version != 1 {
			return Options{}, fmt.Errorf("client: unsupported runtime config version %d", cfg.Version)
		}
		result.RuntimeConfig = cfg
	}
	result.ExtraArgs = cloneStringMap(result.ExtraArgs)
	if result.ExtraArgs == nil {
		result.ExtraArgs = map[string]string{}
	}
	for key := range result.ExtraArgs {
		if err := validateExtraFlagName(key); err != nil {
			return Options{}, err
		}
	}
	for _, key := range result.ExtraBoolArgs {
		if err := validateExtraFlagName(key); err != nil {
			return Options{}, err
		}
	}
	result.MCP.Servers = cloneMCPServerConfigs(result.MCP.Servers)
	if result.MCP.Servers == nil {
		result.MCP.Servers = map[string]mcp.ServerConfig{}
	}
	result.Hooks.Matchers = cloneHooks(result.Hooks.Matchers)
	if result.Hooks.Matchers == nil {
		result.Hooks.Matchers = map[hook.Event][]hook.Matcher{}
	}
	result.MCP.SDKServers = cloneSDKMCPServers(result.MCP.SDKServers)
	if result.MCP.SDKServers == nil {
		result.MCP.SDKServers = map[string]mcp.SDKMCPServer{}
	}
	result.Agents = cloneAgentDefinitions(result.Agents)
	if result.Agents == nil {
		result.Agents = map[string]agent.Definition{}
	}
	if result.MCP.Config == "" {
		for name, server := range result.MCP.SDKServers {
			if server == nil {
				continue
			}
			if _, exists := result.MCP.Servers[name]; exists {
				continue
			}
			result.MCP.Servers[name] = mcp.SDKServerConfig{
				Name:     name,
				Instance: server,
			}
		}
	}
	if result.OutputFormat != nil {
		if result.OutputFormat.Type != "" && result.OutputFormat.Type != OutputFormatTypeJSONSchema {
			return Options{}, fmt.Errorf("client: unsupported output format type %q", result.OutputFormat.Type)
		}
		if len(result.OutputFormat.Schema) == 0 {
			return Options{}, fmt.Errorf("client: output format schema is required")
		}
	}
	if result.MCP.Config != "" && len(result.MCP.Servers) > 0 {
		return Options{}, fmt.Errorf("client: mcp config path and MCP.Servers cannot be used together")
	}
	if hasStructuredSettings(result) {
		if _, ok, err := decodeInlineSettingsObject(result.Settings); err != nil {
			return Options{}, err
		} else if result.Settings != "" && !ok {
			return Options{}, fmt.Errorf("client: settings path cannot be combined with inline settings object or sandbox")
		}
	}
	if result.ToolConfig != nil && result.ToolConfig.AskUserQuestion != nil {
		switch result.ToolConfig.AskUserQuestion.PreviewFormat {
		case "", QuestionPreviewFormatMarkdown, QuestionPreviewFormatHTML:
		default:
			return Options{}, fmt.Errorf("client: unsupported AskUserQuestion preview format %q", result.ToolConfig.AskUserQuestion.PreviewFormat)
		}
	}
	if len(result.ExecutableArgs) > 0 && result.Executable == "" {
		return Options{}, fmt.Errorf("client: executable args require executable")
	}
	if result.Executable != "" && result.PathToExecutable == "" && result.CLIPath == "" {
		return Options{}, fmt.Errorf("client: executable requires path to Claude Code executable")
	}
	if len(result.MCP.Servers) > 0 {
		if _, _, err := mcpbridge.SerializeServers(result.MCP.Servers); err != nil {
			return Options{}, err
		}
	}
	if result.Runtime.Thinking != nil {
		switch result.Runtime.Thinking.Type {
		case ThinkingModeAdaptive, ThinkingModeDisabled:
		case ThinkingModeEnabled:
			if result.Runtime.Thinking.BudgetTokens <= 0 {
				return Options{}, fmt.Errorf("client: thinking enabled requires positive budget tokens")
			}
		default:
			return Options{}, fmt.Errorf("client: unsupported thinking mode %q", result.Runtime.Thinking.Type)
		}
		switch result.Runtime.Thinking.Display {
		case "":
		case ThinkingDisplaySummarized, ThinkingDisplayOmitted:
			if result.Runtime.Thinking.Type == ThinkingModeDisabled {
				return Options{}, fmt.Errorf("client: thinking display cannot be used when thinking is disabled")
			}
		default:
			return Options{}, fmt.Errorf("client: unsupported thinking display %q", result.Runtime.Thinking.Display)
		}
	}
	if result.ProcessSupervision != nil && (result.Transport != nil || result.DirectConnect != nil || strings.TrimSpace(result.User) != "" || result.Callbacks.ProcessSignalHandler != nil) {
		return Options{}, fmt.Errorf("client: process supervision requires local same-user transport without process signal overrides")
	}
	if result.Transport != nil && result.DirectConnect != nil {
		return Options{}, errTransportDirectConnectConflict
	}
	if result.DirectConnect != nil && result.DirectConnect.URL == "" {
		return Options{}, fmt.Errorf("client: direct connect url cannot be empty")
	}
	return result, nil
}

func newSessionUUID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", fmt.Errorf("client: generate fork session id: %w", err)
	}
	value[6] = value[6]&0x0f | 0x40
	value[8] = value[8]&0x3f | 0x80
	raw := hex.EncodeToString(value[:])
	return raw[:8] + "-" + raw[8:12] + "-" + raw[12:16] + "-" + raw[16:20] + "-" + raw[20:], nil
}

func (o *Options) resolveRuntimeCommand() error {
	resolver := defaultRuntimeCommandResolver()
	switch normalizedRuntimeKind(o.Runtime.Kind) {
	case RuntimeClaude:
		o.Runtime.Kind = RuntimeClaude
		if o.Transport != nil || o.DirectConnect != nil || hasExplicitRuntimeCommand(*o) {
			return nil
		}
		o.CLIPath = resolver.resolveClaudeCommandPath()
		return nil
	case RuntimeNXS:
		o.Runtime.Kind = RuntimeNXS
		if o.Transport != nil || o.DirectConnect != nil || hasExplicitRuntimeCommand(*o) {
			return nil
		}
		if override := strings.TrimSpace(os.Getenv(nxsCommandPathEnvName)); override != "" {
			o.CLIPath = override
			return nil
		}
		return fmt.Errorf("client: nxs runtime command path is required; set %s or WithCLIPath", nxsCommandPathEnvName)
	default:
		return fmt.Errorf("client: unsupported runtime kind %q", o.Runtime.Kind)
	}
}

func normalizedRuntimeKind(kind RuntimeKind) RuntimeKind {
	normalized := strings.TrimSpace(string(kind))
	switch strings.ToLower(normalized) {
	case "":
		return RuntimeNXS
	case string(RuntimeClaude), "claude-code", "claudecode":
		return RuntimeClaude
	case string(RuntimeNXS), "go", "go-native", "gonative":
		return RuntimeNXS
	default:
		return RuntimeKind(normalized)
	}
}

func hasExplicitRuntimeCommand(o Options) bool {
	return strings.TrimSpace(o.CLIPath) != "" ||
		strings.TrimSpace(o.Executable) != "" ||
		strings.TrimSpace(o.PathToExecutable) != ""
}

func (s SkillOptions) normalized() (SkillOptions, error) {
	result := SkillOptions{
		Mode:          s.Mode,
		Names:         normalizeSkillNames(s.Names),
		DisabledNames: normalizeSkillNames(s.DisabledNames),
	}
	result.Names = removeDisabledSkillNames(result.Names, result.DisabledNames)
	if result.Mode == SkillModeDefault && len(result.Names) > 0 {
		result.Mode = SkillModeOnly
	}
	switch result.Mode {
	case SkillModeDefault:
		result.Names = nil
	case SkillModeAll:
		if len(result.Names) > 0 {
			return SkillOptions{}, fmt.Errorf("client: skills mode all cannot include explicit names")
		}
	case SkillModeOnly:
		if len(result.Names) == 0 {
			result.Mode = SkillModeNone
		}
	case SkillModeNone:
		result.Names = nil
	default:
		return SkillOptions{}, fmt.Errorf("client: unsupported skills mode %q", result.Mode)
	}
	return result, nil
}

func removeDisabledSkillNames(names []string, disabledNames []string) []string {
	if len(names) == 0 || len(disabledNames) == 0 {
		return names
	}
	disabled := make(map[string]struct{}, len(disabledNames))
	for _, name := range disabledNames {
		disabled[strings.ToLower(strings.TrimSpace(name))] = struct{}{}
	}
	result := make([]string, 0, len(names))
	for _, name := range names {
		if _, blocked := disabled[strings.ToLower(strings.TrimSpace(name))]; !blocked {
			result = append(result, name)
		}
	}
	return result
}

func (s SkillOptions) controlValue() *[]string {
	switch s.Mode {
	case SkillModeAll:
		return nil
	case SkillModeOnly:
		names := append([]string(nil), s.Names...)
		return &names
	case SkillModeNone:
		names := []string{}
		return &names
	default:
		return nil
	}
}

func normalizeSkillNames(names []string) []string {
	if len(names) == 0 {
		return nil
	}
	seen := map[string]struct{}{}
	result := make([]string, 0, len(names))
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		key := strings.ToLower(name)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, name)
	}
	return result
}

type resolvedDirectConnectConfig struct {
	URL                  string
	SessionKey           string
	DeleteSessionOnClose bool
	DialTimeout          time.Duration
	HTTPClient           *http.Client
}

type resolvedSystemPromptPreset struct {
	Append string
}

type resolvedToolsPreset struct {
	Preset string
}

type resolvedThinkingConfig struct {
	Type         string
	BudgetTokens int
	Display      string
}

type resolvedOutputFormat struct {
	Type   string
	Schema map[string]any
}

type resolvedTaskBudget struct {
	Total int
}

type resolvedOptions struct {
	ProcessSupervision              supervision.Factory
	RuntimeKind                     RuntimeKind
	CommandPath                     string
	Executable                      string
	ExecutableArgs                  []string
	PathToExecutable                string
	CWD                             string
	User                            string
	MaxBufferSize                   int
	SystemPrompt                    string
	SystemPromptFile                string
	SystemPromptPreset              *resolvedSystemPromptPreset
	AppendSystemPrompt              string
	Tools                           []string
	ToolsPreset                     *resolvedToolsPreset
	AllowedTools                    []string
	DisallowedTools                 []string
	Skills                          SkillOptions
	PermissionMode                  permission.Mode
	AllowDangerouslySkipPermissions bool
	PermissionPromptToolName        string
	ContinueConversation            bool
	Resume                          string
	SessionID                       string
	ResumeSessionAt                 string
	SessionTitle                    string
	Agent                           string
	Model                           string
	FallbackModel                   string
	Betas                           []string
	MaxTurns                        int
	MaxBudgetUSD                    float64
	TaskBudget                      *resolvedTaskBudget
	PersistSession                  *bool
	Settings                        string
	SettingsObject                  map[string]any
	Sandbox                         *SandboxSettings
	SettingSources                  []string
	OutputFormat                    *resolvedOutputFormat
	ExcludeDynamicSections          *bool
	AdditionalDirectories           []string
	MCPConfig                       string
	MCPSerialized                   map[string]any
	StrictMCPConfig                 bool
	MaxThinkingTokens               int
	Thinking                        *resolvedThinkingConfig
	Effort                          string
	EnableFileCheckpointing         bool
	DirectConnect                   *resolvedDirectConnectConfig
	Env                             map[string]string
	EnvInheritance                  EnvInheritance
	UnsetEnv                        []string
	TraceContext                    *TraceContext
	RuntimeConfig                   *RuntimeConfig
	ExtraArgs                       map[string]string
	ExtraBoolArgs                   []string
	IncludeHookEvents               bool
	IncludePartialMessages          bool
	ForkSession                     bool
	OAuthTokenHandler               OAuthTokenHandler
	Stderr                          func(string)
	Diagnostics                     DiagnosticHandler
	ProcessSignalHandler            ProcessSignalHandler
	Debug                           bool
	DebugFile                       string
}

func (o resolvedOptions) OutputSchema() map[string]any {
	if o.OutputFormat != nil && len(o.OutputFormat.Schema) > 0 {
		return o.OutputFormat.Schema
	}
	return nil
}

func (o resolvedOptions) AllowsDangerouslySkipPermissions() bool {
	if o.AllowDangerouslySkipPermissions || o.PermissionMode == permission.ModeBypassPermissions {
		return true
	}
	for _, key := range o.ExtraBoolArgs {
		normalized := strings.TrimPrefix(strings.TrimSpace(key), "--")
		if normalized == "allow-dangerously-skip-permissions" || normalized == "dangerously-skip-permissions" {
			return true
		}
	}
	return false
}
func (o Options) directConnectConfig() (transport.DirectConnectConfig, error) {
	return buildDirectConnectTransportConfig(o.resolveOptionsLenient())
}

func (o Options) processConfig() transport.ProcessConfig {
	return buildProcessTransportConfig(o.resolveOptionsLenient())
}

func (o Options) buildArgs() []string {
	return buildProcessTransportArgs(o.resolveOptionsLenient())
}

func (o Options) allowsDangerouslySkipPermissions() bool {
	if o.Runtime.AllowDangerouslySkipPermissions || o.Runtime.PermissionMode == permission.ModeBypassPermissions {
		return true
	}
	for _, key := range o.ExtraBoolArgs {
		normalized := strings.TrimPrefix(strings.TrimSpace(key), "--")
		if normalized == "allow-dangerously-skip-permissions" || normalized == "dangerously-skip-permissions" {
			return true
		}
	}
	return false
}

func (o Options) outputSchema() map[string]any {
	if o.OutputFormat != nil && len(o.OutputFormat.Schema) > 0 {
		return o.OutputFormat.Schema
	}
	return nil
}

func (o Options) resolveOptions() (resolvedOptions, error) {
	return o.buildResolvedOptions(true)
}

func (o Options) resolveOptionsLenient() resolvedOptions {
	config, _ := o.buildResolvedOptions(false)
	return config
}

func (o Options) buildResolvedOptions(strictMCP bool) (resolvedOptions, error) {
	normalizedOptions, err := o.normalized()
	if err != nil {
		return resolvedOptions{}, err
	}
	o = normalizedOptions
	serializedServers, _, err := mcpbridge.SerializeServers(o.resolvedMCPServers())
	if err != nil && strictMCP {
		return resolvedOptions{}, err
	}
	if err != nil {
		serializedServers = map[string]any{}
	}

	var systemPromptPreset *resolvedSystemPromptPreset
	if o.System.Preset != nil {
		systemPromptPreset = &resolvedSystemPromptPreset{
			Append: o.System.Preset.Append,
		}
	}
	var toolsPreset *resolvedToolsPreset
	if o.Tools.Preset != nil {
		toolsPreset = &resolvedToolsPreset{Preset: o.Tools.Preset.Preset}
	}
	var taskBudget *resolvedTaskBudget
	if o.Runtime.TaskBudget != nil {
		taskBudget = &resolvedTaskBudget{Total: o.Runtime.TaskBudget.Total}
	}
	var thinking *resolvedThinkingConfig
	if o.Runtime.Thinking != nil {
		thinking = &resolvedThinkingConfig{
			Type:         string(o.Runtime.Thinking.Type),
			BudgetTokens: o.Runtime.Thinking.BudgetTokens,
			Display:      string(o.Runtime.Thinking.Display),
		}
	}
	var outputFormat *resolvedOutputFormat
	if o.OutputFormat != nil {
		outputFormat = &resolvedOutputFormat{
			Type:   string(o.OutputFormat.Type),
			Schema: cloneAnyMap(o.OutputFormat.Schema),
		}
	}
	var directConnect *resolvedDirectConnectConfig
	if o.DirectConnect != nil {
		directConnect = &resolvedDirectConnectConfig{
			URL:                  o.DirectConnect.URL,
			SessionKey:           o.DirectConnect.SessionKey,
			DeleteSessionOnClose: o.DirectConnect.DeleteSessionOnClose,
			DialTimeout:          o.DirectConnect.DialTimeout,
			HTTPClient:           o.DirectConnect.HTTPClient,
		}
	}

	appendSystemPrompt := combinedSystemAppendPrompt(o.System)
	if _, materialized := o.ExtraArgs["append-system-prompt-file"]; materialized {
		appendSystemPrompt = ""
	}
	return resolvedOptions{
		RuntimeKind:                     o.Runtime.Kind,
		CommandPath:                     o.CLIPath,
		Executable:                      o.Executable,
		ExecutableArgs:                  append([]string(nil), o.ExecutableArgs...),
		PathToExecutable:                o.PathToExecutable,
		CWD:                             o.CWD,
		User:                            o.User,
		MaxBufferSize:                   o.MaxBufferSize,
		SystemPrompt:                    o.System.Text,
		SystemPromptFile:                o.System.File,
		SystemPromptPreset:              systemPromptPreset,
		AppendSystemPrompt:              appendSystemPrompt,
		Tools:                           append([]string(nil), o.Tools.Available...),
		ToolsPreset:                     toolsPreset,
		AllowedTools:                    append([]string(nil), o.Tools.Allow...),
		DisallowedTools:                 append([]string(nil), o.Tools.Deny...),
		Skills:                          o.Skills,
		PermissionMode:                  o.Runtime.PermissionMode,
		AllowDangerouslySkipPermissions: o.Runtime.AllowDangerouslySkipPermissions,
		PermissionPromptToolName:        o.Runtime.PermissionPromptToolName,
		ContinueConversation:            o.Session.ContinueLatest,
		Resume:                          o.Session.ResumeID,
		SessionID:                       o.Session.ID,
		ResumeSessionAt:                 o.Session.ResumeAt,
		SessionTitle:                    o.Session.Title,
		Agent:                           o.Agent,
		Model:                           o.Model,
		FallbackModel:                   o.FallbackModel,
		Betas:                           append([]string(nil), o.Betas...),
		MaxTurns:                        o.Runtime.MaxTurns,
		MaxBudgetUSD:                    o.Runtime.MaxBudgetUSD,
		TaskBudget:                      taskBudget,
		PersistSession:                  cloneBoolPointer(o.Session.Persist),
		Settings:                        o.Settings,
		SettingsObject:                  jsonvalue.CloneMapPreserveTypedSlices(o.SettingsObject),
		Sandbox:                         cloneSandboxSettings(o.Sandbox),
		SettingSources:                  append([]string(nil), o.SettingSources...),
		OutputFormat:                    outputFormat,
		ExcludeDynamicSections:          cloneBoolPointer(o.System.ExcludeDynamicSections),
		AdditionalDirectories:           append([]string(nil), o.AdditionalDirectories...),
		MCPConfig:                       o.MCP.Config,
		MCPSerialized:                   serializedServers,
		StrictMCPConfig:                 o.MCP.StrictConfig,
		MaxThinkingTokens:               o.Runtime.MaxThinkingTokens,
		Thinking:                        thinking,
		Effort:                          string(o.Runtime.Effort),
		EnableFileCheckpointing:         o.Runtime.EnableFileCheckpointing,
		DirectConnect:                   directConnect,
		Env:                             cloneStringMap(o.Env),
		EnvInheritance:                  o.EnvInheritance,
		UnsetEnv:                        append([]string(nil), o.UnsetEnv...),
		TraceContext:                    cloneTraceContext(o.TraceContext),
		RuntimeConfig:                   o.RuntimeConfig.Clone(),
		ExtraArgs:                       cloneStringMap(o.ExtraArgs),
		ExtraBoolArgs:                   append([]string(nil), o.ExtraBoolArgs...),
		IncludeHookEvents:               o.Hooks.IncludeEvents,
		IncludePartialMessages:          o.IncludePartialMessages,
		ForkSession:                     o.Session.Fork,
		OAuthTokenHandler:               o.Callbacks.OAuthTokenHandler,
		Stderr:                          o.Callbacks.Stderr,
		Diagnostics:                     o.Callbacks.Diagnostics,
		ProcessSignalHandler:            o.Callbacks.ProcessSignalHandler,
		ProcessSupervision:              o.ProcessSupervision,
		Debug:                           o.Runtime.Debug,
		DebugFile:                       o.Runtime.DebugFile,
	}, nil
}

func normalizeEnvKeyList(keys []string) []string {
	if len(keys) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(keys))
	result := make([]string, 0, len(keys))
	for _, key := range keys {
		trimmed := strings.TrimSpace(key)
		if trimmed == "" {
			continue
		}
		if _, exists := seen[trimmed]; exists {
			continue
		}
		seen[trimmed] = struct{}{}
		result = append(result, trimmed)
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

// ShadowedPermissionTools 检查当配置了 PermissionHandler 时，哪些 Tools.Allow 规则会直接放行从而遮蔽审批回调。
// 返回排序去重后的宽泛放行规则列表，便于启动诊断告警与调用方自检。
func ShadowedPermissionTools(options Options) []string {
	if options.Callbacks.PermissionHandler == nil || len(options.Tools.Allow) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(options.Tools.Allow))
	shadowed := make([]string, 0, len(options.Tools.Allow))
	for _, rule := range options.Tools.Allow {
		trimmed := strings.TrimSpace(rule)
		if !isBroadPermissionAllowRule(trimmed) {
			continue
		}
		if _, exists := seen[trimmed]; exists {
			continue
		}
		seen[trimmed] = struct{}{}
		shadowed = append(shadowed, trimmed)
	}
	if len(shadowed) == 0 {
		return nil
	}
	sort.Strings(shadowed)
	return shadowed
}

// isBroadPermissionAllowRule 判断一条 allow 规则是否无条件放行整类工具（绕过 PermissionHandler）。
// 例如 "*"、无范围的裸工具名 "Bash" / "Edit" / "mcp__*"，或全通配作用域 "Bash(*)"。
func isBroadPermissionAllowRule(rule string) bool {
	if rule == "" {
		return false
	}
	if rule == "*" || strings.HasSuffix(rule, "*") && !strings.Contains(rule, "(") {
		return true
	}
	openIdx := strings.IndexByte(rule, '(')
	if openIdx < 0 {
		// 裸工具名（无括号作用域）会无条件放行该工具的全部调用。
		return true
	}
	if !strings.HasSuffix(rule, ")") {
		return false
	}
	scope := strings.TrimSpace(rule[openIdx+1 : len(rule)-1])
	return scope == "*" || scope == "**"
}

// validateExtraFlagName 校验 ExtraArgs / ExtraBoolArgs 的 CLI flag 名，
// 拒绝空串、前导短横线、等号、空白与控制字符，防止参数走私。
func validateExtraFlagName(flag string) error {
	if flag == "" {
		return fmt.Errorf("client: extra arg flag name cannot be empty")
	}
	for i := 0; i < len(flag); i++ {
		ch := flag[i]
		isAlphaNum := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9')
		if i == 0 && !isAlphaNum {
			return fmt.Errorf("client: invalid extra arg flag name %q", flag)
		}
		if !isAlphaNum && ch != '-' && ch != '_' && ch != '.' {
			return fmt.Errorf("client: invalid extra arg flag name %q", flag)
		}
	}
	return nil
}

func cloneTraceContext(tc *TraceContext) *TraceContext {
	if tc == nil {
		return nil
	}
	copied := *tc
	return &copied
}

// normalizeTraceContext 校验并返回克隆后的 W3C TraceContext。
func normalizeTraceContext(tc *TraceContext) (*TraceContext, error) {
	if tc == nil {
		return nil, nil
	}
	parent := strings.TrimSpace(tc.TraceParent)
	state := strings.TrimSpace(tc.TraceState)
	if parent == "" && state == "" {
		return nil, nil
	}
	if !isValidW3CTraceParent(parent) {
		return nil, fmt.Errorf("client: invalid W3C traceparent %q", parent)
	}
	if state != "" && !isValidW3CTraceState(state) {
		return nil, fmt.Errorf("client: invalid W3C tracestate")
	}
	return &TraceContext{
		TraceParent: strings.ToLower(parent),
		TraceState:  state,
	}, nil
}

// isValidW3CTraceParent 按 W3C Trace Context Level 1 校验 version-traceid-parentid-flags。
func isValidW3CTraceParent(value string) bool {
	parts := strings.Split(value, "-")
	if len(parts) != 4 {
		return false
	}
	version, traceID, parentID, flags := parts[0], parts[1], parts[2], parts[3]
	if len(version) != 2 || len(traceID) != 32 || len(parentID) != 16 || len(flags) != 2 {
		return false
	}
	if !isLowerOrMixedHex(version) || !isLowerOrMixedHex(traceID) ||
		!isLowerOrMixedHex(parentID) || !isLowerOrMixedHex(flags) {
		return false
	}
	if strings.EqualFold(version, "ff") {
		return false
	}
	if isAllHexZero(traceID) || isAllHexZero(parentID) {
		return false
	}
	return true
}

func isValidW3CTraceState(value string) bool {
	if len(value) > maxW3CTraceStateLength {
		return false
	}
	for i := 0; i < len(value); i++ {
		ch := value[i]
		if ch < 0x20 || ch > 0x7e {
			return false
		}
	}
	return true
}

func isLowerOrMixedHex(value string) bool {
	for i := 0; i < len(value); i++ {
		ch := value[i]
		if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F')) {
			return false
		}
	}
	return len(value) > 0
}

func isAllHexZero(value string) bool {
	for i := 0; i < len(value); i++ {
		if value[i] != '0' {
			return false
		}
	}
	return true
}
