package tools

import (
	"encoding/json"
	"testing"
	"time"
)

func TestDefinitions(t *testing.T) {
	tl, err := New(nil, nil, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defs := tl.Definitions()
	want := []string{Describe, Search, Read, Query}
	if len(defs) != len(want) {
		t.Fatalf("got %d definitions", len(defs))
	}
	for i, d := range defs {
		if d.Name != want[i] || d.Description == "" {
			t.Errorf("definition %d = %s %q", i, d.Name, d.Description)
		}
		var params map[string]any
		if err := json.Unmarshal(d.Parameters, &params); err != nil {
			t.Fatalf("%s parameters: %v", d.Name, err)
		}
		// SPEC §6.0: flat objects, no top-level oneOf/anyOf, no refs.
		if params["type"] != "object" || params["oneOf"] != nil || params["anyOf"] != nil || params["$ref"] != nil {
			t.Errorf("%s parameters are not a flat object: %v", d.Name, params)
		}
	}
	// SPEC §6.1 wording, which adapters must present.
	if defs[1].Description[:len("Full-text search over past events")] != "Full-text search over past events" {
		t.Errorf("memory_search description = %q", defs[1].Description)
	}
	defs[0].Name = "changed"
	if tl.Definitions()[0].Name != Describe {
		t.Error("Definitions returned a shared slice")
	}
}

func TestTurnBudget(t *testing.T) {
	b := NewTurnBudget(Limits{Calls: 2, ResultTokens: 100, Wall: time.Second})
	if r := b.Remaining(); r != (Remaining{2, 100, 1}) {
		t.Errorf("fresh = %+v", r)
	}
	if err := b.Begin(); err != nil {
		t.Fatal(err)
	}
	b.End(41, 300*time.Millisecond) // 41 bytes is 11 tokens, rounded up
	if r := b.Remaining(); r.CallsRemaining != 1 || r.ResultTokensRemaining != 89 || r.SecondsRemaining < 0.69 || r.SecondsRemaining > 0.71 {
		t.Errorf("after one call = %+v", r)
	}
	if err := b.Begin(); err != nil {
		t.Fatal(err)
	}
	b.End(1000, 0)
	if err := b.Begin(); err == nil {
		t.Error("third call allowed")
	}
	if calls, _ := b.Used(); calls != 3 { // a refused call still counts as begun (§8.1.6 rule 6)
		t.Errorf("calls begun = %d, want 3", calls)
	}
	if r := b.Remaining(); r.CallsRemaining != 0 || r.ResultTokensRemaining != 0 {
		t.Errorf("exhausted = %+v", r)
	}
	w := NewTurnBudget(Limits{Calls: 8, ResultTokens: 100, Wall: time.Second})
	_ = w.Begin()
	w.End(0, 2*time.Second)
	if err := w.Begin(); err == nil {
		t.Error("call allowed past the wall-time limit")
	}
}
