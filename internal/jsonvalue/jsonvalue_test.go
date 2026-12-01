package jsonvalue

import (
	"encoding/json"
	"math"
	"reflect"
	"testing"
)

func TestIntValueStrictRejectsNaNInfAndFractions(t *testing.T) {
	cases := []any{
		math.NaN(),
		math.Inf(1),
		math.Inf(-1),
		float32(math.NaN()),
		float32(math.Inf(1)),
		float32(math.Inf(-1)),
		1.5,
		float32(2.25),
		"completed",
		"",
		true,
	}
	for _, value := range cases {
		if got, ok := IntValueStrict(value); ok {
			t.Fatalf("IntValueStrict(%#v) = (%d, true), want false", value, got)
		}
	}

	if got, ok := IntValueStrict(json.Number("42")); !ok || got != 42 {
		t.Fatalf("IntValueStrict(json.Number(42)) = (%d, %v), want (42, true)", got, ok)
	}
	if got, ok := IntValueStrict(" -7 "); !ok || got != -7 {
		t.Fatalf("IntValueStrict(\" -7 \") = (%d, %v), want (-7, true)", got, ok)
	}
}

func TestFirstNonNilIntPointerSkipsNonNumericValues(t *testing.T) {
	if got := FirstNonNilIntPointer(nil, "completed", "error", 1.5); got != nil {
		t.Fatalf("FirstNonNilIntPointer(non-numeric) = %d, want nil", *got)
	}
	got := FirstNonNilIntPointer("completed", json.Number("0"))
	if got == nil || *got != 0 {
		t.Fatalf("FirstNonNilIntPointer(\"completed\", 0) = %v, want &0", got)
	}
}

func TestAnyMapFastPathsAndFallback(t *testing.T) {
	if got, ok := AnyMap(nil); ok || got != nil {
		t.Fatalf("AnyMap(nil) = (%#v, %v), want (nil, false)", got, ok)
	}
	var nilMap map[string]any
	if got, ok := AnyMap(nilMap); ok || got != nil {
		t.Fatalf("AnyMap(nil map[string]any) = (%#v, %v), want (nil, false)", got, ok)
	}
	var nilStrMap map[string]string
	if got, ok := AnyMap(nilStrMap); ok || got != nil {
		t.Fatalf("AnyMap(nil map[string]string) = (%#v, %v), want (nil, false)", got, ok)
	}

	nonMapValues := []any{
		"text", true, 42, int64(7), uint(3), float64(1.5),
		json.Number("99"), []any{"a"}, []string{"b"}, []byte("raw"),
	}
	for _, value := range nonMapValues {
		if got, ok := AnyMap(value); ok || got != nil {
			t.Fatalf("AnyMap(%T) = (%#v, %v), want (nil, false)", value, got, ok)
		}
	}

	strMap := map[string]string{"a": "1"}
	gotStrMap, ok := AnyMap(strMap)
	if !ok || !reflect.DeepEqual(gotStrMap, map[string]any{"a": "1"}) {
		t.Fatalf("AnyMap(map[string]string) = (%#v, %v)", gotStrMap, ok)
	}

	type sampleStruct struct {
		Name string `json:"name"`
	}
	gotStruct, ok := AnyMap(sampleStruct{Name: "bridge"})
	if !ok || !reflect.DeepEqual(gotStruct, map[string]any{"name": "bridge"}) {
		t.Fatalf("AnyMap(struct) = (%#v, %v)", gotStruct, ok)
	}

	if got := MapValue(nil); got == nil || len(got) != 0 {
		t.Fatalf("MapValue(nil) = %#v, want empty non-nil map", got)
	}
}
