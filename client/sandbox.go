package client

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/permission"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/protocol"
)

type nxsSandboxCapabilitySpec struct {
	capability         Capability
	protocolCapability string
	fingerprintKey     string
	enabled            func(*SandboxSettings) bool
	validate           func(Options, *SandboxSettings) error
	applyInit          func(*protocol.ControlRequest, *SandboxSettings)
}

// nxsSandboxCapabilitySpecs 是所有 nxs 沙箱子能力的唯一声明表，统一驱动
// 启动校验、initialize 协商字段、能力查询、发送准入和重启指纹。
var nxsSandboxCapabilitySpecs = []nxsSandboxCapabilitySpec{
	{
		capability:         CapabilityRequiredSandbox,
		protocolCapability: requiredSandboxProtocolCapability,
		fingerprintKey:     "require_sandbox",
		enabled:            func(s *SandboxSettings) bool { return s.RequireSandbox },
		applyInit:          func(req *protocol.ControlRequest, s *SandboxSettings) { req.RequiredSandbox = s.RequireSandbox },
	},
	{
		capability:         CapabilitySandboxFileTools,
		protocolCapability: sandboxFileToolsProtocolCapability,
		fingerprintKey:     "require_file_tools",
		enabled:            func(s *SandboxSettings) bool { return s.RequireFileTools },
		validate: func(_ Options, s *SandboxSettings) error {
			if !s.RequireSandbox {
				return errors.New("文件工具沙箱要求同时启用必需沙箱")
			}
			return nil
		},
		applyInit: func(req *protocol.ControlRequest, s *SandboxSettings) {
			req.RequiredSandboxFileTools = s.RequireFileTools
		},
	},
	{
		capability:         CapabilitySandboxSearchTools,
		protocolCapability: sandboxSearchToolsProtocolCapability,
		fingerprintKey:     "require_search_tools",
		enabled:            func(s *SandboxSettings) bool { return s.RequireSearchTools },
		validate: func(_ Options, s *SandboxSettings) error {
			if !s.RequireSandbox || !s.RequireFileTools {
				return errors.New("搜索工具沙箱要求同时启用必需沙箱和文件工具合同")
			}
			return nil
		},
		applyInit: func(req *protocol.ControlRequest, s *SandboxSettings) {
			req.RequiredSandboxSearchTools = s.RequireSearchTools
		},
	},
	{
		capability:         CapabilitySandboxMediaFiles,
		protocolCapability: sandboxMediaFilesProtocolCapability,
		fingerprintKey:     "require_media_files",
		enabled:            func(s *SandboxSettings) bool { return s.RequireMediaFiles },
		validate: func(_ Options, s *SandboxSettings) error {
			if !s.RequireSandbox || !s.RequireFileTools {
				return errors.New("媒体文件沙箱要求同时启用必需沙箱和文件工具合同")
			}
			return nil
		},
		applyInit: func(req *protocol.ControlRequest, s *SandboxSettings) {
			req.RequiredSandboxMediaFiles = s.RequireMediaFiles
		},
	},
	{
		capability:         CapabilitySandboxMediaNetwork,
		protocolCapability: sandboxMediaNetworkProtocolCapability,
		fingerprintKey:     "require_media_network",
		enabled:            func(s *SandboxSettings) bool { return s.RequireMediaNetwork },
		validate: func(_ Options, s *SandboxSettings) error {
			if !s.RequireSandbox || !s.RequireFileTools || !s.RequireMediaFiles {
				return errors.New("媒体网络沙箱要求命令、文件工具和媒体文件合同")
			}
			return nil
		},
		applyInit: func(req *protocol.ControlRequest, s *SandboxSettings) {
			req.RequiredSandboxMediaNetwork = s.RequireMediaNetwork
		},
	},
	{
		capability:         CapabilitySandboxMCPNetwork,
		protocolCapability: sandboxMCPNetworkProtocolCapability,
		fingerprintKey:     "require_mcp_network",
		enabled:            func(s *SandboxSettings) bool { return s.RequireMCPNetwork },
		validate: func(o Options, s *SandboxSettings) error {
			if !s.RequireSandbox || !o.MCP.StrictConfig {
				return errors.New("MCP 网络沙箱要求必需沙箱及显式 MCP 配置")
			}
			return nil
		},
		applyInit: func(req *protocol.ControlRequest, s *SandboxSettings) {
			req.RequiredSandboxMCPNetwork = s.RequireMCPNetwork
		},
	},
	{
		capability:         CapabilitySandboxMCPHelpers,
		protocolCapability: sandboxMCPHelpersProtocolCapability,
		fingerprintKey:     "require_mcp_helpers",
		enabled:            func(s *SandboxSettings) bool { return s.RequireMCPHelpers },
		validate: func(o Options, s *SandboxSettings) error {
			if !s.RequireSandbox || !o.MCP.StrictConfig {
				return errors.New("MCP 认证 helper 要求必需沙箱及显式 MCP 配置")
			}
			return nil
		},
		applyInit: func(req *protocol.ControlRequest, s *SandboxSettings) {
			req.RequiredSandboxMCPHelpers = s.RequireMCPHelpers
		},
	},
	{
		capability:         CapabilitySandboxMCPStdio,
		protocolCapability: sandboxMCPStdioProtocolCapability,
		fingerprintKey:     "require_mcp_stdio",
		enabled:            func(s *SandboxSettings) bool { return s.RequireMCPStdio },
		validate: func(o Options, s *SandboxSettings) error {
			if !s.RequireSandbox || !o.MCP.StrictConfig {
				return errors.New("MCP stdio 要求必需沙箱及显式 MCP 配置")
			}
			return nil
		},
		applyInit: func(req *protocol.ControlRequest, s *SandboxSettings) {
			req.RequiredSandboxMCPStdio = s.RequireMCPStdio
		},
	},
	{
		capability:         CapabilitySandboxNotebookFiles,
		protocolCapability: sandboxNotebookFilesProtocolCapability,
		fingerprintKey:     "require_notebook_files",
		enabled:            func(s *SandboxSettings) bool { return s.RequireNotebookFiles },
		validate: func(_ Options, s *SandboxSettings) error {
			if !s.RequireSandbox || !s.RequireFileTools {
				return errors.New("Notebook 文件沙箱要求同时启用必需沙箱和文件工具合同")
			}
			return nil
		},
		applyInit: func(req *protocol.ControlRequest, s *SandboxSettings) {
			req.RequiredSandboxNotebookFiles = s.RequireNotebookFiles
		},
	},
	{
		capability:         CapabilitySandboxSkillFiles,
		protocolCapability: sandboxSkillFilesProtocolCapability,
		fingerprintKey:     "require_skill_files",
		enabled:            func(s *SandboxSettings) bool { return s.RequireSkillFiles },
		validate: func(_ Options, s *SandboxSettings) error {
			if !s.RequireSandbox || !s.RequireFileTools {
				return errors.New("Skill 文件沙箱要求同时启用必需沙箱和文件工具合同")
			}
			return nil
		},
		applyInit: func(req *protocol.ControlRequest, s *SandboxSettings) {
			req.RequiredSandboxSkillFiles = s.RequireSkillFiles
		},
	},
	{
		capability:         CapabilitySandboxContextFiles,
		protocolCapability: sandboxContextFilesProtocolCapability,
		fingerprintKey:     "require_context_files",
		enabled:            func(s *SandboxSettings) bool { return s.RequireContextFiles },
		validate: func(_ Options, s *SandboxSettings) error {
			if !s.RequireSandbox || !s.RequireFileTools {
				return errors.New("上下文文件沙箱要求同时启用必需沙箱和文件工具合同")
			}
			return nil
		},
		applyInit: func(req *protocol.ControlRequest, s *SandboxSettings) {
			req.RequiredSandboxContextFiles = s.RequireContextFiles
		},
	},
	{
		capability:         CapabilitySandboxProjectFiles,
		protocolCapability: sandboxProjectFilesProtocolCapability,
		fingerprintKey:     "require_project_files",
		enabled:            func(s *SandboxSettings) bool { return s.RequireProjectFiles },
		validate: func(_ Options, s *SandboxSettings) error {
			if !s.RequireSandbox || !s.RequireFileTools {
				return errors.New("项目定义文件沙箱要求同时启用必需沙箱和文件工具合同")
			}
			return nil
		},
		applyInit: func(req *protocol.ControlRequest, s *SandboxSettings) {
			req.RequiredSandboxProjectFiles = s.RequireProjectFiles
		},
	},
	{
		capability:         CapabilitySandboxManagedPolicy,
		protocolCapability: sandboxManagedPolicyProtocolCapability,
		fingerprintKey:     "require_managed_policy",
		enabled:            func(s *SandboxSettings) bool { return s.RequireManagedPolicy },
		validate: func(_ Options, s *SandboxSettings) error {
			if !s.RequireSandbox || !s.RequireFileTools {
				return errors.New("托管策略沙箱要求同时启用必需沙箱和文件工具合同")
			}
			return nil
		},
		applyInit: func(req *protocol.ControlRequest, s *SandboxSettings) {
			req.RequiredSandboxManagedPolicy = s.RequireManagedPolicy
		},
	},
	{
		capability:         CapabilitySandboxSettingsFiles,
		protocolCapability: sandboxSettingsFilesProtocolCapability,
		fingerprintKey:     "require_settings_files",
		enabled:            func(s *SandboxSettings) bool { return s.RequireSettingsFiles },
		validate: func(_ Options, s *SandboxSettings) error {
			if !s.RequireSandbox || !s.RequireFileTools {
				return errors.New("普通配置沙箱要求同时启用必需沙箱和文件工具合同")
			}
			return nil
		},
		applyInit: func(req *protocol.ControlRequest, s *SandboxSettings) {
			req.RequiredSandboxSettingsFiles = s.RequireSettingsFiles
		},
	},
	{
		capability:         CapabilitySandboxSettingsWrites,
		protocolCapability: sandboxSettingsWritesProtocolCapability,
		fingerprintKey:     "require_settings_writes",
		enabled:            func(s *SandboxSettings) bool { return s.RequireSettingsWrites },
		validate: func(_ Options, s *SandboxSettings) error {
			if !s.RequireSandbox || !s.RequireFileTools || !s.RequireSettingsFiles {
				return errors.New("普通配置写入沙箱要求同时启用必需沙箱、文件工具和普通配置读取合同")
			}
			return nil
		},
		applyInit: func(req *protocol.ControlRequest, s *SandboxSettings) {
			req.RequiredSandboxSettingsWrites = s.RequireSettingsWrites
		},
	},
	{
		capability:         CapabilitySandboxResources,
		protocolCapability: sandboxResourcesProtocolCapability,
		enabled:            func(s *SandboxSettings) bool { return s.Resources != nil },
		applyInit:          func(req *protocol.ControlRequest, s *SandboxSettings) { req.RequiredSandboxResources = s.Resources },
	},
}

func nxsSandboxProtocolCapability(capability Capability) (string, bool) {
	for _, spec := range nxsSandboxCapabilitySpecs {
		if spec.capability == capability {
			return spec.protocolCapability, true
		}
	}
	return "", false
}

// claudeRestrictedRequired 报告宿主是否选择了 Claude Code 原生受限启动合同。
// 它不会从无类型的额外参数推断该合同。
func claudeRestrictedRequired(options Options) bool {
	return options.Sandbox != nil && options.Sandbox.RequireClaudeRestricted
}

// claudeNativeSandboxRequired 报告宿主是否要求 Claude 的原生命令沙箱。
func claudeNativeSandboxRequired(options Options) bool {
	return options.Sandbox != nil && options.Sandbox.RequireClaudeNativeSandbox
}

func normalizeCLIArgName(arg string) string {
	normalized := strings.TrimLeft(strings.TrimSpace(arg), "-")
	if name, _, hasValue := strings.Cut(normalized, "="); hasValue {
		return strings.TrimSpace(name)
	}
	return normalized
}

func isBypassPermissionFlag(name string) bool {
	return name == "dangerously-skip-permissions" || name == "allow-dangerously-skip-permissions"
}

// validateClaudeRestrictedOptions 在启动 transport 前校验 Claude 专属的类型化
// 启动合同。标记的实际执行仍由 Claude 负责；Bridge 只证明将以该参数启动所选程序。
func validateClaudeRestrictedOptions(options Options) error {
	settings := options.Sandbox
	if settings != nil && settings.RequireClaudeNativeSandbox {
		if normalizedRuntimeKind(options.Runtime.Kind) != RuntimeClaude {
			return &UnsupportedCapabilityError{Capability: CapabilityClaudeNativeSandbox}
		}
		if settings.RequireClaudeRestricted {
			return errors.New("client: Claude native sandbox cannot be combined with --restricted tool mode")
		}
		if options.Runtime.PermissionMode == permission.ModeBypassPermissions || options.Runtime.AllowDangerouslySkipPermissions {
			return errors.New("client: Claude native sandbox cannot be combined with bypass permissions")
		}
		if settings.Enabled == nil || !*settings.Enabled {
			return errors.New("client: Claude native sandbox requires sandbox.enabled=true")
		}
		if settings.FailIfUnavailable == nil || !*settings.FailIfUnavailable {
			return errors.New("client: Claude native sandbox requires sandbox.failIfUnavailable=true")
		}
		if settings.AllowUnsandboxedCommands == nil || *settings.AllowUnsandboxedCommands {
			return errors.New("client: Claude native sandbox must reject unsandboxed commands")
		}
		for _, arg := range options.ExtraBoolArgs {
			normalized := normalizeCLIArgName(arg)
			if isBypassPermissionFlag(normalized) {
				return errors.New("client: Claude native sandbox cannot be combined with bypass permissions")
			}
			if normalized == "settings" {
				return errors.New("client: Claude native sandbox settings cannot be overridden by ExtraBoolArgs")
			}
		}
		for key := range options.ExtraArgs {
			normalized := normalizeCLIArgName(key)
			if isBypassPermissionFlag(normalized) {
				return errors.New("client: Claude native sandbox cannot be combined with bypass permissions")
			}
			if normalized == "settings" {
				return errors.New("client: Claude native sandbox settings cannot be overridden by ExtraArgs")
			}
		}
	}
	if settings == nil || !settings.RequireClaudeRestricted {
		for _, arg := range options.ExtraBoolArgs {
			if normalizeCLIArgName(arg) == "restricted" {
				return fmt.Errorf("client: Claude --restricted must be requested with SandboxSettings.RequireClaudeRestricted")
			}
		}
		for key := range options.ExtraArgs {
			if normalizeCLIArgName(key) == "restricted" {
				return fmt.Errorf("client: Claude --restricted must be requested with SandboxSettings.RequireClaudeRestricted")
			}
		}
		return nil
	}
	if normalizedRuntimeKind(options.Runtime.Kind) != RuntimeClaude {
		return &UnsupportedCapabilityError{Capability: CapabilityClaudeRestricted}
	}
	if options.Runtime.PermissionMode == permission.ModeBypassPermissions || options.Runtime.AllowDangerouslySkipPermissions {
		return errors.New("client: Claude restricted mode cannot be combined with bypass permissions")
	}
	for _, arg := range options.ExtraBoolArgs {
		normalized := normalizeCLIArgName(arg)
		if normalized == "restricted" {
			return errors.New("client: Claude --restricted must be supplied by SandboxSettings.RequireClaudeRestricted exactly once")
		}
		if isBypassPermissionFlag(normalized) {
			return errors.New("client: Claude restricted mode cannot be combined with bypass permissions")
		}
	}
	for key := range options.ExtraArgs {
		normalized := normalizeCLIArgName(key)
		if normalized == "restricted" {
			return errors.New("client: Claude --restricted must be supplied by SandboxSettings.RequireClaudeRestricted exactly once")
		}
		if isBypassPermissionFlag(normalized) {
			return errors.New("client: Claude restricted mode cannot be combined with bypass permissions")
		}
	}
	return nil
}

// validateSandboxRequirements 拒绝互相矛盾的要求，以及未实现该协议的运行时。
func (c *sessionCore) validateSandboxRequirements() error {
	opts := c.optionsSnapshot()
	if err := validateClaudeRestrictedOptions(opts); err != nil {
		return err
	}
	settings := opts.Sandbox
	if settings == nil {
		return nil
	}
	if err := validateSandboxResources(settings); err != nil {
		return err
	}
	for _, spec := range nxsSandboxCapabilitySpecs {
		if !spec.enabled(settings) || spec.validate == nil {
			continue
		}
		if err := spec.validate(opts, settings); err != nil {
			return err
		}
	}
	if settings.RequireSandbox && normalizedRuntimeKind(opts.Runtime.Kind) != RuntimeNXS {
		return &UnsupportedCapabilityError{Capability: CapabilityRequiredSandbox}
	}
	return nil
}

// requireSandboxReadyForSend 独立于 connected 标记：transport 建立后仍可能正在握手。
// 普通会话保留既有启动语义；必需沙箱未确认时不得消费下一轮上下文或写入用户任务。
func (c *sessionCore) requireSandboxReadyForSend() error {
	if err := c.validateSandboxRequirements(); err != nil {
		return err
	}
	opts := c.optionsSnapshot()
	settings := opts.Sandbox
	if settings == nil {
		return nil
	}
	kind := normalizedRuntimeKind(opts.Runtime.Kind)
	protocolCapabilities := c.lifecycle.initializeResponseValue().ProtocolCapabilities
	for _, spec := range nxsSandboxCapabilitySpecs {
		if !spec.enabled(settings) {
			continue
		}
		if kind != RuntimeNXS || !slices.Contains(protocolCapabilities, spec.protocolCapability) {
			return &UnsupportedCapabilityError{Capability: spec.capability}
		}
	}
	if settings.RequireClaudeNativeSandbox && kind != RuntimeClaude {
		return &UnsupportedCapabilityError{Capability: CapabilityClaudeNativeSandbox}
	}
	return nil
}

// SandboxResourcePolicy 与 initialize 线格式共用唯一类型定义。
type SandboxResourcePolicy = protocol.SandboxResourcePolicy
type SandboxWriteScope = protocol.SandboxWriteScope

const (
	SandboxWriteScopeReadOnly       = protocol.SandboxWriteScopeReadOnly
	SandboxWriteScopeWorkspaceWrite = protocol.SandboxWriteScopeWorkspaceWrite
)

// validateSandboxResources 不让错误合同通过旧字段或普通 settings 降级。
func validateSandboxResources(settings *SandboxSettings) error {
	if settings.Resources == nil {
		return nil
	}
	if !settings.RequireSandbox || !settings.RequireFileTools {
		return errors.New("sandbox resources require command and file sandbox requirements")
	}
	if err := settings.Resources.Validate(); err != nil {
		return err
	}
	if settings.AllowUnsandboxedCommands != nil && *settings.AllowUnsandboxedCommands {
		return errors.New("sandbox resources do not allow unsandboxed commands")
	}
	if settings.Resources.WriteScope == SandboxWriteScopeReadOnly && settings.Filesystem != nil && len(settings.Filesystem.AllowWrite) != 0 {
		return errors.New("read-only sandbox resources cannot include write grants")
	}
	return nil
}
