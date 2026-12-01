package jsonvalue

import (
	"encoding/json"
	"reflect"
	"testing"
)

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

func BenchmarkAnyMapNil(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, ok := AnyMap(nil); ok {
			b.Fatal("unexpected ok")
		}
	}
}

func BenchmarkAnyMapStringScalar(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, ok := AnyMap("not-a-map"); ok {
			b.Fatal("unexpected ok")
		}
	}
}
