package client

import (
	"fmt"
	"sort"
	"strings"
)

const maxW3CTraceStateLength = 512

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
