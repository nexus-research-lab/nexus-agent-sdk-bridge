package client

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/internal/jsonvalue"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/protocol"
)

var (
	apiRetryStderrPattern = regexp.MustCompile(`API error \(attempt ([0-9]+)/([0-9]+)\):\s*(.*)`)
	apiRetryStatusPattern = regexp.MustCompile(`\b(429|529)\b`)
)

func apiRetryMessageFromStderr(line string, sessionID string) (protocol.ReceivedMessage, bool) {
	matches := apiRetryStderrPattern.FindStringSubmatch(strings.TrimSpace(line))
	if len(matches) != 4 {
		return protocol.ReceivedMessage{}, false
	}
	attempt, err := strconv.Atoi(matches[1])
	if err != nil {
		return protocol.ReceivedMessage{}, false
	}
	maxRetries, err := strconv.Atoi(matches[2])
	if err != nil {
		return protocol.ReceivedMessage{}, false
	}
	detail := strings.TrimSpace(matches[3])
	data := map[string]any{
		"message":     apiRetryMessageText(detail),
		"attempt":     attempt,
		"max_retries": maxRetries,
		"error":       classifyAPIRetryError(detail),
	}
	if status := apiRetryStatus(detail); status != "" {
		data["error_status"] = status
	}
	return protocol.ReceivedMessage{
		Type:      protocol.MessageTypeSystem,
		Subtype:   "api_retry",
		SessionID: sessionID,
		UUID:      fmt.Sprintf("api_retry_%d_%d", attempt, maxRetries),
		System: &protocol.SystemMessage{
			Subtype: "api_retry",
			Data:    data,
		},
	}, true
}

func normalizeAPIRetrySystemMessage(message protocol.ReceivedMessage) protocol.ReceivedMessage {
	if message.Type != protocol.MessageTypeSystem || message.System == nil {
		return message
	}
	if message.Subtype != "api_error" && message.System.Subtype != "api_error" {
		return message
	}
	data := cloneAPIRetryData(message.System.Data)
	data["subtype"] = "api_retry"
	if _, ok := data["attempt"]; !ok {
		if attempt := firstAPIRetryInt(data, "retryAttempt", "retry_attempt"); attempt > 0 {
			data["attempt"] = attempt
		}
	}
	if _, ok := data["max_retries"]; !ok {
		if maxRetries := firstAPIRetryInt(data, "maxRetries", "max_retries"); maxRetries > 0 {
			data["max_retries"] = maxRetries
		}
	}
	if _, ok := data["retry_delay_ms"]; !ok {
		if retryDelayMS := firstAPIRetryInt(data, "retryInMs", "retry_delay_ms"); retryDelayMS > 0 {
			data["retry_delay_ms"] = retryDelayMS
		}
	}
	if _, ok := data["error_status"]; !ok {
		if status := firstAPIRetryInt(data, "error_status", "status"); status > 0 {
			data["error_status"] = status
		} else if errorStatus := jsonvalue.IntValue(jsonvalue.MapValue(data["error"])["status"]); errorStatus > 0 {
			data["error_status"] = errorStatus
		}
	}
	if rawError, ok := data["error"]; ok && rawError != nil {
		data["raw_error"] = rawError
		data["error"] = classifyAPIRetryError(fmt.Sprint(rawError))
	} else {
		data["error"] = classifyAPIRetryError(fmt.Sprint(message.System.Data["error"]))
	}
	if jsonvalue.TrimmedStringValue(data["message"]) == "" {
		data["message"] = apiRetryMessageText(fmt.Sprint(data["error"]))
	}
	message.Subtype = "api_retry"
	message.System.Subtype = "api_retry"
	message.System.Data = data
	return message
}

func cloneAPIRetryData(source map[string]any) map[string]any {
	result := map[string]any{}
	for key, value := range source {
		result[key] = value
	}
	return result
}

func firstAPIRetryInt(data map[string]any, keys ...string) int {
	for _, key := range keys {
		if value := jsonvalue.IntValue(data[key]); value > 0 {
			return value
		}
	}
	return 0
}

func apiRetryMessageText(detail string) string {
	if classifyAPIRetryError(detail) == "rate_limit" {
		return "模型请求暂时受限，正在自动重试。"
	}
	return "API 请求失败，正在自动重试。"
}

func classifyAPIRetryError(detail string) string {
	normalized := strings.ToLower(detail)
	switch {
	case strings.Contains(normalized, "overloaded_error"),
		strings.Contains(normalized, "rate_limit"),
		strings.Contains(normalized, "rate limit"),
		strings.Contains(normalized, "529"),
		strings.Contains(normalized, "429"):
		return "rate_limit"
	case strings.Contains(normalized, "timeout") || strings.Contains(normalized, "timed out"):
		return "timeout"
	case strings.Contains(normalized, "connection") || strings.Contains(normalized, "connect"):
		return "connection"
	default:
		return "api_error"
	}
}

func apiRetryStatus(detail string) string {
	matches := apiRetryStatusPattern.FindStringSubmatch(detail)
	if len(matches) != 2 {
		return ""
	}
	return matches[1]
}

// StreamStopDiagnostics 表示最近一次 provider message_stop 的定位信息。
type StreamStopDiagnostics struct {
	Observed      bool
	MessageIndex  int
	MessagesAfter int
	Summary       string
	StopReason    string
	SessionID     string
	MessageID     string
	Model         string
}

func (d StreamStopDiagnostics) attributes() map[string]any {
	if !d.Observed {
		return nil
	}
	return map[string]any{
		"summary":        d.Summary,
		"stop_reason":    d.StopReason,
		"session_id":     d.SessionID,
		"message_id":     d.MessageID,
		"model":          d.Model,
		"message_index":  d.MessageIndex,
		"messages_after": d.MessagesAfter,
	}
}

type streamDiagnosticsTracker struct {
	currentMessageID  string
	currentModel      string
	currentStopReason string
	lastStreamStop    StreamStopDiagnostics
}

func (t *streamDiagnosticsTracker) observe(message protocol.ReceivedMessage, messageIndex int) StreamStopDiagnostics {
	if message.Type != protocol.MessageTypeStreamEvent || message.Stream == nil {
		return StreamStopDiagnostics{}
	}
	payload := streamEventPayload(message)
	eventType := jsonvalue.TrimmedStringValue(payload["type"])
	switch eventType {
	case "message_start":
		startMessage := jsonvalue.MapValue(payload["message"])
		t.currentMessageID = jsonvalue.TrimmedStringValue(startMessage["id"])
		t.currentModel = jsonvalue.TrimmedStringValue(startMessage["model"])
		t.currentStopReason = ""
	case "message_delta":
		delta := jsonvalue.MapValue(payload["delta"])
		if stopReason := jsonvalue.TrimmedStringValue(delta["stop_reason"]); stopReason != "" {
			t.currentStopReason = stopReason
		}
	case "message_stop":
		t.lastStreamStop = StreamStopDiagnostics{
			Observed:     true,
			MessageIndex: messageIndex,
			Summary:      "stream message_stop",
			StopReason: firstNonEmptyString(
				jsonvalue.TrimmedStringValue(payload["stop_reason"]),
				t.currentStopReason,
			),
			SessionID: strings.TrimSpace(message.SessionID),
			MessageID: firstNonEmptyString(
				strings.TrimSpace(receivedMessageID(message)),
				t.currentMessageID,
			),
			Model: firstNonEmptyString(
				jsonvalue.TrimmedStringValue(payload["model"]),
				t.currentModel,
			),
		}
		return t.lastStreamStop
	}
	return StreamStopDiagnostics{}
}

func (t streamDiagnosticsTracker) snapshot(messagesSeen int) StreamStopDiagnostics {
	result := t.lastStreamStop
	if !result.Observed {
		return result
	}
	if messagesSeen > result.MessageIndex {
		result.MessagesAfter = messagesSeen - result.MessageIndex
	}
	return result
}

func streamEventPayload(message protocol.ReceivedMessage) map[string]any {
	if message.Stream == nil {
		return nil
	}
	if payload := jsonvalue.MapValue(message.Stream.Event); len(payload) > 0 {
		return payload
	}
	return jsonvalue.MapValue(message.Stream.Data)
}

func appendStreamStopErrorDetail(message string, diagnostics StreamStopDiagnostics) string {
	if !diagnostics.Observed {
		return message
	}
	return fmt.Sprintf(
		"%s; last_stream_stop_summary=%q; last_stream_stop_reason=%s; messages_after_last_stream_stop=%d",
		message,
		diagnostics.Summary,
		diagnostics.StopReason,
		diagnostics.MessagesAfter,
	)
}

func receivedMessageID(message protocol.ReceivedMessage) string {
	if messageID := strings.TrimSpace(message.UUID); messageID != "" {
		return messageID
	}
	if message.Assistant != nil {
		if messageID := strings.TrimSpace(message.Assistant.Message.ID); messageID != "" {
			return messageID
		}
	}
	if message.Stream != nil {
		payload := streamEventPayload(message)
		if messagePayload := jsonvalue.MapValue(payload["message"]); len(messagePayload) > 0 {
			return jsonvalue.TrimmedStringValue(messagePayload["id"])
		}
	}
	return ""
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
