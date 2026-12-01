package client

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/mcp"
)

func TestSessionCatalogLifecycle(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv(nexusConfigDirEnv, configDir)

	projectDir := filepath.Join(configDir, "projects", encodeProjectDirectory(t.TempDir()))
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sessionPath := filepath.Join(projectDir, "session-1.jsonl")
	if err := os.WriteFile(sessionPath, []byte(
		`{"type":"system","subtype":"init","session_id":"session-1","timestamp":"2026-05-01T00:00:00Z","cwd":"/tmp/project","gitBranch":"main"}`+"\n"+
			`{"type":"user","uuid":"u1","sessionId":"session-1","timestamp":"2026-05-01T00:00:01Z","message":{"role":"user","content":"hello"}}`+"\n"+
			`{"type":"assistant","uuid":"a1","sessionId":"session-1","timestamp":"2026-05-01T00:00:02Z","message":{"role":"assistant","content":[{"type":"text","text":"world"}]}}`+"\n"+
			`{"type":"ai-title","aiTitle":"Greeting","sessionId":"session-1"}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	sessions, err := ListSessions(ListSessionsOptions{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 {
		t.Fatalf("len(sessions) = %d, want 1", len(sessions))
	}
	if sessions[0].Summary != "Greeting" {
		t.Fatalf("summary = %q, want Greeting", sessions[0].Summary)
	}
	if sessions[0].FirstPrompt == nil || *sessions[0].FirstPrompt != "hello" {
		t.Fatalf("first prompt = %#v, want hello", sessions[0].FirstPrompt)
	}

	messages, err := GetSessionMessages("session-1", GetSessionMessagesOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 2 {
		t.Fatalf("len(messages) = %d, want 2", len(messages))
	}
	if messages[0].Type != "user" || messages[1].UUID != "a1" {
		t.Fatalf("messages = %#v", messages)
	}

	if err := RenameSession("session-1", "Custom title", SessionMutationOptions{}); err != nil {
		t.Fatal(err)
	}
	tag := "review"
	if err := TagSession("session-1", &tag, SessionMutationOptions{}); err != nil {
		t.Fatal(err)
	}

	info, err := GetSessionInfo("session-1", SessionLookupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if info == nil {
		t.Fatal("info = nil")
	}
	if info.CustomTitle == nil || *info.CustomTitle != "Custom title" {
		t.Fatalf("custom title = %#v, want Custom title", info.CustomTitle)
	}
	if info.Tag == nil || *info.Tag != "review" {
		t.Fatalf("tag = %#v, want review", info.Tag)
	}
}

func TestSessionCatalogReturnsNilForMissingInfo(t *testing.T) {
	t.Setenv(nexusConfigDirEnv, t.TempDir())
	info, err := GetSessionInfo("missing", SessionLookupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if info != nil {
		t.Fatalf("info = %#v, want nil", info)
	}
}

func TestEncodeProjectDirectoryMatchesClaudeCode(t *testing.T) {
	if got := encodeProjectDirectory("/Users/foo/my_project-测试"); got != "-Users-foo-my-project---" {
		t.Fatalf("encodeProjectDirectory() = %q, want Claude Code ASCII replacement", got)
	}

	longPath := strings.Repeat("a", maxProjectDirectoryNameLength+1)
	expected := strings.Repeat("a", maxProjectDirectoryNameLength) + "-2lljc4d1ph1qx"
	if got := encodeProjectDirectory(longPath); got != expected {
		t.Fatalf("encodeProjectDirectory() = %q, want %q", got, expected)
	}
}

func TestProjectPathHashSuffixMatchesBunHashFixtures(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{name: "empty", input: "", expected: "27k1wwwhf13t"},
		{name: "ascii", input: "abc", expected: "1g45uqqks6lu"},
		{name: "unicode", input: "/Users/foo/my_project-测试", expected: "2a16ot6asyzsy"},
		{name: "emoji", input: strings.Repeat("😀", 101), expected: "1wlro20j1vo13"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := projectPathHashSuffix(test.input); got != test.expected {
				t.Fatalf("projectPathHashSuffix() = %q, want %q", got, test.expected)
			}
		})
	}
}

func TestBuildProcessTransportEnvUnifiesClaudeAndNexusConfigRoot(t *testing.T) {
	processEnv := buildProcessTransportEnv(resolvedOptions{
		Env: map[string]string{
			processConfigDirEnv: "/tmp/from-claude",
		},
	})

	if processEnv[nexusConfigDirEnv] != "/tmp/from-claude" {
		t.Fatalf("%s = %q, want /tmp/from-claude", nexusConfigDirEnv, processEnv[nexusConfigDirEnv])
	}
	if processEnv[processConfigDirEnv] != "/tmp/from-claude" {
		t.Fatalf("%s = %q, want /tmp/from-claude", processConfigDirEnv, processEnv[processConfigDirEnv])
	}
}

func TestGetSessionMessagesStreamingPaginationAndFastLookup(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv(nexusConfigDirEnv, configDir)

	projectDir := filepath.Join(configDir, "projects", encodeProjectDirectory(t.TempDir()))
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// 规范文件名 <sessionID>.jsonl，验证直接文件名命中与 Offset/Limit 流式分页。
	directPath := filepath.Join(projectDir, "sess-direct.jsonl")
	if err := os.WriteFile(directPath, []byte(
		`{"type":"user","uuid":"u1","sessionId":"sess-direct","message":{"role":"user","content":"m1"}}`+"\n"+
			`{"type":"assistant","uuid":"a1","sessionId":"sess-direct","message":{"role":"assistant","content":"m2"}}`+"\n"+
			`{"type":"user","uuid":"u2","sessionId":"sess-direct","message":{"role":"user","content":"m3"}}`+"\n"+
			`{"type":"assistant","uuid":"a2","sessionId":"sess-direct","message":{"role":"assistant","content":"m4"}}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	// 非规范文件名回退路径（文件名不等于 sessionId）。
	aliasPath := filepath.Join(projectDir, "legacy-file.jsonl")
	if err := os.WriteFile(aliasPath, []byte(
		`{"type":"user","uuid":"lu1","sessionId":"sess-legacy","message":{"role":"user","content":"legacy"}}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	page, err := GetSessionMessages("sess-direct", GetSessionMessagesOptions{Offset: 1, Limit: 2})
	if err != nil {
		t.Fatalf("GetSessionMessages(direct) error = %v", err)
	}
	if len(page) != 2 || page[0].UUID != "a1" || page[1].UUID != "u2" {
		t.Fatalf("page = %#v, want [a1, u2]", page)
	}

	legacy, err := GetSessionMessages("sess-legacy", GetSessionMessagesOptions{})
	if err != nil {
		t.Fatalf("GetSessionMessages(legacy) error = %v", err)
	}
	if len(legacy) != 1 || legacy[0].UUID != "lu1" {
		t.Fatalf("legacy = %#v, want [lu1]", legacy)
	}
}

func TestForkSessionOptionsUsesIndependentResumeBoundary(t *testing.T) {
	prepared, err := forkSessionOptions(" source-session ", " completed-message ", Options{
		Session: SessionOptions{ContinueLatest: true},
	})
	if err != nil {
		t.Fatalf("forkSessionOptions() error = %v", err)
	}
	if prepared.Session.ResumeID != "source-session" ||
		prepared.Session.ResumeAt != "completed-message" ||
		!prepared.Session.Fork ||
		prepared.Session.ContinueLatest {
		t.Fatalf("forkSessionOptions() = %+v", prepared.Session)
	}
}

func TestForkSessionOptionsRequiresSourceAndBoundary(t *testing.T) {
	for _, test := range []struct {
		name      string
		sessionID string
		messageID string
	}{
		{name: "source", messageID: "message"},
		{name: "boundary", sessionID: "session"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := forkSessionOptions(test.sessionID, test.messageID, Options{}); err == nil {
				t.Fatal("forkSessionOptions() error = nil, want validation error")
			}
		})
	}
}

func TestClaudeForkAssignsIndependentSessionID(t *testing.T) {
	prepared, err := forkSessionOptions("source-session", "completed-message", Options{
		Runtime: RuntimeOptions{Kind: RuntimeClaude},
		CLIPath: "claude",
	})
	if err != nil {
		t.Fatalf("forkSessionOptions() error = %v", err)
	}
	normalized, err := prepared.normalized()
	if err != nil {
		t.Fatalf("normalized() error = %v", err)
	}
	if id := normalized.Session.ID; len(id) != 36 || strings.Count(id, "-") != 4 || id == prepared.Session.ResumeID {
		t.Fatalf("fork session id = %q", id)
	}
	assertArgValue(t, normalized.buildArgs(), "--session-id", normalized.Session.ID)
	if id := (&Session{core: newSessionCore(normalized)}).ID(); id != normalized.Session.ID {
		t.Fatalf("Session.ID() = %q, want %q", id, normalized.Session.ID)
	}
}

func TestRuntimeLaunchSnapshotRedactsSensitiveValues(t *testing.T) {
	options := NewOptions().
		WithRuntime(RuntimeClaude).
		WithCLIPath("claude").
		WithCWD("/work").
		WithSystemPrompt("secret prompt").
		WithEnv(map[string]string{
			"ANTHROPIC_AUTH_TOKEN": "secret-token",
			"ANTHROPIC_MODEL":      "glm-4.5-air",
		}).
		WithMCPServer("remote", mcpHTTPServerForSnapshotTest())

	snapshot, err := options.RuntimeLaunchSnapshot()
	if err != nil {
		t.Fatalf("RuntimeLaunchSnapshot() error = %v", err)
	}
	if snapshot.Transport != "process" || snapshot.CommandPath != "claude" {
		t.Fatalf("snapshot launch = %+v", snapshot)
	}
	if !stringSliceContains(snapshot.EnvKeys, "ANTHROPIC_AUTH_TOKEN") ||
		!stringSliceContains(snapshot.EnvKeys, "CLAUDE_CONFIG_DIR") ||
		!stringSliceContains(snapshot.EnvKeys, "NEXUS_CONFIG_DIR") {
		t.Fatalf("env keys = %+v", snapshot.EnvKeys)
	}
	if !stringSliceContains(snapshot.ExplicitEnvKeys, "ANTHROPIC_AUTH_TOKEN") {
		t.Fatalf("explicit env keys = %+v", snapshot.ExplicitEnvKeys)
	}
	if !stringSliceContains(snapshot.SDKEnvKeys, "CLAUDE_CONFIG_DIR") {
		t.Fatalf("sdk env keys = %+v", snapshot.SDKEnvKeys)
	}
	if !stringSliceContains(snapshot.Args, "<redacted>") {
		t.Fatalf("args should contain redacted system prompt: %+v", snapshot.Args)
	}
	payload, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	raw := string(payload)
	for _, forbidden := range []string{"secret-token", "secret prompt", "top-secret"} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("snapshot leaked %q: %s", forbidden, raw)
		}
	}
	if snapshot.Fingerprint.ProcessEnv == "" ||
		snapshot.Fingerprint.ToolPolicy == "" ||
		snapshot.Fingerprint.RuntimeControls == "" {
		t.Fatalf("fingerprint is incomplete: %+v", snapshot.Fingerprint)
	}
}

func TestOptionsFingerprintChangesWhenRestartSensitiveOptionsChange(t *testing.T) {
	current, err := NewOptions().
		WithCLIPath("nxs").
		WithAllowedTools("Read").
		WithEnv(map[string]string{"ANTHROPIC_AUTH_TOKEN": "old-token"}).
		OptionsFingerprint()
	if err != nil {
		t.Fatalf("current fingerprint: %v", err)
	}
	next, err := NewOptions().
		WithCLIPath("nxs").
		WithAllowedTools("Read", "Write").
		WithEnv(map[string]string{"ANTHROPIC_AUTH_TOKEN": "new-token"}).
		OptionsFingerprint()
	if err != nil {
		t.Fatalf("next fingerprint: %v", err)
	}
	if current.ProcessEnv == next.ProcessEnv {
		t.Fatal("process env fingerprint should change")
	}
	if current.ToolPolicy == next.ToolPolicy {
		t.Fatal("tool policy fingerprint should change")
	}
	if current.RestartSensitive == next.RestartSensitive {
		t.Fatal("restart-sensitive fingerprint should change")
	}
}

func TestOptionsFingerprintChangesWhenSkillConfigChanges(t *testing.T) {
	current, err := NewOptions().
		WithCLIPath("nxs").
		WithSkills("imagegen").
		WithAdditionalDirectories("/tmp/platform-skills").
		OptionsFingerprint()
	if err != nil {
		t.Fatalf("current fingerprint: %v", err)
	}
	next, err := NewOptions().
		WithCLIPath("nxs").
		WithSkills("imagegen", "ima-skill").
		WithAdditionalDirectories("/tmp/platform-skills").
		OptionsFingerprint()
	if err != nil {
		t.Fatalf("next fingerprint: %v", err)
	}
	if current.RestartSensitive == next.RestartSensitive {
		t.Fatal("skill config should change restart-sensitive fingerprint")
	}
}

func TestRuntimeLaunchSnapshotSeparatesEmptyUnsetAndRedactsPaths(t *testing.T) {
	window := 128000
	options := NewOptions().
		WithRuntime(RuntimeNXS).
		WithCLIPath("nxs").
		WithEnvInheritance(EnvInheritMinimal).
		WithUnsetEnv("UNWANTED_HOST_VAR").
		WithAdditionalDirectories("/Users/alice/private-skills").
		WithDebugFile("/Users/alice/debug.log").
		WithEnv(map[string]string{
			"ANTHROPIC_MODEL":   "claude-sonnet",
			"EMPTY_PLACEHOLDER": "",
		}).
		WithRuntimeConfig(&RuntimeConfig{
			ModelMetadata: &RuntimeModelMetadataConfig{ContextWindow: &window},
		})

	snapshot, err := options.RuntimeLaunchSnapshot()
	if err != nil {
		t.Fatalf("RuntimeLaunchSnapshot() error = %v", err)
	}
	if snapshot.EnvInheritance != string(EnvInheritMinimal) {
		t.Fatalf("EnvInheritance = %q, want %q", snapshot.EnvInheritance, EnvInheritMinimal)
	}
	if !stringSliceContains(snapshot.EnvKeys, "ANTHROPIC_MODEL") {
		t.Fatalf("EnvKeys = %+v, want ANTHROPIC_MODEL", snapshot.EnvKeys)
	}
	if stringSliceContains(snapshot.EnvKeys, "EMPTY_PLACEHOLDER") {
		t.Fatalf("EnvKeys should not contain empty-value key: %+v", snapshot.EnvKeys)
	}
	if !stringSliceContains(snapshot.EmptyEnvKeys, "EMPTY_PLACEHOLDER") {
		t.Fatalf("EmptyEnvKeys = %+v, want EMPTY_PLACEHOLDER", snapshot.EmptyEnvKeys)
	}
	if !stringSliceContains(snapshot.UnsetEnvKeys, "UNWANTED_HOST_VAR") {
		t.Fatalf("UnsetEnvKeys = %+v, want UNWANTED_HOST_VAR", snapshot.UnsetEnvKeys)
	}
	rawArgs := strings.Join(snapshot.Args, " ")
	for _, secret := range []string{"/Users/alice/private-skills", "/Users/alice/debug.log"} {
		if strings.Contains(rawArgs, secret) {
			t.Fatalf("snapshot args leaked %q: %+v", secret, snapshot.Args)
		}
	}

	nextWindow := 200000
	nextFP, err := options.WithRuntimeConfig(&RuntimeConfig{
		ModelMetadata: &RuntimeModelMetadataConfig{ContextWindow: &nextWindow},
	}).OptionsFingerprint()
	if err != nil {
		t.Fatalf("next OptionsFingerprint() error = %v", err)
	}
	if snapshot.Fingerprint.RestartSensitive == nextFP.RestartSensitive {
		t.Fatal("RuntimeConfig change must change RestartSensitive fingerprint")
	}
	defaultInheritFP, err := options.WithEnvInheritance(EnvInheritDefault).OptionsFingerprint()
	if err != nil {
		t.Fatalf("defaultInheritFP error = %v", err)
	}
	if snapshot.Fingerprint.ProcessEnv == defaultInheritFP.ProcessEnv {
		t.Fatal("EnvInheritance change must change ProcessEnv fingerprint")
	}
}

func TestRuntimeLaunchSnapshotDirectConnectRedactsToken(t *testing.T) {
	snapshot, err := NewOptions().
		WithDirectConnect(DirectConnectOptions{
			URL:        "cc://127.0.0.1:1234/secret-token",
			SessionKey: "session-key",
		}).
		RuntimeLaunchSnapshot()
	if err != nil {
		t.Fatalf("RuntimeLaunchSnapshot() error = %v", err)
	}
	if snapshot.Transport != "direct_connect" || snapshot.DirectConnect == nil {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	if !snapshot.DirectConnect.AuthTokenPresent || snapshot.DirectConnect.AuthTokenFingerprint == "" {
		t.Fatalf("direct connect auth token fingerprint missing: %+v", snapshot.DirectConnect)
	}
	payload, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	if strings.Contains(string(payload), "secret-token") {
		t.Fatalf("snapshot leaked direct-connect token: %s", payload)
	}
}

func mcpHTTPServerForSnapshotTest() mcp.HTTPServerConfig {
	return mcp.HTTPServerConfig{
		URL: "https://example.test/mcp",
		Headers: map[string]string{
			"Authorization": "top-secret",
		},
	}
}

func stringSliceContains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
