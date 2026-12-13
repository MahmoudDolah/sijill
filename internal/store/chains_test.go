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

// Record writes a turn in one transaction: a result finds its call earlier
// in the batch, and a batch that fails stores neither events nor chain.
func TestRecordIsOneTransaction(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t, Options{})
	src := Source{Adapter: "proxy"}
	call := Event{SessionID: "s1", TS: "2026-12-01T10:00:00Z", Actor: "assistant", Kind: "tool_call", Name: "memory_search",
		Payload: json.RawMessage(`{"tool_call_id":"c1","arguments":{}}`), Source: src, Internal: true}
	result := Event{SessionID: "s1", TS: "2026-12-01T10:00:00Z", Actor: "tool", Kind: "tool_result",
		Payload: json.RawMessage(`{"tool_call_id":"c1","is_error":false}`), Source: src, Internal: true}
	res, err := s.Record(ctx, []RecordEvent{{Event: call}, {Event: result, ParentToolCallID: "c1"}},
		[]ChainUpdate{{SessionID: "s1", From: 0, Hashes: []string{"a", "b"}}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.GetEvent(ctx, res[1].EventID)
	if err != nil || got.ParentID != res[0].EventID || got.Name != "memory_search" {
		t.Errorf("result = %+v, %v; want parent %s and the call's name", got, err, res[0].EventID)
	}

	bad := Event{SessionID: "s1", TS: "not a time", Actor: "user", Kind: "message", Source: src}
	if _, err := s.Record(ctx, []RecordEvent{{Event: call}, {Event: bad}},
		[]ChainUpdate{{SessionID: "s1", From: 2, Hashes: []string{"c"}}}); err == nil {
		t.Fatal("Record with an invalid event succeeded")
	}
	chains, err := s.LoadChains(ctx)
	if err != nil || len(chains) != 1 || !slices.Equal(chains[0].Hashes, []string{"a", "b"}) {
		t.Errorf("chains after a failed Record = %+v, %v; want a, b", chains, err)
	}
	var n int
	if err := s.reader.QueryRowContext(ctx, `SELECT count(*) FROM events`).Scan(&n); err != nil || n != 2 {
		t.Errorf("%d events after a failed Record, want 2", n)
	}
}
