package client

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	return filepath.Dir(wd)
}

func walkNonTestGoFiles(t *testing.T, root string, fn func(relPath string, fset *token.FileSet, file *ast.File)) {
	t.Helper()
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "vendor" || name == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}
		fn(filepath.ToSlash(rel), fset, file)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
}

// TestNoClosedSourceSDKImport 守住开源 bridge 绝不依赖闭源 nexus-agent-sdk-go 的边界。
func TestNoClosedSourceSDKImport(t *testing.T) {
	root := repoRoot(t)
	goMod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatalf("read go.mod: %v", err)
	}
	if strings.Contains(string(goMod), "nexus-agent-sdk-go") {
		t.Fatalf("go.mod must not depend on closed-source nexus-agent-sdk-go")
	}
	walkNonTestGoFiles(t, root, func(relPath string, _ *token.FileSet, file *ast.File) {
		for _, imp := range file.Imports {
			importPath := strings.Trim(imp.Path.Value, `"`)
			if strings.Contains(importPath, "nexus-agent-sdk-go") {
				t.Errorf("%s imports closed-source %s", relPath, importPath)
			}
		}
	})
}

// TestPublicInternalBoundaries 确保公开契约包不泄漏内部 transport 或 supervise 实现。
func TestPublicInternalBoundaries(t *testing.T) {
	root := repoRoot(t)
	const modulePrefix = "github.com/nexus-research-lab/nexus-agent-sdk-bridge/"
	restrictedPublicDirs := map[string]map[string]bool{
		"protocol":     {"internal/jsonvalue": true},
		"agent":        {"internal/jsonvalue": true},
		"hook":         {"internal/jsonvalue": true},
		"permission":   {"internal/jsonvalue": true},
		"mcp":          {"internal/jsonvalue": true},
		"runtimes/nxs": {"internal/jsonvalue": true},
		"tools":        {"internal/jsonvalue": true, "internal/mcpbridge": true},
	}
	walkNonTestGoFiles(t, root, func(relPath string, _ *token.FileSet, file *ast.File) {
		dir := filepath.ToSlash(filepath.Dir(relPath))
		allowed, restricted := restrictedPublicDirs[dir]
		if !restricted {
			return
		}
		for _, imp := range file.Imports {
			importPath := strings.Trim(imp.Path.Value, `"`)
			if !strings.HasPrefix(importPath, modulePrefix+"internal/") {
				continue
			}
			relImport := strings.TrimPrefix(importPath, modulePrefix)
			if !allowed[relImport] {
				t.Errorf("public package %s (%s) must not import %s", dir, relPath, relImport)
			}
		}
	})
}

// TestNoGlobalWireCasingConverter 禁止在协议/客户端引入全局 snake/camel 转换器，
// 同时将 protocol/ 中的 FirstNon* 兼容读取棘轮锁定在当前基线以内。
func TestNoGlobalWireCasingConverter(t *testing.T) {
	root := repoRoot(t)
	forbiddenFunc := regexp.MustCompile(`(?i)((to|convert|normalize).*(camel|snake)|(camel|snake).*keys)`)
	protocolFirstNonCalls := 0
	const maxProtocolFirstNonCalls = 8

	walkNonTestGoFiles(t, root, func(relPath string, _ *token.FileSet, file *ast.File) {
		ast.Inspect(file, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.FuncDecl:
				if forbiddenFunc.MatchString(node.Name.Name) {
					t.Errorf("%s defines forbidden global wire casing converter %q", relPath, node.Name.Name)
				}
			case *ast.CallExpr:
				if !strings.HasPrefix(relPath, "protocol/") {
					return true
				}
				sel, ok := node.Fun.(*ast.SelectorExpr)
				if ok && strings.HasPrefix(sel.Sel.Name, "FirstNon") {
					protocolFirstNonCalls++
				}
			}
			return true
		})
	})

	if protocolFirstNonCalls > maxProtocolFirstNonCalls {
		t.Errorf("protocol/ FirstNon* calls = %d, exceeds ratchet ceiling %d", protocolFirstNonCalls, maxProtocolFirstNonCalls)
	}
}

// TestSuperviseNeverCallsProcessChdir 守住宿主侧监督引导（socket bind/connect 等）禁止进程级 chdir 的约束；
// 仅独立引导子进程入口 internal/supervise/helper_darwin.go 在 syscall.Exec 前切换到目标工作目录。
func TestSuperviseNeverCallsProcessChdir(t *testing.T) {
	root := repoRoot(t)
	walkNonTestGoFiles(t, root, func(relPath string, _ *token.FileSet, file *ast.File) {
		if !strings.HasPrefix(relPath, "supervision/") && !strings.HasPrefix(relPath, "internal/supervise/") {
			return
		}
		if relPath == "internal/supervise/helper_darwin.go" {
			return
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkg, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			if (pkg.Name == "os" || pkg.Name == "syscall" || pkg.Name == "unix") && sel.Sel.Name == "Chdir" {
				t.Errorf("%s calls process-wide %s.Chdir; use thread-local relative directory handles instead", relPath, pkg.Name)
			}
			return true
		})
	})
}

// TestSandboxSettingsSingleSourceOfTruth 反射校验 SandboxSettings 中每个 nxs 沙箱字段都
// 登记在 nxsSandboxCapabilitySpecs、不泄漏进普通 settings map 且驱动重启指纹变化。
func TestSandboxSettingsSingleSourceOfTruth(t *testing.T) {
	claudeOnlyFields := map[string]bool{
		"RequireClaudeRestricted":    true,
		"RequireClaudeNativeSandbox": true,
	}
	cliPath := filepath.Join(t.TempDir(), "nxs")
	baseOpts := Options{CLIPath: cliPath, Runtime: RuntimeOptions{Kind: RuntimeNXS}}
	baseFingerprint, err := baseOpts.OptionsFingerprint()
	if err != nil {
		t.Fatalf("base OptionsFingerprint: %v", err)
	}
	baseFP := baseFingerprint.SandboxContract

	rt := reflect.TypeOf(SandboxSettings{})
	nxsFieldCount := 0
	for i := 0; i < rt.NumField(); i++ {
		field := rt.Field(i)
		if !field.IsExported() {
			continue
		}
		isSandboxContract := strings.HasPrefix(field.Name, "Require") || field.Name == "Resources"
		if !isSandboxContract {
			continue
		}
		if claudeOnlyFields[field.Name] {
			if tag := field.Tag.Get("json"); tag != "-" {
				t.Errorf("SandboxSettings.%s must have json:\"-\", got %q", field.Name, tag)
			}
			continue
		}
		nxsFieldCount++

		settings := &SandboxSettings{}
		fv := reflect.ValueOf(settings).Elem().FieldByIndex(field.Index)
		switch fv.Kind() {
		case reflect.Bool:
			fv.SetBool(true)
		case reflect.Ptr:
			fv.Set(reflect.ValueOf(&SandboxResourcePolicy{
				Version:     1,
				WriteScope:  SandboxWriteScopeReadOnly,
				ScratchRoot: t.TempDir(),
			}))
		default:
			t.Fatalf("unexpected SandboxSettings.%s kind %s", field.Name, fv.Kind())
		}

		// 1. 必须被至少一个 nxsSandboxCapabilitySpecs 条目激活。
		matchedSpec := false
		for _, spec := range nxsSandboxCapabilitySpecs {
			if spec.enabled(settings) {
				matchedSpec = true
				break
			}
		}
		if !matchedSpec {
			t.Errorf("SandboxSettings.%s is missing from nxsSandboxCapabilitySpecs", field.Name)
		}

		// 2. 除顶层 RequireSandbox 外，所有子能力字段与 Resources 均不得泄漏到普通 settings["sandbox"] payload。
		if field.Name != "RequireSandbox" {
			if tag := field.Tag.Get("json"); tag != "-" {
				t.Errorf("SandboxSettings.%s must have json:\"-\", got %q", field.Name, tag)
			}
			if raw := sandboxSettingsMap(settings); len(raw) != 0 {
				t.Errorf("SandboxSettings.%s leaked into sandboxSettingsMap: %v", field.Name, raw)
			}
		}

		// 3. 变化必须引起 SandboxContract 指纹变化。
		opts := Options{
			CLIPath: cliPath,
			Runtime: RuntimeOptions{Kind: RuntimeNXS},
			Sandbox: settings,
		}
		gotFingerprint, err := opts.OptionsFingerprint()
		if err != nil {
			t.Fatalf("OptionsFingerprint(%s): %v", field.Name, err)
		}
		if gotFingerprint.SandboxContract == baseFP {
			t.Errorf("SandboxSettings.%s did not change OptionsFingerprint().SandboxContract", field.Name)
		}
	}

	if nxsFieldCount != len(nxsSandboxCapabilitySpecs) {
		t.Errorf("SandboxSettings has %d nxs contract fields, but nxsSandboxCapabilitySpecs has %d entries", nxsFieldCount, len(nxsSandboxCapabilitySpecs))
	}
}

// TestAllCapabilitiesHandledInSupports 确保 state.go 中声明的每个 Capability 常量都在
// sessionCore.supports 或 nxsSandboxCapabilitySpecs 中被显式处理，且 rpc.go 不直接按
// RuntimeNXS 替代能力判定。
func TestAllCapabilitiesHandledInSupports(t *testing.T) {
	root := repoRoot(t)
	fset := token.NewFileSet()
	stateFile, err := parser.ParseFile(fset, filepath.Join(root, "client", "state.go"), nil, 0)
	if err != nil {
		t.Fatalf("parse client/state.go: %v", err)
	}

	declared := map[string]bool{}
	handledInSwitch := map[string]bool{}
	for _, decl := range stateFile.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			if d.Tok != token.CONST {
				continue
			}
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, name := range vs.Names {
					if strings.HasPrefix(name.Name, "Capability") {
						declared[name.Name] = true
					}
				}
			}
		case *ast.FuncDecl:
			if d.Name.Name != "supports" {
				continue
			}
			ast.Inspect(d.Body, func(n ast.Node) bool {
				cc, ok := n.(*ast.CaseClause)
				if !ok {
					return true
				}
				for _, expr := range cc.List {
					if id, ok := expr.(*ast.Ident); ok && strings.HasPrefix(id.Name, "Capability") {
						handledInSwitch[id.Name] = true
					}
				}
				return true
			})
		}
	}

	sandboxCaps := map[Capability]bool{}
	for _, spec := range nxsSandboxCapabilitySpecs {
		sandboxCaps[spec.capability] = true
	}

	// 验证 sandbox capability 常量映射：通过名称后缀与 nxsSandboxCapabilitySpecs 对齐。
	sandboxFile, err := parser.ParseFile(fset, filepath.Join(root, "client", "sandbox.go"), nil, 0)
	if err != nil {
		t.Fatalf("parse client/sandbox.go: %v", err)
	}
	handledInSpecs := map[string]bool{}
	ast.Inspect(sandboxFile, func(n ast.Node) bool {
		kv, ok := n.(*ast.KeyValueExpr)
		if !ok {
			return true
		}
		key, ok := kv.Key.(*ast.Ident)
		if !ok || key.Name != "capability" {
			return true
		}
		if val, ok := kv.Value.(*ast.Ident); ok && strings.HasPrefix(val.Name, "Capability") {
			handledInSpecs[val.Name] = true
		}
		return true
	})

	for capName := range declared {
		if !handledInSwitch[capName] && !handledInSpecs[capName] {
			t.Errorf("Capability %s is declared in client/state.go but unhandled in supports() and nxsSandboxCapabilitySpecs", capName)
		}
	}

	// 检查 client/rpc.go 中不再直接拿 RuntimeNXS 替代 c.supports(...) 判定。
	rpcFile, err := parser.ParseFile(fset, filepath.Join(root, "client", "rpc.go"), nil, 0)
	if err != nil {
		t.Fatalf("parse client/rpc.go: %v", err)
	}
	ast.Inspect(rpcFile, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Name == "RuntimeNXS" {
			t.Errorf("client/rpc.go references RuntimeNXS directly; gate optional controls via c.supports(Capability...)")
		}
		return true
	})
}

// TestProtocolCapabilitiesDeclaredInProtocolPackage 冻结 client/state.go 中历史私有的 *_v1 协议能力字面量；
// 新增 wire 协议能力常量必须在 protocol/ 包导出（与 protocol.CapabilityRuntimeConfigV1 一致），禁止继续在 client/ 内私有硬编码。
func TestProtocolCapabilitiesDeclaredInProtocolPackage(t *testing.T) {
	legacyPrivateCaps := map[string]bool{
		"subagent_control_v1":         true,
		"auto_review_v1":              true,
		"required_sandbox_v1":         true,
		"sandbox_file_tools_v1":       true,
		"sandbox_search_tools_v1":     true,
		"sandbox_media_files_v1":      true,
		"sandbox_media_network_v1":    true,
		"sandbox_mcp_network_v1":      true,
		"sandbox_mcp_helpers_v1":      true,
		"sandbox_mcp_stdio_v1":        true,
		"sandbox_notebook_files_v1":   true,
		"sandbox_skill_files_v1":      true,
		"sandbox_context_files_v1":    true,
		"sandbox_project_files_v1":    true,
		"sandbox_managed_policy_v1":   true,
		"sandbox_settings_files_v1":   true,
		"sandbox_resources_v1":        true,
		"hook_response_ack_v1":        true,
		"message_execution_policy_v1": true,
		"running_input_v1":            true,
	}
	seenLegacy := map[string]bool{}
	capPattern := regexp.MustCompile(`^[a-z][a-z0-9_]*_v[0-9]+$`)

	root := repoRoot(t)
	walkNonTestGoFiles(t, filepath.Join(root, "client"), func(relPath string, _ *token.FileSet, file *ast.File) {
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			val := strings.Trim(lit.Value, `"`)
			if !capPattern.MatchString(val) {
				return true
			}
			if legacyPrivateCaps[val] {
				seenLegacy[val] = true
				return true
			}
			t.Errorf("client/%s declares wire protocol capability %q privately; export protocol.Capability*V1 in protocol/ instead", relPath, val)
			return true
		})
	})

	for capName := range legacyPrivateCaps {
		if !seenLegacy[capName] {
			t.Errorf("stale legacyPrivateCaps entry %q; remove it now that it is declared in protocol/", capName)
		}
	}
}

// TestNoGEBProtocolBoilerplate 禁止在 doc.go 中重新引入 L2/[PROTOCOL]/成员清单模板。
func TestNoGEBProtocolBoilerplate(t *testing.T) {
	root := repoRoot(t)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			name := entry.Name()
			if name == ".git" || name == "vendor" || name == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Name() != "doc.go" {
			return nil
		}
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		text := string(raw)
		if strings.Contains(text, "L2 |") || strings.Contains(text, "[PROTOCOL]:") || strings.Contains(text, "成员清单") {
			rel, _ := filepath.Rel(root, path)
			t.Errorf("%s contains retired GEB L2/[PROTOCOL] boilerplate; keep concise standard GoDoc only", filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
