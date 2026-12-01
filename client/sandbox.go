// INPUT: 当前连接代次确认的沙箱能力及宿主必需选项
// OUTPUT: 模型输入写入前的失败关闭检查
// POS: 沙箱启动与并发消息发送之间的准入边界
package client

import (
	"errors"
	"fmt"
	"strings"

	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/permission"
)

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
	if settings.RequireFileTools && !settings.RequireSandbox {
		return errors.New("文件工具沙箱要求同时启用必需沙箱")
	}
	if settings.RequireSearchTools && (!settings.RequireSandbox || !settings.RequireFileTools) {
		return errors.New("搜索工具沙箱要求同时启用必需沙箱和文件工具合同")
	}
	if settings.RequireMCPNetwork && (!settings.RequireSandbox || !opts.MCP.StrictConfig) {
		return errors.New("MCP 网络沙箱要求必需沙箱及显式 MCP 配置")
	}
	if settings.RequireMCPHelpers && (!settings.RequireSandbox || !opts.MCP.StrictConfig) {
		return errors.New("MCP 认证 helper 要求必需沙箱及显式 MCP 配置")
	}
	if settings.RequireMCPStdio && (!settings.RequireSandbox || !opts.MCP.StrictConfig) {
		return errors.New("MCP stdio 要求必需沙箱及显式 MCP 配置")
	}
	if settings.RequireMediaNetwork && (!settings.RequireSandbox || !settings.RequireFileTools || !settings.RequireMediaFiles) {
		return errors.New("媒体网络沙箱要求命令、文件工具和媒体文件合同")
	}
	if settings.RequireMediaFiles && (!settings.RequireSandbox || !settings.RequireFileTools) {
		return errors.New("媒体文件沙箱要求同时启用必需沙箱和文件工具合同")
	}
	if settings.RequireNotebookFiles && (!settings.RequireSandbox || !settings.RequireFileTools) {
		return errors.New("Notebook 文件沙箱要求同时启用必需沙箱和文件工具合同")
	}
	if settings.RequireSkillFiles && (!settings.RequireSandbox || !settings.RequireFileTools) {
		return errors.New("Skill 文件沙箱要求同时启用必需沙箱和文件工具合同")
	}
	if settings.RequireContextFiles && (!settings.RequireSandbox || !settings.RequireFileTools) {
		return errors.New("上下文文件沙箱要求同时启用必需沙箱和文件工具合同")
	}
	if settings.RequireProjectFiles && (!settings.RequireSandbox || !settings.RequireFileTools) {
		return errors.New("项目定义文件沙箱要求同时启用必需沙箱和文件工具合同")
	}
	if settings.RequireManagedPolicy && (!settings.RequireSandbox || !settings.RequireFileTools) {
		return errors.New("托管策略沙箱要求同时启用必需沙箱和文件工具合同")
	}
	if settings.RequireSettingsFiles && (!settings.RequireSandbox || !settings.RequireFileTools) {
		return errors.New("普通配置沙箱要求同时启用必需沙箱和文件工具合同")
	}
	if settings.RequireSettingsWrites && (!settings.RequireSandbox || !settings.RequireFileTools || !settings.RequireSettingsFiles) {
		return errors.New("普通配置写入沙箱要求同时启用必需沙箱、文件工具和普通配置读取合同")
	}
	if settings.RequireSandbox && normalizedRuntimeKind(opts.Runtime.Kind) != RuntimeNXS {
		return &UnsupportedCapabilityError{Capability: CapabilityRequiredSandbox}
	}
	if settings.RequireClaudeNativeSandbox && normalizedRuntimeKind(opts.Runtime.Kind) != RuntimeClaude {
		return &UnsupportedCapabilityError{Capability: CapabilityClaudeNativeSandbox}
	}
	return nil
}

// requireSandboxReadyForSend 独立于 connected 标记：transport 建立后仍可能正在握手。
// 普通会话保留既有启动语义；必需沙箱未确认时不得消费下一轮上下文或写入用户任务。
func (c *sessionCore) requireSandboxReadyForSend() error {
	if err := c.validateSandboxRequirements(); err != nil {
		return err
	}
	settings := c.optionsSnapshot().Sandbox
	if settings == nil {
		return nil
	}
	if settings.RequireSandbox && !c.supports(CapabilityRequiredSandbox) {
		return &UnsupportedCapabilityError{Capability: CapabilityRequiredSandbox}
	}
	if settings.RequireFileTools && !c.supports(CapabilitySandboxFileTools) {
		return &UnsupportedCapabilityError{Capability: CapabilitySandboxFileTools}
	}
	if settings.RequireSearchTools && !c.supports(CapabilitySandboxSearchTools) {
		return &UnsupportedCapabilityError{Capability: CapabilitySandboxSearchTools}
	}
	if settings.RequireMediaFiles && !c.supports(CapabilitySandboxMediaFiles) {
		return &UnsupportedCapabilityError{Capability: CapabilitySandboxMediaFiles}
	}
	if settings.RequireMCPNetwork && !c.supports(CapabilitySandboxMCPNetwork) {
		return &UnsupportedCapabilityError{Capability: CapabilitySandboxMCPNetwork}
	}
	if settings.RequireMCPHelpers && !c.supports(CapabilitySandboxMCPHelpers) {
		return &UnsupportedCapabilityError{Capability: CapabilitySandboxMCPHelpers}
	}
	if settings.RequireMCPStdio && !c.supports(CapabilitySandboxMCPStdio) {
		return &UnsupportedCapabilityError{Capability: CapabilitySandboxMCPStdio}
	}
	if settings.RequireMediaNetwork && !c.supports(CapabilitySandboxMediaNetwork) {
		return &UnsupportedCapabilityError{Capability: CapabilitySandboxMediaNetwork}
	}
	if settings.RequireNotebookFiles && !c.supports(CapabilitySandboxNotebookFiles) {
		return &UnsupportedCapabilityError{Capability: CapabilitySandboxNotebookFiles}
	}
	if settings.RequireSkillFiles && !c.supports(CapabilitySandboxSkillFiles) {
		return &UnsupportedCapabilityError{Capability: CapabilitySandboxSkillFiles}
	}
	if settings.RequireContextFiles && !c.supports(CapabilitySandboxContextFiles) {
		return &UnsupportedCapabilityError{Capability: CapabilitySandboxContextFiles}
	}
	if settings.RequireProjectFiles && !c.supports(CapabilitySandboxProjectFiles) {
		return &UnsupportedCapabilityError{Capability: CapabilitySandboxProjectFiles}
	}
	if settings.RequireManagedPolicy && !c.supports(CapabilitySandboxManagedPolicy) {
		return &UnsupportedCapabilityError{Capability: CapabilitySandboxManagedPolicy}
	}
	if settings.RequireSettingsFiles && !c.supports(CapabilitySandboxSettingsFiles) {
		return &UnsupportedCapabilityError{Capability: CapabilitySandboxSettingsFiles}
	}
	if settings.RequireSettingsWrites && !c.supports(CapabilitySandboxSettingsWrites) {
		return &UnsupportedCapabilityError{Capability: CapabilitySandboxSettingsWrites}
	}
	if settings.Resources != nil && !c.supports(CapabilitySandboxResources) {
		return &UnsupportedCapabilityError{Capability: CapabilitySandboxResources}
	}
	if settings.RequireClaudeNativeSandbox && !c.supports(CapabilityClaudeNativeSandbox) {
		return &UnsupportedCapabilityError{Capability: CapabilityClaudeNativeSandbox}
	}
	return nil
}
