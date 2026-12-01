package jsonvalue

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

func CloneMap(input map[string]any) map[string]any {
	if input == nil {
		return nil
	}
	output := make(map[string]any, len(input))
	for key, value := range input {
		output[key] = CloneValue(value)
	}
	return output
}

func CloneMapOrEmpty(input map[string]any) map[string]any {
	if len(input) == 0 {
		return map[string]any{}
	}
	return CloneMap(input)
}

func CloneAnySlice(input []any) []any {
	if input == nil {
		return nil
	}
	output := make([]any, 0, len(input))
	for _, item := range input {
		output = append(output, CloneValue(item))
	}
	return output
}

func CloneStringMap(input map[string]string) map[string]string {
	if input == nil {
		return nil
	}
	output := make(map[string]string, len(input))
	for key, value := range input {
		output[key] = value
	}
	return output
}

func CloneStringSlice(input []string) []string {
	return append([]string(nil), input...)
}

func CloneMapPreserveTypedSlices(input map[string]any) map[string]any {
	if input == nil {
		return nil
	}
	output := make(map[string]any, len(input))
	for key, value := range input {
		output[key] = CloneValuePreserveTypedSlices(value)
	}
	return output
}

func CloneAnySlicePreserveTypedSlices(input []any) []any {
	if input == nil {
		return nil
	}
	output := make([]any, 0, len(input))
	for _, item := range input {
		output = append(output, CloneValuePreserveTypedSlices(item))
	}
	return output
}

func CloneMapSlice(input []map[string]any) []map[string]any {
	if input == nil {
		return nil
	}
	output := make([]map[string]any, 0, len(input))
	for _, item := range input {
		output = append(output, CloneMapPreserveTypedSlices(item))
	}
	return output
}

func CloneValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return CloneMap(typed)
	case map[string]string:
		return CloneStringMap(typed)
	case []any:
		return CloneAnySlice(typed)
	case []map[string]any:
		out := make([]any, 0, len(typed))
		for _, item := range typed {
			out = append(out, CloneMap(item))
		}
		return out
	case []string:
		return CloneStringSlice(typed)
	default:
		return typed
	}
}

func CloneValuePreserveTypedSlices(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return CloneMapPreserveTypedSlices(typed)
	case map[string]string:
		return CloneStringMap(typed)
	case []any:
		return CloneAnySlicePreserveTypedSlices(typed)
	case []map[string]any:
		return CloneMapSlice(typed)
	case []string:
		return CloneStringSlice(typed)
	default:
		return typed
	}
}

func StringValue(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case json.Number:
		return typed.String()
	default:
		return ""
	}
}

func BoolValue(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "1", "true", "yes", "on":
			return true
		default:
			return false
		}
	default:
		return false
	}
}

func IntValue(value any) int {
	switch typed := value.(type) {
	case int:
		return typed
	case int8:
		return int(typed)
	case int16:
		return int(typed)
	case int32:
		return int(typed)
	case int64:
		return int(typed)
	case float32:
		return int(typed)
	case float64:
		return int(typed)
	case json.Number:
		if parsed, err := typed.Int64(); err == nil {
			return int(parsed)
		}
		return 0
	default:
		return 0
	}
}

// IntValueStrict 将动态 JSON 值解析为整数，拒绝带小数的数值。
func IntValueStrict(value any) (int, bool) {
	switch typed := value.(type) {
	case int:
		return typed, true
	case int8:
		return int(typed), true
	case int16:
		return int(typed), true
	case int32:
		return int(typed), true
	case int64:
		return int(typed), true
	case float32:
		floatValue := float64(typed)
		if math.IsNaN(floatValue) || math.IsInf(floatValue, 0) || math.Trunc(floatValue) != floatValue {
			return 0, false
		}
		return int(typed), true
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) || math.Trunc(typed) != typed {
			return 0, false
		}
		return int(typed), true
	case json.Number:
		parsed, err := typed.Int64()
		if err != nil {
			return 0, false
		}
		return int(parsed), true
	case string:
		text := strings.TrimSpace(typed)
		if text == "" {
			return 0, false
		}
		parsed, err := strconv.Atoi(text)
		if err != nil {
			return 0, false
		}
		return parsed, true
	default:
		return 0, false
	}
}
func Int64Value(value any) (int64, bool) {
	switch typed := value.(type) {
	case int:
		return int64(typed), true
	case int8:
		return int64(typed), true
	case int16:
		return int64(typed), true
	case int32:
		return int64(typed), true
	case int64:
		return typed, true
	case float32:
		return int64(typed), true
	case float64:
		return int64(typed), true
	case json.Number:
		parsed, err := typed.Int64()
		if err == nil {
			return parsed, true
		}
		return 0, false
	default:
		return 0, false
	}
}

func FloatValue(value any) float64 {
	switch typed := value.(type) {
	case int:
		return float64(typed)
	case int8:
		return float64(typed)
	case int16:
		return float64(typed)
	case int32:
		return float64(typed)
	case int64:
		return float64(typed)
	case float32:
		return float64(typed)
	case float64:
		return typed
	case json.Number:
		parsed, err := typed.Float64()
		if err == nil {
			return parsed
		}
		return 0
	default:
		return 0
	}
}

func FirstNonNil(values ...any) any {
	for _, value := range values {
		if value != nil {
			return value
		}
	}
	return nil
}

func FirstNonEmptyString(values ...any) string {
	for _, value := range values {
		if text := StringValue(value); text != "" {
			return text
		}
	}
	return ""
}

func TrimmedStringValue(value any) string {
	return strings.TrimSpace(StringValue(value))
}

func StringPointer(value any) *string {
	text := StringValue(value)
	if text == "" {
		return nil
	}
	return &text
}

// BoolPointer 将动态 JSON 值解析为 bool 指针，nil 表示字段不存在。
func BoolPointer(value any) *bool {
	if value == nil {
		return nil
	}
	parsed := BoolValue(value)
	return &parsed
}

func IntPointer(value any) *int {
	if value == nil {
		return nil
	}
	parsed := IntValue(value)
	return &parsed
}

func FirstNonNilIntPointer(values ...any) *int {
	for _, value := range values {
		if value == nil {
			continue
		}
		if parsed, ok := IntValueStrict(value); ok {
			return &parsed
		}
	}
	return nil
}

func AnyMap(value any) (map[string]any, bool) {
	switch typed := value.(type) {
	case nil:
		return nil, false
	case map[string]any:
		if typed == nil {
			return nil, false
		}
		return typed, true
	case map[string]string:
		if typed == nil {
			return nil, false
		}
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = item
		}
		return out, true
	case string, bool,
		int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64,
		float32, float64, json.Number,
		[]any, []string, []byte, []map[string]any:
		return nil, false
	default:
		data, err := json.Marshal(value)
		if err != nil {
			return nil, false
		}
		var out map[string]any
		if err := json.Unmarshal(data, &out); err != nil || out == nil {
			return nil, false
		}
		return out, true
	}
}

func AnySlice(value any) ([]any, bool) {
	switch typed := value.(type) {
	case []any:
		return typed, true
	case []map[string]any:
		out := make([]any, 0, len(typed))
		for _, item := range typed {
			out = append(out, item)
		}
		return out, true
	case []string:
		out := make([]any, 0, len(typed))
		for _, item := range typed {
			out = append(out, item)
		}
		return out, true
	default:
		return nil, false
	}
}

func MapValue(value any) map[string]any {
	if out, ok := AnyMap(value); ok {
		return out
	}
	return map[string]any{}
}

// CloneMapValue 将动态 JSON map 值解析为保留类型切片的副本。
func CloneMapValue(value any) map[string]any {
	out, ok := AnyMap(value)
	if !ok || len(out) == 0 {
		return nil
	}
	return CloneMapPreserveTypedSlices(out)
}

func SliceValue(value any) []any {
	if out, ok := AnySlice(value); ok {
		return out
	}
	return []any{}
}

func MapSliceValue(value any) []map[string]any {
	items := SliceValue(value)
	results := make([]map[string]any, 0, len(items))
	for _, item := range items {
		payload := MapValue(item)
		if len(payload) == 0 {
			continue
		}
		results = append(results, payload)
	}
	return results
}

func StringSliceValue(value any) []string {
	items := SliceValue(value)
	results := make([]string, 0, len(items))
	for _, item := range items {
		text := StringValue(item)
		if text == "" {
			continue
		}
		results = append(results, text)
	}
	return results
}
