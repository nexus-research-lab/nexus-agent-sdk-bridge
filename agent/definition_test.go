package agent

import "testing"

func TestDefinitionCloneDeepClonesBackground(t *testing.T) {
	bg := true
	original := Definition{
		Description: "worker",
		Prompt:      "do work",
		Background:  &bg,
	}
	cloned := original.Clone()
	if cloned.Background == nil || !*cloned.Background {
		t.Fatalf("cloned.Background = %v, want true", cloned.Background)
	}
	*cloned.Background = false
	if !*original.Background {
		t.Fatal("mutating cloned.Background mutated original.Background")
	}
}
