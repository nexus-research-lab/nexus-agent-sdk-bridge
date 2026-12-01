package jsonvalue

import (
	"encoding/json"
	"math"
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
