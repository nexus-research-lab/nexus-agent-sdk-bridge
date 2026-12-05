package client

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"

	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/internal/transport"
)

// RuntimeLaunchSnapshot 表示脱敏后的 runtime 启动快照。
type RuntimeLaunchSnapshot struct {
	RuntimeKind        RuntimeKind                  `json:"runtime_kind"`
	Transport          string                       `json:"transport"`
	CommandPath        string                       `json:"command_path,omitempty"`
	Args               []string                     `json:"args,omitempty"`
	ArgFingerprint     string                       `json:"arg_fingerprint,omitempty"`
	CWD                string                       `json:"cwd,omitempty"`
	User               string                       `json:"user,omitempty"`
	EnvInheritance     string                       `json:"env_inheritance,omitempty"`
	EnvKeys            []string                     `json:"env_keys,omitempty"`
	EmptyEnvKeys       []string                     `json:"empty_env_keys,omitempty"`
	UnsetEnvKeys       []string                     `json:"unset_env_keys,omitempty"`
	ExplicitEnvKeys    []string                     `json:"explicit_env_keys,omitempty"`
	SDKEnvKeys         []string                     `json:"sdk_env_keys,omitempty"`
	EnvFingerprint     string                       `json:"env_fingerprint,omitempty"`
	ControlWireDialect string                       `json:"control_wire_dialect,omitempty"`
	DirectConnect      *DirectConnectLaunchSnapshot `json:"direct_connect,omitempty"`
	Fingerprint        OptionsFingerprint           `json:"fingerprint"`
}

// DirectConnectLaunchSnapshot 表示脱敏后的 direct-connect 启动快照。
type DirectConnectLaunchSnapshot struct {
	ServerURL            string `json:"server_url,omitempty"`
	SessionKey           string `json:"session_key,omitempty"`
	DeleteSessionOnClose bool   `json:"delete_session_on_close,omitempty"`
	DialTimeoutMillis    int64  `json:"dial_timeout_millis,omitempty"`
	AuthTokenPresent     bool   `json:"auth_token_present"`
	AuthTokenFingerprint string `json:"auth_token_fingerprint,omitempty"`
}

// OptionsFingerprint 表示可用于定位配置变化的脱敏指纹。
type OptionsFingerprint struct {
	Full             string `json:"full"`
	Launch           string `json:"launch"`
	RestartSensitive string `json:"restart_sensitive"`
	ProcessEnv       string `json:"process_env"`
	ToolPolicy       string `json:"tool_policy"`
	SandboxContract  string `json:"sandbox_contract"`
	MCPServers       string `json:"mcp_servers"`
	RuntimeControls  string `json:"runtime_controls"`
}

// RuntimeLaunchSnapshot 返回脱敏后的真实启动配置快照。
func (o Options) RuntimeLaunchSnapshot() (RuntimeLaunchSnapshot, error) {
	normalized, serializedMCP, err := o.resolveForLaunch(true)
	if err != nil {
		return RuntimeLaunchSnapshot{}, err
	}
	fingerprint := fingerprintOptions(normalized, serializedMCP)
	if normalized.DirectConnect != nil {
		return directConnectLaunchSnapshot(normalized, fingerprint)
	}
	config := buildProcessTransportConfig(normalized, serializedMCP)
	explicitEnvKeys, _ := partitionSortedStringMapKeys(normalized.Env)
	envKeys, emptyEnvKeys := partitionSortedStringMapKeys(config.Env)
	return RuntimeLaunchSnapshot{
		RuntimeKind:        normalized.Runtime.Kind,
		Transport:          "process",
		CommandPath:        config.CommandPath,
		Args:               transport.RedactDiagnosticArgs(config.Args),
		ArgFingerprint:     digestValue(config.Args),
		CWD:                strings.TrimSpace(config.CWD),
		User:               strings.TrimSpace(config.User),
		EnvInheritance:     config.EnvInheritance,
		EnvKeys:            envKeys,
		EmptyEnvKeys:       emptyEnvKeys,
		UnsetEnvKeys:       append([]string(nil), config.UnsetEnv...),
		ExplicitEnvKeys:    explicitEnvKeys,
		SDKEnvKeys:         subtractSortedStrings(envKeys, explicitEnvKeys),
		EnvFingerprint:     digestValue(config.Env),
		ControlWireDialect: string(config.ControlWireDialect),
		Fingerprint:        fingerprint,
	}, nil
}

// OptionsFingerprint 返回脱敏后的配置指纹。
func (o Options) OptionsFingerprint() (OptionsFingerprint, error) {
	normalized, serializedMCP, err := o.resolveForLaunch(true)
	if err != nil {
		return OptionsFingerprint{}, err
	}
	return fingerprintOptions(normalized, serializedMCP), nil
}

func directConnectLaunchSnapshot(
	o Options,
	fingerprint OptionsFingerprint,
) (RuntimeLaunchSnapshot, error) {
	config, err := buildDirectConnectTransportConfig(o)
	if err != nil {
		return RuntimeLaunchSnapshot{}, err
	}
	authToken := strings.TrimSpace(config.AuthToken)
	authTokenFingerprint := ""
	if authToken != "" {
		authTokenFingerprint = digestValue(config.AuthToken)
	}
	return RuntimeLaunchSnapshot{
		RuntimeKind: o.Runtime.Kind,
		Transport:   "direct_connect",
		CWD:         strings.TrimSpace(config.CWD),
		DirectConnect: &DirectConnectLaunchSnapshot{
			ServerURL:            strings.TrimSpace(config.ServerURL),
			SessionKey:           strings.TrimSpace(config.SessionKey),
			DeleteSessionOnClose: config.DeleteSessionOnClose,
			DialTimeoutMillis:    config.DialTimeout.Milliseconds(),
			AuthTokenPresent:     authToken != "",
			AuthTokenFingerprint: authTokenFingerprint,
		},
		Fingerprint: fingerprint,
	}, nil
}

func fingerprintOptions(o Options, serializedMCP map[string]any) OptionsFingerprint {
	processEnv := digestValue(map[string]any{
		"env":             buildProcessTransportEnv(o),
		"env_inheritance": string(o.EnvInheritance),
		"unset_env":       buildProcessTransportUnsetEnv(o),
	})
	toolPolicy := digestValue(map[string]any{
		"allowed_tools":    o.Tools.Allow,
		"disallowed_tools": o.Tools.Deny,
	})
	skillConfig := digestValue(map[string]any{
		"skills":                 o.Skills,
		"setting_sources":        o.SettingSources,
		"additional_directories": o.AdditionalDirectories,
	})
	sandboxContract := digestValue(sandboxContractFingerprintPayload(o.Sandbox))
	mcpServers := digestValue(serializedMCP)
	runtimeControls := digestValue(map[string]any{
		"permission_mode":      string(o.Runtime.PermissionMode),
		"model":                o.Model,
		"max_thinking_tokens":  o.Runtime.MaxThinkingTokens,
		"effort":               string(o.Runtime.Effort),
		"mcp_servers_digest":   mcpServers,
		"allow_skip_at_launch": o.allowsDangerouslySkipPermissions(),
	})
	launch := digestValue(runtimeLaunchFingerprintPayload(o, serializedMCP))
	restartSensitive := digestValue(map[string]any{
		"process_env":      processEnv,
		"tool_policy":      toolPolicy,
		"skill_config":     skillConfig,
		"sandbox_contract": sandboxContract,
		"runtime_config":   o.RuntimeConfig,
	})
	full := digestValue(map[string]any{
		"launch":            launch,
		"restart_sensitive": restartSensitive,
		"runtime_controls":  runtimeControls,
		"mcp_servers":       mcpServers,
	})
	return OptionsFingerprint{
		Full:             full,
		Launch:           launch,
		RestartSensitive: restartSensitive,
		ProcessEnv:       processEnv,
		ToolPolicy:       toolPolicy,
		SandboxContract:  sandboxContract,
		MCPServers:       mcpServers,
		RuntimeControls:  runtimeControls,
	}
}

// sandboxContractFingerprintPayload 显式保留不进入普通 settings 的 initialize 要求。
// 这些字段虽然不在进程 argv 中，但变化同样必须替换 runtime 连接。
func sandboxContractFingerprintPayload(settings *SandboxSettings) map[string]any {
	if settings == nil {
		return nil
	}
	payload := map[string]any{
		"resources":                     settings.Resources,
		"require_claude_restricted":     settings.RequireClaudeRestricted,
		"require_claude_native_sandbox": settings.RequireClaudeNativeSandbox,
	}
	for _, spec := range nxsSandboxCapabilitySpecs {
		if spec.fingerprintKey == "" {
			continue
		}
		payload[spec.fingerprintKey] = spec.enabled(settings)
	}
	return payload
}

func runtimeLaunchFingerprintPayload(o Options, serializedMCP map[string]any) map[string]any {
	payload := map[string]any{
		"runtime_kind":           string(o.Runtime.Kind),
		"command_path":           o.CLIPath,
		"executable":             o.Executable,
		"executable_args":        o.ExecutableArgs,
		"path_to_executable":     o.PathToExecutable,
		"cwd":                    o.CWD,
		"user":                   o.User,
		"args":                   buildProcessTransportArgs(o, serializedMCP),
		"env":                    buildProcessTransportEnv(o),
		"env_inheritance":        string(o.EnvInheritance),
		"unset_env":              buildProcessTransportUnsetEnv(o),
		"runtime_config":         o.RuntimeConfig,
		"direct_connect":         nil,
		"enable_checkpointing":   o.Runtime.EnableFileCheckpointing,
		"control_wire_dialect":   string(processControlWireDialect(o)),
		"include_partial_events": o.IncludePartialMessages,
	}
	if o.DirectConnect != nil {
		payload["direct_connect"] = map[string]any{
			"url":                     o.DirectConnect.URL,
			"session_key":             o.DirectConnect.SessionKey,
			"delete_session_on_close": o.DirectConnect.DeleteSessionOnClose,
			"dial_timeout":            o.DirectConnect.DialTimeout.String(),
		}
	}
	return payload
}

func partitionSortedStringMapKeys(input map[string]string) (nonEmpty []string, empty []string) {
	if len(input) == 0 {
		return nil, nil
	}
	for key, value := range input {
		if strings.TrimSpace(key) == "" {
			continue
		}
		if value == "" {
			empty = append(empty, key)
			continue
		}
		nonEmpty = append(nonEmpty, key)
	}
	sort.Strings(nonEmpty)
	sort.Strings(empty)
	return nonEmpty, empty
}

func subtractSortedStrings(left []string, right []string) []string {
	if len(left) == 0 {
		return nil
	}
	rightSet := make(map[string]struct{}, len(right))
	for _, value := range right {
		rightSet[value] = struct{}{}
	}
	result := make([]string, 0, len(left))
	for _, value := range left {
		if _, ok := rightSet[value]; ok {
			continue
		}
		result = append(result, value)
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

func digestValue(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		data = []byte("<unserializable>")
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])[:16]
}
