package client

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/internal/mcpbridge"
)

const runtimeArgFileMaxAge = 24 * time.Hour

var runtimeArgFilesRoot = defaultRuntimeArgFilesRoot

func defaultRuntimeArgFilesRoot(env map[string]string) string {
	return filepath.Join(resolveConfigDir(env), "runtime", "arg-files")
}

func materializeProcessArgFiles(options *Options) error {
	return materializeProcessArgFilesForOS(runtime.GOOS, options)
}

func materializeProcessArgFilesForOS(goos string, options *Options) error {
	if options == nil || options.Transport != nil || options.DirectConnect != nil {
		return nil
	}

	appendPrompt := ""
	if goos == "windows" {
		appendPrompt = combinedSystemAppendPrompt(options.System)
	}
	mcpPayload := []byte(nil)
	sdkServers := options.MCP.SDKServers
	materializeMCP := false
	if rawConfig := strings.TrimSpace(options.MCP.Config); strings.HasPrefix(rawConfig, "{") &&
		len(options.MCP.Servers) == 0 {
		mcpPayload = []byte(rawConfig)
		materializeMCP = true
	} else if rawConfig == "" && len(options.resolvedMCPServers()) > 0 {
		var err error
		mcpPayload, sdkServers, err = mcpbridge.MarshalConfig(options.resolvedMCPServers())
		if err != nil {
			return err
		}
		materializeMCP = true
	}
	if appendPrompt == "" && !materializeMCP {
		return nil
	}

	dirMode, fileMode := runtimeArgFileModes(goos)
	if err := cleanupRuntimeArgFiles(options.Env, dirMode); err != nil {
		return err
	}
	if appendPrompt != "" {
		preservePromptParts := normalizedRuntimeKind(options.Runtime.Kind) == RuntimeNXS &&
			(strings.TrimSpace(options.System.AppendStatic) != "" || strings.TrimSpace(options.System.AppendDynamic) != "")
		path, err := writeRuntimeArgFile(
			options.Env,
			dirMode,
			fileMode,
			"append-system-prompt",
			".txt",
			[]byte(appendPrompt),
		)
		if err != nil {
			return fmt.Errorf("write append system prompt arg file: %w", err)
		}
		if options.ExtraArgs == nil {
			options.ExtraArgs = map[string]string{}
		}
		options.ExtraArgs["append-system-prompt-file"] = path
		// nxs 仍需通过 initialize control 接收分段字段；Claude 只能使用扁平文件。
		if !preservePromptParts {
			options.System.Append = ""
			options.System.AppendStatic = ""
			options.System.AppendDynamic = ""
		}
	}
	if materializeMCP {
		path, err := writeRuntimeArgFile(
			options.Env,
			dirMode,
			fileMode,
			"mcp-config",
			".json",
			mcpPayload,
		)
		if err != nil {
			return fmt.Errorf("write MCP config arg file: %w", err)
		}
		options.MCP.Config = path
		options.MCP.Servers = nil
		options.MCP.SDKServers = sdkServers
	}
	return nil
}

func runtimeArgFileModes(goos string) (os.FileMode, os.FileMode) {
	if goos == "linux" {
		// Linux 隔离 runtime 通过用户私有组读取宿主生成的参数文件；
		// setgid 保证新文件继承参数目录从 runtime 根继承的私有组。
		return 0o750 | os.ModeSetgid, 0o640
	}
	return 0o700, 0o600
}

func cleanupRuntimeArgFiles(env map[string]string, dirMode os.FileMode) error {
	root := runtimeArgFilesRoot(env)
	if err := os.MkdirAll(root, dirMode); err != nil {
		return fmt.Errorf("create runtime arg file dir: %w", err)
	}
	if err := os.Chmod(root, dirMode); err != nil {
		return fmt.Errorf("set runtime arg file dir permissions: %w", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	expiredBefore := time.Now().Add(-runtimeArgFileMaxAge)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil || info.ModTime().After(expiredBefore) {
			continue
		}
		_ = os.Remove(filepath.Join(root, entry.Name()))
	}
	return nil
}

func writeRuntimeArgFile(
	env map[string]string,
	dirMode os.FileMode,
	fileMode os.FileMode,
	prefix string,
	extension string,
	payload []byte,
) (string, error) {
	root := runtimeArgFilesRoot(env)
	if err := os.MkdirAll(root, dirMode); err != nil {
		return "", err
	}
	if err := os.Chmod(root, dirMode); err != nil {
		return "", err
	}
	path := filepath.Join(root, fmt.Sprintf("%s-%s%s", prefix, runtimeArgFileDigest(payload), extension))
	if sameRuntimeArgFile(path, payload) {
		if err := os.Chmod(path, fileMode); err != nil {
			return "", err
		}
		// 内容命中复用时刷新修改时间，避免活跃配置在 24h 后被并发清理误删。
		now := time.Now()
		_ = os.Chtimes(path, now, now)
		return path, nil
	}
	temp, err := os.CreateTemp(root, "."+prefix+"-*"+extension)
	if err != nil {
		return "", err
	}
	tempPath := temp.Name()
	if err := os.Chmod(tempPath, fileMode); err != nil {
		_ = temp.Close()
		_ = os.Remove(tempPath)
		return "", err
	}
	if _, err := temp.Write(payload); err != nil {
		_ = temp.Close()
		_ = os.Remove(tempPath)
		return "", err
	}
	if err := temp.Close(); err != nil {
		_ = os.Remove(tempPath)
		return "", err
	}
	if err := os.Rename(tempPath, path); err != nil {
		_ = os.Remove(tempPath)
		return "", err
	}
	if err := os.Chmod(path, fileMode); err != nil {
		return "", err
	}
	return path, nil
}

func sameRuntimeArgFile(path string, payload []byte) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return bytes.Equal(data, payload)
}

func runtimeArgFileDigest(payload []byte) string {
	digest := sha256.Sum256(payload)
	return hex.EncodeToString(digest[:])[:16]
}

const (
	claudeCommandPathEnvName = "NEXUS_CLAUDE_COMMAND_PATH"
)

type runtimeCommandResolver struct {
	goos       string
	getenv     func(string) string
	lookPath   func(string) (string, error)
	fileExists func(string) bool
	globPaths  func(string) ([]string, error)
}

func defaultRuntimeCommandResolver() runtimeCommandResolver {
	return runtimeCommandResolver{
		goos:     runtime.GOOS,
		getenv:   os.Getenv,
		lookPath: exec.LookPath,
		fileExists: func(path string) bool {
			info, err := os.Stat(path)
			return err == nil && !info.IsDir()
		},
		globPaths: filepath.Glob,
	}
}

func (r runtimeCommandResolver) resolveClaudeCommandPath() string {
	if override := strings.TrimSpace(r.getenv(claudeCommandPathEnvName)); override != "" {
		return override
	}
	for _, name := range claudeCommandNames(r.goos) {
		if path, err := r.lookPath(name); err == nil && strings.TrimSpace(path) != "" {
			return path
		}
	}
	for _, candidate := range knownClaudeCommandPaths(r.goos, r.getenv) {
		if r.fileExists(candidate) {
			return candidate
		}
	}
	for _, candidate := range knownClaudeCommandPathGlobs(r.goos, r.getenv, r.globPaths) {
		if r.fileExists(candidate) {
			return candidate
		}
	}
	return claudeDefaultCommandName(r.goos)
}

func claudeCommandNames(goos string) []string {
	if goos == "windows" {
		// PowerShell shim 不会把 SDK 参数重新交给 cmd.exe 解释。
		return []string{"claude.exe", "claude.ps1", "claude.cmd", "claude"}
	}
	return []string{"claude"}
}

func claudeDefaultCommandName(goos string) string {
	if goos == "windows" {
		return "claude.exe"
	}
	return "claude"
}

func knownClaudeCommandPaths(goos string, getenv func(string) string) []string {
	switch goos {
	case "windows":
		return knownWindowsClaudeCommandPaths(getenv)
	case "darwin":
		return knownDarwinClaudeCommandPaths(getenv)
	default:
		candidates := []string{
			"/usr/local/bin/claude",
			"/usr/bin/claude",
			"/home/linuxbrew/.linuxbrew/bin/claude",
		}
		if homebrewPrefix := strings.TrimSpace(getenv("HOMEBREW_PREFIX")); homebrewPrefix != "" {
			candidates = append([]string{filepath.Join(homebrewPrefix, "bin", "claude")}, candidates...)
		}
		return knownUnixClaudeCommandPaths(getenv, candidates)
	}
}

func knownWindowsClaudeCommandPaths(getenv func(string) string) []string {
	candidates := []string{}
	if appData := strings.TrimSpace(getenv("APPDATA")); appData != "" {
		candidates = appendWindowsClaudeNames(candidates, filepath.Join(appData, "npm"))
	}
	if userProfile := strings.TrimSpace(getenv("USERPROFILE")); userProfile != "" {
		candidates = appendWindowsClaudeNames(candidates, filepath.Join(userProfile, ".local", "bin"))
		candidates = appendWindowsClaudeNames(candidates, filepath.Join(userProfile, ".claude", "local"))
		candidates = appendWindowsClaudeNames(candidates, filepath.Join(userProfile, "node_modules", ".bin"))
	}
	return candidates
}

func knownDarwinClaudeCommandPaths(getenv func(string) string) []string {
	candidates := []string{
		"/opt/homebrew/bin/claude",
		"/usr/local/bin/claude",
	}
	if homebrewPrefix := strings.TrimSpace(getenv("HOMEBREW_PREFIX")); homebrewPrefix != "" {
		candidates = append([]string{filepath.Join(homebrewPrefix, "bin", "claude")}, candidates...)
	}
	candidates = append(candidates, knownUserClaudeCommandPaths(getenv)...)
	if home := strings.TrimSpace(getenv("HOME")); home != "" {
		candidates = append(candidates, filepath.Join(home, "Library", "pnpm", "claude"))
	}
	candidates = append(candidates, knownPackageManagerClaudeCommandPaths(getenv)...)
	return compactClaudeCommandCandidates(candidates)
}

func knownUnixClaudeCommandPaths(getenv func(string) string, systemCandidates []string) []string {
	candidates := append([]string(nil), systemCandidates...)
	candidates = append(candidates, knownUserClaudeCommandPaths(getenv)...)
	candidates = append(candidates, knownPackageManagerClaudeCommandPaths(getenv)...)
	return compactClaudeCommandCandidates(candidates)
}

func knownUserClaudeCommandPaths(getenv func(string) string) []string {
	home := strings.TrimSpace(getenv("HOME"))
	if home == "" {
		return nil
	}
	return []string{
		filepath.Join(home, ".local", "bin", "claude"),
		filepath.Join(home, ".claude", "local", "claude"),
		filepath.Join(home, ".npm-global", "bin", "claude"),
		filepath.Join(home, ".volta", "bin", "claude"),
		filepath.Join(home, ".asdf", "shims", "claude"),
		filepath.Join(home, "node_modules", ".bin", "claude"),
		filepath.Join(home, ".yarn", "bin", "claude"),
	}
}

func knownPackageManagerClaudeCommandPaths(getenv func(string) string) []string {
	home := strings.TrimSpace(getenv("HOME"))
	if home == "" {
		return nil
	}
	return []string{
		filepath.Join(home, ".bun", "bin", "claude"),
		filepath.Join(home, ".pnpm", "claude"),
	}
}

func knownClaudeCommandPathGlobs(
	goos string,
	getenv func(string) string,
	globPaths func(string) ([]string, error),
) []string {
	if goos == "windows" {
		return nil
	}
	home := strings.TrimSpace(getenv("HOME"))
	if home == "" {
		return nil
	}
	patterns := []string{
		filepath.Join(home, ".nvm", "versions", "node", "*", "bin", "claude"),
		filepath.Join(home, ".fnm", "node-versions", "*", "installation", "bin", "claude"),
		filepath.Join(home, ".nodenv", "versions", "*", "bin", "claude"),
	}
	candidates := []string{}
	for _, pattern := range patterns {
		matches, err := globPaths(pattern)
		if err != nil {
			continue
		}
		candidates = append(candidates, matches...)
	}
	return compactClaudeCommandCandidates(candidates)
}

func appendWindowsClaudeNames(candidates []string, dir string) []string {
	for _, name := range []string{"claude.exe", "claude.ps1", "claude.cmd", "claude"} {
		candidates = append(candidates, filepath.Join(dir, name))
	}
	return candidates
}

func compactClaudeCommandCandidates(candidates []string) []string {
	seen := map[string]struct{}{}
	result := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		normalized := strings.TrimSpace(candidate)
		if normalized == "" {
			continue
		}
		key := strings.ToLower(filepath.Clean(normalized))
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, normalized)
	}
	return result
}
