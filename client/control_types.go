package client

import (
	"strings"

	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/internal/jsonvalue"
)

// ContextUsageCategory 表示上下文使用分类。
type ContextUsageCategory struct {
	Name       string `json:"name,omitempty"`
	Tokens     int    `json:"tokens,omitempty"`
	Color      string `json:"color,omitempty"`
	IsDeferred bool   `json:"isDeferred,omitempty"`
}

// ContextUsageEntry 表示上下文使用明细中的通用条目。
type ContextUsageEntry struct {
	Name       string         `json:"name,omitempty"`
	Path       string         `json:"path,omitempty"`
	Type       string         `json:"type,omitempty"`
	ServerName string         `json:"serverName,omitempty"`
	IsLoaded   bool           `json:"isLoaded,omitempty"`
	AgentType  string         `json:"agentType,omitempty"`
	Source     string         `json:"source,omitempty"`
	Tokens     int            `json:"tokens,omitempty"`
	Raw        map[string]any `json:"raw,omitempty"`
}

// ContextUsageGridCell 表示网格中的单个单元格。
type ContextUsageGridCell struct {
	Color          string         `json:"color,omitempty"`
	IsFilled       bool           `json:"isFilled,omitempty"`
	CategoryName   string         `json:"categoryName,omitempty"`
	Tokens         int            `json:"tokens,omitempty"`
	Percentage     float64        `json:"percentage,omitempty"`
	SquareFullness float64        `json:"squareFullness,omitempty"`
	Raw            map[string]any `json:"raw,omitempty"`
}

// ContextUsageSlashCommands 表示 slash command 的上下文占用汇总。
type ContextUsageSlashCommands struct {
	TotalCommands    int            `json:"totalCommands,omitempty"`
	IncludedCommands int            `json:"includedCommands,omitempty"`
	Tokens           int            `json:"tokens,omitempty"`
	Raw              map[string]any `json:"raw,omitempty"`
}

// ContextUsageAPIUsage 表示 API 账单相关使用情况。
type ContextUsageAPIUsage struct {
	InputTokens              int            `json:"input_tokens,omitempty"`
	OutputTokens             int            `json:"output_tokens,omitempty"`
	CacheCreationInputTokens int            `json:"cache_creation_input_tokens,omitempty"`
	CacheReadInputTokens     int            `json:"cache_read_input_tokens,omitempty"`
	Raw                      map[string]any `json:"raw,omitempty"`
}

// ContextUsageResponse 表示 Session.Control().ContextUsage 的结果。
type ContextUsageResponse struct {
	Categories           []ContextUsageCategory    `json:"categories,omitempty"`
	TotalTokens          int                       `json:"totalTokens,omitempty"`
	MaxTokens            int                       `json:"maxTokens,omitempty"`
	RawMaxTokens         int                       `json:"rawMaxTokens,omitempty"`
	Percentage           float64                   `json:"percentage,omitempty"`
	Model                string                    `json:"model,omitempty"`
	IsAutoCompactEnabled bool                      `json:"isAutoCompactEnabled,omitempty"`
	MemoryFiles          []ContextUsageEntry       `json:"memoryFiles,omitempty"`
	MCPTools             []ContextUsageEntry       `json:"mcpTools,omitempty"`
	Agents               []ContextUsageEntry       `json:"agents,omitempty"`
	GridRows             [][]ContextUsageGridCell  `json:"gridRows,omitempty"`
	AutoCompactThreshold int                       `json:"autoCompactThreshold,omitempty"`
	DeferredBuiltinTools []ContextUsageEntry       `json:"deferredBuiltinTools,omitempty"`
	SystemTools          []ContextUsageEntry       `json:"systemTools,omitempty"`
	SystemPromptSections []ContextUsageEntry       `json:"systemPromptSections,omitempty"`
	SlashCommands        ContextUsageSlashCommands `json:"slashCommands,omitempty"`
	APIUsage             ContextUsageAPIUsage      `json:"apiUsage,omitempty"`
	Raw                  map[string]any            `json:"raw,omitempty"`
}

// RewindFilesResult 表示 Session.Control().RewindFiles 的结果。
type RewindFilesResult struct {
	CanRewind    bool           `json:"canRewind,omitempty"`
	Error        string         `json:"error,omitempty"`
	FilesChanged []string       `json:"filesChanged,omitempty"`
	Insertions   int            `json:"insertions,omitempty"`
	Deletions    int            `json:"deletions,omitempty"`
	Raw          map[string]any `json:"raw,omitempty"`
}

// SlashCommand 对齐 Claude Agent SDK 初始化控制面公开的命令描述。
type SlashCommand struct {
	Name         string         `json:"name,omitempty"`
	Description  string         `json:"description,omitempty"`
	ArgumentHint string         `json:"argumentHint,omitempty"`
	Raw          map[string]any `json:"raw,omitempty"`
}

// ModelInfo 表示当前会话可选模型。
type ModelInfo struct {
	ID          string         `json:"value,omitempty"`
	Name        string         `json:"name,omitempty"`
	DisplayName string         `json:"displayName,omitempty"`
	Vendor      string         `json:"description,omitempty"`
	Raw         map[string]any `json:"raw,omitempty"`
}

// AgentInfo 表示当前会话可用 agent。
type AgentInfo struct {
	Name        string         `json:"name,omitempty"`
	Description string         `json:"description,omitempty"`
	Prompt      string         `json:"prompt,omitempty"`
	Model       string         `json:"model,omitempty"`
	Raw         map[string]any `json:"raw,omitempty"`
}

// AccountInfo 表示当前会话的账号快照。
type AccountInfo struct {
	APIProvider      string         `json:"apiProvider,omitempty"`
	APIKeySource     string         `json:"apiKeySource,omitempty"`
	Email            string         `json:"email,omitempty"`
	Organization     string         `json:"organization,omitempty"`
	SubscriptionType string         `json:"subscriptionType,omitempty"`
	TokenSource      string         `json:"tokenSource,omitempty"`
	Raw              map[string]any `json:"raw,omitempty"`
}

// InitializationResult 表示 runtime 初始化后的公开只读快照。
type InitializationResult struct {
	Account               AccountInfo    `json:"account,omitempty"`
	Agents                []AgentInfo    `json:"agents,omitempty"`
	AvailableOutputStyles []string       `json:"available_output_styles,omitempty"`
	Commands              []SlashCommand `json:"commands,omitempty"`
	Models                []ModelInfo    `json:"models,omitempty"`
	OutputStyle           string         `json:"output_style,omitempty"`
	FastModeState         string         `json:"fast_mode_state,omitempty"`
	Raw                   map[string]any `json:"raw,omitempty"`
}

// SettingsSource 表示 settings 的单个来源。
type SettingsSource struct {
	Source   string         `json:"source,omitempty"`
	Settings map[string]any `json:"settings,omitempty"`
	Raw      map[string]any `json:"raw,omitempty"`
}

// SettingsApplied 表示已经投影到 runtime 状态的 settings。
type SettingsApplied struct {
	Model  string         `json:"model,omitempty"`
	Effort *string        `json:"effort,omitempty"`
	Raw    map[string]any `json:"raw,omitempty"`
}

// SettingsResponse 表示 Session.Control().GetSettings 的结果。
type SettingsResponse struct {
	Effective map[string]any   `json:"effective,omitempty"`
	Sources   []SettingsSource `json:"sources,omitempty"`
	Applied   SettingsApplied  `json:"applied,omitempty"`
	Raw       map[string]any   `json:"raw,omitempty"`
}

// AutoDreamStatus 表示一次 AutoDream 检查的终态。
type AutoDreamStatus string

const (
	// AutoDreamStatusSkipped 表示当前未满足执行条件。
	AutoDreamStatusSkipped AutoDreamStatus = "skipped"
	// AutoDreamStatusCompleted 表示记忆巩固已经完成。
	AutoDreamStatusCompleted AutoDreamStatus = "completed"
)

// AutoDreamResult 表示 nxs 对 AutoDream 唤醒请求的处理结果。
type AutoDreamResult struct {
	Status           AutoDreamStatus `json:"status,omitempty"`
	Reason           string          `json:"reason,omitempty"`
	SessionsReviewed int             `json:"sessions_reviewed,omitempty"`
	NextCheckAtMS    int64           `json:"next_check_at_ms,omitempty"`
	Summary          string          `json:"summary,omitempty"`
	WrittenPaths     []string        `json:"written_paths,omitempty"`
	Raw              map[string]any  `json:"raw,omitempty"`
}

// initializeSnapshot 表示 runtime 初始化响应内部快照。
type initializeSnapshot struct {
	SessionID             string
	ProtocolCapabilities  []string
	Commands              []SlashCommand
	Agents                []AgentInfo
	OutputStyle           string
	AvailableOutputStyles []string
	Models                []ModelInfo
	Account               AccountInfo
	FastModeState         string
	Raw                   map[string]any
}

// decodeRawItems 将对象数组逐项解码并按需挂载原始 map。
func decodeRawItems[T any](raw any, attach func(*T, map[string]any)) []T {
	items := jsonvalue.MapSliceValue(raw)
	result := make([]T, 0, len(items))
	for _, item := range items {
		decoded := jsonvalue.DecodeMapInto[T](item)
		if attach != nil {
			attach(&decoded, item)
		}
		result = append(result, decoded)
	}
	return result
}

func cloneRawSlice[T any](items []T, cloneRaw func(*T)) []T {
	result := make([]T, len(items))
	copy(result, items)
	for i := range result {
		cloneRaw(&result[i])
	}
	return result
}

func cloneNonNilMapPreserveTyped(payload map[string]any) map[string]any {
	if cloned := jsonvalue.CloneMapPreserveTypedSlices(payload); cloned != nil {
		return cloned
	}
	return map[string]any{}
}

func decodeInitializeSnapshot(payload map[string]any) initializeSnapshot {
	accountRaw := jsonvalue.MapValue(payload["account"])
	account := jsonvalue.DecodeMapInto[AccountInfo](accountRaw)
	account.Raw = accountRaw
	return initializeSnapshot{
		SessionID:             jsonvalue.StringValue(payload["session_id"]),
		ProtocolCapabilities:  jsonvalue.StringSliceValue(payload["protocol_capabilities"]),
		Commands:              decodeSlashCommands(payload["commands"]),
		Agents:                decodeRawItems(payload["agents"], func(a *AgentInfo, raw map[string]any) { a.Raw = raw }),
		OutputStyle:           jsonvalue.StringValue(payload["output_style"]),
		AvailableOutputStyles: jsonvalue.StringSliceValue(payload["available_output_styles"]),
		Models: decodeRawItems(payload["models"], func(m *ModelInfo, raw map[string]any) {
			m.Name = m.ID
			m.Raw = raw
		}),
		Account:       account,
		FastModeState: jsonvalue.StringValue(payload["fast_mode_state"]),
		Raw:           payload,
	}
}

func decodeSlashCommands(raw any) []SlashCommand {
	items := jsonvalue.MapSliceValue(raw)
	result := make([]SlashCommand, 0, len(items))
	for _, item := range items {
		if b, ok := item["userInvocable"].(bool); ok && !b {
			continue
		}
		if s, ok := item["userInvocable"].(string); ok && strings.EqualFold(strings.TrimSpace(s), "false") {
			continue
		}
		cmd := jsonvalue.DecodeMapInto[SlashCommand](item)
		if cmd.Name = strings.TrimSpace(cmd.Name); cmd.Name == "" {
			continue
		}
		cmd.Raw = item
		result = append(result, cmd)
	}
	return result
}

func cloneInitializationResult(info initializeSnapshot) InitializationResult {
	return InitializationResult{
		Account:               cloneAccountInfo(info.Account),
		Agents:                cloneAgentInfos(info.Agents),
		AvailableOutputStyles: jsonvalue.CloneStringSlice(info.AvailableOutputStyles),
		Commands:              cloneSlashCommands(info.Commands),
		Models:                cloneModelInfos(info.Models),
		OutputStyle:           info.OutputStyle,
		FastModeState:         info.FastModeState,
		Raw:                   jsonvalue.CloneMapOrEmpty(info.Raw),
	}
}

func cloneSlashCommands(commands []SlashCommand) []SlashCommand {
	result := make([]SlashCommand, 0, len(commands))
	for _, cmd := range commands {
		if cmd.Name = strings.TrimSpace(cmd.Name); cmd.Name == "" {
			continue
		}
		cmd.Raw = jsonvalue.CloneMap(cmd.Raw)
		result = append(result, cmd)
	}
	return result
}

func cloneModelInfos(models []ModelInfo) []ModelInfo {
	return cloneRawSlice(models, func(m *ModelInfo) { m.Raw = jsonvalue.CloneMap(m.Raw) })
}

func cloneAgentInfos(agents []AgentInfo) []AgentInfo {
	return cloneRawSlice(agents, func(a *AgentInfo) { a.Raw = jsonvalue.CloneMap(a.Raw) })
}

func cloneAccountInfo(account AccountInfo) AccountInfo {
	account.Raw = jsonvalue.CloneMapOrEmpty(account.Raw)
	return account
}

func decodeSettingsResponse(payload map[string]any) SettingsResponse {
	res := SettingsResponse{
		Effective: jsonvalue.CloneMapPreserveTypedSlices(jsonvalue.MapValue(payload["effective"])),
		Sources: decodeRawItems(payload["sources"], func(s *SettingsSource, item map[string]any) {
			s.Settings = jsonvalue.CloneMapPreserveTypedSlices(jsonvalue.MapValue(item["settings"]))
			s.Raw = jsonvalue.CloneMapPreserveTypedSlices(item)
		}),
		Raw: cloneNonNilMapPreserveTyped(payload),
	}
	if applied := jsonvalue.MapValue(payload["applied"]); len(applied) > 0 {
		res.Applied = jsonvalue.DecodeMapInto[SettingsApplied](applied)
		res.Applied.Raw = jsonvalue.CloneMapPreserveTypedSlices(applied)
	}
	return res
}

func decodeAutoDreamResult(payload map[string]any) AutoDreamResult {
	res := jsonvalue.DecodeMapInto[AutoDreamResult](payload)
	res.Raw = cloneNonNilMapPreserveTyped(payload)
	return res
}

func decodeContextUsageResponse(payload map[string]any) ContextUsageResponse {
	attachEntryRaw := func(e *ContextUsageEntry, item map[string]any) { e.Raw = item }
	res := jsonvalue.DecodeMapInto[ContextUsageResponse](payload)
	res.Categories = decodeRawItems[ContextUsageCategory](payload["categories"], nil)
	res.MemoryFiles = decodeRawItems(payload["memoryFiles"], attachEntryRaw)
	res.MCPTools = decodeRawItems(payload["mcpTools"], attachEntryRaw)
	res.Agents = decodeRawItems(payload["agents"], attachEntryRaw)
	res.DeferredBuiltinTools = decodeRawItems(payload["deferredBuiltinTools"], attachEntryRaw)
	res.SystemTools = decodeRawItems(payload["systemTools"], attachEntryRaw)
	res.SystemPromptSections = decodeRawItems(payload["systemPromptSections"], attachEntryRaw)
	rows := jsonvalue.SliceValue(payload["gridRows"])
	res.GridRows = make([][]ContextUsageGridCell, 0, len(rows))
	for _, rowRaw := range rows {
		res.GridRows = append(res.GridRows, decodeRawItems(rowRaw, func(c *ContextUsageGridCell, item map[string]any) { c.Raw = item }))
	}
	res.SlashCommands.Raw = jsonvalue.MapValue(payload["slashCommands"])
	res.APIUsage.Raw = jsonvalue.MapValue(payload["apiUsage"])
	res.Raw = payload
	return res
}

func decodeRewindFilesResult(payload map[string]any) RewindFilesResult {
	res := jsonvalue.DecodeMapInto[RewindFilesResult](payload)
	res.Raw = payload
	return res
}
