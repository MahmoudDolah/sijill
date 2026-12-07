package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

func TestChainsAndToolCalls(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t, Options{})
	if err := s.SaveChain(ctx, "s1", 0, []string{"a", "b", "c"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveChain(ctx, "s1", 1, []string{"x"}); err != nil { // diverged after the first message
		t.Fatal(err)
	}
	if err := s.SaveChain(ctx, "s2", 0, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	chains, err := s.LoadChains(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(chains) != 2 || !slices.Equal(chains[0].Hashes, []string{"a", "x"}) || !slices.Equal(chains[1].Hashes, []string{"a"}) {
		t.Errorf("chains %+v", chains)
	}

	src := Source{Adapter: "t"}
	res, err := s.Append(ctx, []Event{
		{SessionID: "s1", TS: "2026-12-01T10:00:00Z", Actor: "assistant", Kind: "tool_call", Name: "x", Payload: json.RawMessage(`{"tool_call_id":"c1"}`), Source: src},
		{SessionID: "s1", TS: "2026-12-01T10:00:01Z", Actor: "assistant", Kind: "tool_call", Name: "x", Payload: json.RawMessage(`{"tool_call_id":"c1"}`), Source: src, Internal: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if id, err := s.FindToolCall(ctx, "s1", "c1"); err != nil || id != res[1].EventID {
		t.Errorf("FindToolCall = %s, %v; want the latest, %s", id, err, res[1].EventID)
	}
	if _, err := s.FindToolCall(ctx, "s2", "c1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("other session: %v", err)
	}
}
