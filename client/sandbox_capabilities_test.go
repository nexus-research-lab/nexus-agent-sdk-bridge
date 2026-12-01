// INPUT: 所有 nxs 分项沙箱能力、可信宿主要求与运行时握手响应。
// OUTPUT: 验证宿主选项边界、指纹、依赖校验、拒绝 Claude、初始化协商与消息路径守卫。
// POS: Bridge nxs 沙箱分项能力矩阵的统一表驱动回归。
package client

import (
	"context"
	"errors"
	"testing"
	"time"
)

type sandboxCapabilityCase struct {
	name        string
	capability  Capability
	protocolCap string
	extraKey    string
	initField   string
	strictMCP   bool
	baseCaps    []string
	configure   func(*SandboxSettings)
	disable     func(*SandboxSettings)
	isEnabled   func(*SandboxSettings) bool
	invalidOpts func() []Options
}

func allNXSSandboxCapabilityCases() []sandboxCapabilityCase {
	fileToolInvalid := func(set func(*SandboxSettings)) func() []Options {
		return func() []Options {
			a, b := &SandboxSettings{}, &SandboxSettings{RequireSandbox: true}
			set(a)
			set(b)
			return []Options{{Sandbox: a}, {Sandbox: b}}
		}
	}
	mcpInvalid := func(set func(*SandboxSettings)) func() []Options {
		return func() []Options {
			a, b := &SandboxSettings{}, &SandboxSettings{RequireSandbox: true}
			set(a)
			set(b)
			return []Options{
				{MCP: MCPOptions{StrictConfig: true}, Sandbox: a},
				{MCP: MCPOptions{StrictConfig: false}, Sandbox: b},
			}
		}
	}

	return []sandboxCapabilityCase{
		{
			name: "file_tools", capability: CapabilitySandboxFileTools, protocolCap: sandboxFileToolsProtocolCapability,
			extraKey: "requireFileTools", initField: "required_sandbox_file_tools",
			baseCaps:  []string{requiredSandboxProtocolCapability},
			configure: func(s *SandboxSettings) { s.RequireSandbox = true; s.RequireFileTools = true },
			disable:   func(s *SandboxSettings) { s.RequireFileTools = false },
			isEnabled: func(s *SandboxSettings) bool { return s.RequireFileTools },
			invalidOpts: func() []Options {
				return []Options{{Sandbox: &SandboxSettings{RequireFileTools: true}}}
			},
		},
		{
			name: "search_tools", capability: CapabilitySandboxSearchTools, protocolCap: sandboxSearchToolsProtocolCapability,
			extraKey: "requireSearchTools", initField: "required_sandbox_search_tools",
			baseCaps: []string{requiredSandboxProtocolCapability, sandboxFileToolsProtocolCapability},
			configure: func(s *SandboxSettings) {
				s.RequireSandbox = true
				s.RequireFileTools = true
				s.RequireSearchTools = true
			},
			disable:     func(s *SandboxSettings) { s.RequireSearchTools = false },
			isEnabled:   func(s *SandboxSettings) bool { return s.RequireSearchTools },
			invalidOpts: fileToolInvalid(func(s *SandboxSettings) { s.RequireSearchTools = true }),
		},
		{
			name: "media_files", capability: CapabilitySandboxMediaFiles, protocolCap: sandboxMediaFilesProtocolCapability,
			extraKey: "requireMediaFiles", initField: "required_sandbox_media_files",
			baseCaps: []string{requiredSandboxProtocolCapability, sandboxFileToolsProtocolCapability},
			configure: func(s *SandboxSettings) {
				s.RequireSandbox = true
				s.RequireFileTools = true
				s.RequireMediaFiles = true
			},
			disable:     func(s *SandboxSettings) { s.RequireMediaFiles = false },
			isEnabled:   func(s *SandboxSettings) bool { return s.RequireMediaFiles },
			invalidOpts: fileToolInvalid(func(s *SandboxSettings) { s.RequireMediaFiles = true }),
		},
		{
			name: "media_network", capability: CapabilitySandboxMediaNetwork, protocolCap: sandboxMediaNetworkProtocolCapability,
			extraKey: "requireMediaNetwork", initField: "required_sandbox_media_network",
			baseCaps: []string{requiredSandboxProtocolCapability, sandboxFileToolsProtocolCapability, sandboxMediaFilesProtocolCapability},
			configure: func(s *SandboxSettings) {
				s.RequireSandbox, s.RequireFileTools, s.RequireMediaFiles, s.RequireMediaNetwork = true, true, true, true
			},
			disable:   func(s *SandboxSettings) { s.RequireMediaNetwork = false },
			isEnabled: func(s *SandboxSettings) bool { return s.RequireMediaNetwork },
			invalidOpts: func() []Options {
				return []Options{
					{Sandbox: &SandboxSettings{RequireMediaNetwork: true}},
					{Sandbox: &SandboxSettings{RequireSandbox: true, RequireMediaNetwork: true}},
					{Sandbox: &SandboxSettings{RequireSandbox: true, RequireFileTools: true, RequireMediaNetwork: true}},
				}
			},
		},
		{
			name: "mcp_network", capability: CapabilitySandboxMCPNetwork, protocolCap: sandboxMCPNetworkProtocolCapability,
			extraKey: "requireMCPNetwork", initField: "required_sandbox_mcp_network", strictMCP: true,
			baseCaps:    []string{requiredSandboxProtocolCapability},
			configure:   func(s *SandboxSettings) { s.RequireSandbox = true; s.RequireMCPNetwork = true },
			disable:     func(s *SandboxSettings) { s.RequireMCPNetwork = false },
			isEnabled:   func(s *SandboxSettings) bool { return s.RequireMCPNetwork },
			invalidOpts: mcpInvalid(func(s *SandboxSettings) { s.RequireMCPNetwork = true }),
		},
		{
			name: "mcp_helpers", capability: CapabilitySandboxMCPHelpers, protocolCap: sandboxMCPHelpersProtocolCapability,
			extraKey: "requireMCPHelpers", initField: "required_sandbox_mcp_helpers", strictMCP: true,
			baseCaps:    []string{requiredSandboxProtocolCapability},
			configure:   func(s *SandboxSettings) { s.RequireSandbox = true; s.RequireMCPHelpers = true },
			disable:     func(s *SandboxSettings) { s.RequireMCPHelpers = false },
			isEnabled:   func(s *SandboxSettings) bool { return s.RequireMCPHelpers },
			invalidOpts: mcpInvalid(func(s *SandboxSettings) { s.RequireMCPHelpers = true }),
		},
		{
			name: "mcp_stdio", capability: CapabilitySandboxMCPStdio, protocolCap: sandboxMCPStdioProtocolCapability,
			extraKey: "requireMCPStdio", initField: "required_sandbox_mcp_stdio", strictMCP: true,
			baseCaps:    []string{requiredSandboxProtocolCapability},
			configure:   func(s *SandboxSettings) { s.RequireSandbox = true; s.RequireMCPStdio = true },
			disable:     func(s *SandboxSettings) { s.RequireMCPStdio = false },
			isEnabled:   func(s *SandboxSettings) bool { return s.RequireMCPStdio },
			invalidOpts: mcpInvalid(func(s *SandboxSettings) { s.RequireMCPStdio = true }),
		},
		{
			name: "notebook_files", capability: CapabilitySandboxNotebookFiles, protocolCap: sandboxNotebookFilesProtocolCapability,
			extraKey: "requireNotebookFiles", initField: "required_sandbox_notebook_files",
			baseCaps: []string{requiredSandboxProtocolCapability, sandboxFileToolsProtocolCapability},
			configure: func(s *SandboxSettings) {
				s.RequireSandbox = true
				s.RequireFileTools = true
				s.RequireNotebookFiles = true
			},
			disable:     func(s *SandboxSettings) { s.RequireNotebookFiles = false },
			isEnabled:   func(s *SandboxSettings) bool { return s.RequireNotebookFiles },
			invalidOpts: fileToolInvalid(func(s *SandboxSettings) { s.RequireNotebookFiles = true }),
		},
		{
			name: "skill_files", capability: CapabilitySandboxSkillFiles, protocolCap: sandboxSkillFilesProtocolCapability,
			extraKey: "requireSkillFiles", initField: "required_sandbox_skill_files",
			baseCaps: []string{requiredSandboxProtocolCapability, sandboxFileToolsProtocolCapability},
			configure: func(s *SandboxSettings) {
				s.RequireSandbox = true
				s.RequireFileTools = true
				s.RequireSkillFiles = true
			},
			disable:     func(s *SandboxSettings) { s.RequireSkillFiles = false },
			isEnabled:   func(s *SandboxSettings) bool { return s.RequireSkillFiles },
			invalidOpts: fileToolInvalid(func(s *SandboxSettings) { s.RequireSkillFiles = true }),
		},
		{
			name: "context_files", capability: CapabilitySandboxContextFiles, protocolCap: sandboxContextFilesProtocolCapability,
			extraKey: "requireContextFiles", initField: "required_sandbox_context_files",
			baseCaps: []string{requiredSandboxProtocolCapability, sandboxFileToolsProtocolCapability},
			configure: func(s *SandboxSettings) {
				s.RequireSandbox = true
				s.RequireFileTools = true
				s.RequireContextFiles = true
			},
			disable:     func(s *SandboxSettings) { s.RequireContextFiles = false },
			isEnabled:   func(s *SandboxSettings) bool { return s.RequireContextFiles },
			invalidOpts: fileToolInvalid(func(s *SandboxSettings) { s.RequireContextFiles = true }),
		},
		{
			name: "project_files", capability: CapabilitySandboxProjectFiles, protocolCap: sandboxProjectFilesProtocolCapability,
			extraKey: "requireProjectFiles", initField: "required_sandbox_project_files",
			baseCaps: []string{requiredSandboxProtocolCapability, sandboxFileToolsProtocolCapability},
			configure: func(s *SandboxSettings) {
				s.RequireSandbox = true
				s.RequireFileTools = true
				s.RequireProjectFiles = true
			},
			disable:     func(s *SandboxSettings) { s.RequireProjectFiles = false },
			isEnabled:   func(s *SandboxSettings) bool { return s.RequireProjectFiles },
			invalidOpts: fileToolInvalid(func(s *SandboxSettings) { s.RequireProjectFiles = true }),
		},
		{
			name: "managed_policy", capability: CapabilitySandboxManagedPolicy, protocolCap: sandboxManagedPolicyProtocolCapability,
			extraKey: "requireManagedPolicy", initField: "required_sandbox_managed_policy",
			baseCaps: []string{requiredSandboxProtocolCapability, sandboxFileToolsProtocolCapability},
			configure: func(s *SandboxSettings) {
				s.RequireSandbox = true
				s.RequireFileTools = true
				s.RequireManagedPolicy = true
			},
			disable:     func(s *SandboxSettings) { s.RequireManagedPolicy = false },
			isEnabled:   func(s *SandboxSettings) bool { return s.RequireManagedPolicy },
			invalidOpts: fileToolInvalid(func(s *SandboxSettings) { s.RequireManagedPolicy = true }),
		},
		{
			name: "settings_files", capability: CapabilitySandboxSettingsFiles, protocolCap: sandboxSettingsFilesProtocolCapability,
			extraKey: "requireSettingsFiles", initField: "required_sandbox_settings_files",
			baseCaps: []string{requiredSandboxProtocolCapability, sandboxFileToolsProtocolCapability},
			configure: func(s *SandboxSettings) {
				s.RequireSandbox = true
				s.RequireFileTools = true
				s.RequireSettingsFiles = true
			},
			disable:     func(s *SandboxSettings) { s.RequireSettingsFiles = false },
			isEnabled:   func(s *SandboxSettings) bool { return s.RequireSettingsFiles },
			invalidOpts: fileToolInvalid(func(s *SandboxSettings) { s.RequireSettingsFiles = true }),
		},
		{
			name: "settings_writes", capability: CapabilitySandboxSettingsWrites, protocolCap: sandboxSettingsWritesProtocolCapability,
			extraKey: "requireSettingsWrites", initField: "required_sandbox_settings_writes",
			baseCaps: []string{requiredSandboxProtocolCapability, sandboxFileToolsProtocolCapability, sandboxSettingsFilesProtocolCapability},
			configure: func(s *SandboxSettings) {
				s.RequireSandbox, s.RequireFileTools, s.RequireSettingsFiles, s.RequireSettingsWrites = true, true, true, true
			},
			disable:   func(s *SandboxSettings) { s.RequireSettingsWrites = false },
			isEnabled: func(s *SandboxSettings) bool { return s.RequireSettingsWrites },
			invalidOpts: func() []Options {
				return []Options{
					{Sandbox: &SandboxSettings{RequireSettingsWrites: true}},
					{Sandbox: &SandboxSettings{RequireSandbox: true, RequireSettingsWrites: true}},
					{Sandbox: &SandboxSettings{RequireSandbox: true, RequireFileTools: true, RequireSettingsWrites: true}},
				}
			},
		},
	}
}

func (c sandboxCapabilityCase) buildOptions() Options {
	settings := &SandboxSettings{Extra: map[string]any{c.extraKey: false}}
	c.configure(settings)
	opts := NewOptions().WithCLIPath("nxs").WithSandbox(*settings)
	opts.Runtime.Kind = RuntimeNXS
	opts.Runtime.InitializeTimeout = time.Second
	opts.MCP.StrictConfig = c.strictMCP
	return opts
}

// TestNXSSandboxCapabilitiesContract 覆盖全部 14 项能力的选项隔离、重启指纹、后端归属及依赖/Claude 前置拒绝。
func TestNXSSandboxCapabilitiesContract(t *testing.T) {
	for _, tc := range allNXSSandboxCapabilityCases() {
		t.Run(tc.name, func(t *testing.T) {
			options := tc.buildOptions()
			if !tc.isEnabled(options.Sandbox) {
				t.Fatal("host requirement lost when copying options")
			}
			if _, exists := sandboxSettingsMap(options.Sandbox)[tc.extraKey]; exists {
				t.Fatalf("host requirement %q leaked into ordinary settings", tc.extraKey)
			}

			next := options
			next.Sandbox = cloneSandboxSettings(options.Sandbox)
			tc.disable(next.Sandbox)
			if reason, required := restartReasonForReconfigure(options, next); !required || reason != RestartReasonSandboxPolicyChanged {
				t.Fatalf("requirement change did not trigger replacement: required=%v reason=%s", required, reason)
			}
			currentFP, err := options.OptionsFingerprint()
			if err != nil {
				t.Fatal(err)
			}
			nextFP, err := next.OptionsFingerprint()
			if err != nil {
				t.Fatal(err)
			}
			if currentFP.SandboxContract == nextFP.SandboxContract ||
				currentFP.RestartSensitive == nextFP.RestartSensitive ||
				currentFP.Full == nextFP.Full {
				t.Fatalf("requirement missing from fingerprint: current=%+v next=%+v", currentFP, nextFP)
			}

			for _, kind := range []RuntimeKind{RuntimeNXS, RuntimeClaude} {
				core := newSessionCore(Options{Runtime: RuntimeOptions{Kind: kind}})
				if core.supports(tc.capability) {
					t.Fatalf("unnegotiated capability advertised for %s", kind)
				}
				core.lifecycle.setInitializeResponse(initializeSnapshot{ProtocolCapabilities: []string{tc.protocolCap}})
				if core.supports(tc.capability) != (kind == RuntimeNXS) {
					t.Fatalf("wrong runtime admitted: %s", kind)
				}
			}

			for i, invalid := range tc.invalidOpts() {
				tr := newScriptedTransport()
				invalid.Transport = tr
				core := newSessionCoreWithTransport(invalid, tr)
				if err := core.Connect(context.Background()); err == nil || core.isConnected() {
					t.Fatalf("case %d: invalid requirements accepted: %v", i, err)
				}
				select {
				case write := <-tr.writes:
					t.Fatalf("case %d: invalid requirements reached transport: %v", i, write)
				default:
				}
			}

			tr := newScriptedTransport()
			claudeOpts := tc.buildOptions()
			claudeOpts.Transport = tr
			claudeOpts.Runtime.Kind = RuntimeClaude
			core := newSessionCoreWithTransport(claudeOpts, tr)
			if err := core.Connect(context.Background()); err == nil || core.isConnected() {
				t.Fatalf("Claude accepted nxs sandbox requirement: %v", err)
			}
		})
	}
}

// TestNXSSandboxCapabilitiesNegotiationAndGuards 验证初始化协商、拒绝后无写入及三条发送路径守卫。
func TestNXSSandboxCapabilitiesNegotiationAndGuards(t *testing.T) {
	for _, tc := range allNXSSandboxCapabilityCases() {
		t.Run(tc.name, func(t *testing.T) {
			allCaps := append(append([]string(nil), tc.baseCaps...), tc.protocolCap)
			for _, sc := range []struct {
				name           string
				caps           []string
				accepted       bool
				wantCapability Capability
			}{
				{name: "base_only", caps: tc.baseCaps, wantCapability: tc.capability},
				{name: "target_only", caps: []string{tc.protocolCap}, wantCapability: CapabilityRequiredSandbox},
				{name: "all", caps: allCaps, accepted: true},
			} {
				tr := newScriptedTransport()
				opts := tc.buildOptions()
				opts.Transport = tr
				core := newSessionCoreWithTransport(opts, tr)
				done := make(chan error, 1)
				go func() { done <- core.ConnectWithPrompt(context.Background(), "sandbox task") }()

				req := receiveWrite(t, tr)
				assertInitializeRequest(t, req)
				body := req["request"].(map[string]any)
				if body["required_sandbox"] != true || body[tc.initField] != true {
					t.Fatalf("%s: missing required init fields: %v", sc.name, body)
				}
				if policy, ok := body["sandbox_policy"].(map[string]any); !ok || policy[tc.extraKey] != nil {
					t.Fatalf("%s: invalid sandbox_policy: %v", sc.name, body["sandbox_policy"])
				}

				tr.pushRead(successfulInitializeResponse(map[string]any{
					"session_id":            "must-not-leak-before-admission",
					"protocol_capabilities": sc.caps,
				}))
				if sc.accepted && receiveWrite(t, tr)["type"] != "user" {
					t.Fatalf("%s: accepted request did not send prompt", sc.name)
				}
				err := receiveDone(t, done)
				if (err == nil) != sc.accepted {
					t.Fatalf("%s: accepted=%v err=%v", sc.name, sc.accepted, err)
				}
				if sc.accepted {
					if core.SessionID() == "" || !core.supports(tc.capability) {
						t.Fatalf("%s: accepted runtime did not expose session", sc.name)
					}
					_ = core.Disconnect(context.Background())
					continue
				}
				var unsupported *UnsupportedCapabilityError
				if !errors.As(err, &unsupported) || unsupported.Capability != sc.wantCapability || core.isConnected() || core.SessionID() != "" {
					t.Fatalf("%s: bad rejection state err=%v connected=%v sid=%q", sc.name, err, core.isConnected(), core.SessionID())
				}
				select {
				case write := <-tr.writes:
					t.Fatalf("%s: write after rejection: %v", sc.name, write)
				default:
				}
			}

			tr := newScriptedTransport()
			opts := tc.buildOptions()
			opts.Transport = tr
			core := newSessionCoreWithTransport(opts, tr)
			core.lifecycle.setConnected(true)
			core.lifecycle.setInitializeResponse(initializeSnapshot{ProtocolCapabilities: tc.baseCaps})
			for name, send := range map[string]func() error{
				"prompt":   func() error { return core.Query(context.Background(), "blocked") },
				"raw":      func() error { return core.SendRawMessage(context.Background(), map[string]any{"type": "user"}, "") },
				"internal": func() error { return core.sendInternalRawMessage(map[string]any{"type": "user"}, "") },
			} {
				var unsupported *UnsupportedCapabilityError
				if err := send(); !errors.As(err, &unsupported) || unsupported.Capability != tc.capability {
					t.Fatalf("%s bypassed capability %s: %v", name, tc.capability, err)
				}
			}
		})
	}
}
