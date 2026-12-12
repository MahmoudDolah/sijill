package conformance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/MahmoudDolah/sijill/internal/store"
)

var normalizedTS = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{6}Z$`)

func testEventSchema(t *testing.T, newBackend func(t *testing.T) Backend) {
	ctx := context.Background()
	const ts = "2026-12-01T10:00:00Z"

	t.Run("valid kinds accepted", func(t *testing.T) {
		b := newBackend(t)
		src := store.Source{Adapter: "conformance", Client: "c", Model: "m"}
		evs := []store.Event{
			{SessionID: "s1", TS: ts, Actor: "harness", Kind: "session_start", Payload: json.RawMessage(`{"project":"p","cwd":"/x"}`), Source: src},
			msg("s1", ts, "hello"),
			{SessionID: "s1", TS: ts, Actor: "assistant", Kind: "tool_call", Name: "bash", Payload: json.RawMessage(`{"tool_call_id":"t1","arguments":{"cmd":"ls"}}`), Source: src},
			{SessionID: "s1", TS: ts, Actor: "assistant", Kind: "tool_call", Name: "bash", Payload: json.RawMessage(`{"tool_call_id":"t2","arguments":"not json"}`), Source: src},
			{SessionID: "s1", TS: ts, Actor: "tool", Kind: "tool_result", Name: "bash", Content: str("ok"), Payload: json.RawMessage(`{"tool_call_id":"t1","is_error":false}`), Source: src},
			{SessionID: "s1", TS: ts, Actor: "user", Kind: "feedback", Payload: json.RawMessage(`{"signal":"correction","score":-1}`), Source: src},
			{SessionID: "s1", TS: ts, Actor: "user", Kind: "note", Content: str("remember tabs"), Source: src},
			{SessionID: "s1", TS: ts, Actor: "harness", Kind: "compaction_marker", Payload: json.RawMessage(`{"kept_prefix_len":3,"dropped_count":2}`), Source: src},
			{SessionID: "s1", TS: ts, Actor: "harness", Kind: "session_end", Payload: json.RawMessage(`{}`), Source: src},
			{SessionID: "a.b:c-d_9", TS: ts, Actor: "system", Kind: "message", Content: str("sys"), Source: src, Internal: true,
				Attrs: map[string]any{"gen_ai.usage.input_tokens": 12, "sijill.custom": "v", "x.flag": true}},
		}
		mustAppend(t, b.Store, evs...)
		if n := count(t, b, `SELECT count(*) FROM events`); n != len(evs) {
			t.Errorf("stored %d events, want %d", n, len(evs))
		}
	})

	t.Run("invalid rejected", func(t *testing.T) {
		b := newBackend(t)
		base := msg("s1", ts, "x")
		mod := func(f func(e *store.Event)) store.Event { e := base; f(&e); return e }
		tests := []struct {
			name string
			ev   store.Event
		}{
			{"missing session_id", mod(func(e *store.Event) { e.SessionID = "" })},
			{"bad session_id chars", mod(func(e *store.Event) { e.SessionID = "has space" })},
			{"session_id too long", mod(func(e *store.Event) { e.SessionID = strings.Repeat("a", 129) })},
			{"bad actor", mod(func(e *store.Event) { e.Actor = "robot" })},
			{"bad kind", mod(func(e *store.Event) { e.Kind = "chat" })},
			{"unparseable ts", mod(func(e *store.Event) { e.TS = "yesterday" })},
			{"ts without offset", mod(func(e *store.Event) { e.TS = "2026-12-01T10:00:00" })},
			{"missing source.adapter", mod(func(e *store.Event) { e.Source.Adapter = "" })},
			{"tool_call without name", mod(func(e *store.Event) {
				e.Actor, e.Kind, e.Payload = "assistant", "tool_call", json.RawMessage(`{"tool_call_id":"t"}`)
			})},
			{"tool_result without tool_call_id", mod(func(e *store.Event) {
				e.Actor, e.Kind, e.Name, e.Payload = "tool", "tool_result", "bash", json.RawMessage(`{"is_error":false}`)
			})},
			{"feedback with bad signal", mod(func(e *store.Event) {
				e.Kind, e.Payload = "feedback", json.RawMessage(`{"signal":"meh"}`)
			})},
			{"note with empty content", mod(func(e *store.Event) { e.Kind, e.Content, e.Payload = "note", str(""), nil })},
			{"payload not an object", mod(func(e *store.Event) { e.Payload = json.RawMessage(`[1,2]`) })},
			{"payload invalid JSON", mod(func(e *store.Event) { e.Payload = json.RawMessage(`{"a":`) })},
			{"attrs key not allowed", mod(func(e *store.Event) { e.Attrs = map[string]any{"Bad-Key": 1} })},
			{"attrs nested value", mod(func(e *store.Event) { e.Attrs = map[string]any{"a": map[string]any{"b": 1}} })},
			{"kind redaction", mod(func(e *store.Event) {
				e.Actor, e.Kind, e.Content, e.Payload = "harness", "redaction", nil, json.RawMessage(`{"target":{"event_ids":["x"]}}`)
			})},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				_, err := b.Store.Append(ctx, []store.Event{msg("s1", ts, "fine"), tt.ev})
				if !errors.Is(err, store.ErrInvalidArgument) {
					t.Fatalf("Append error = %v, want ErrInvalidArgument", err)
				}
				var ve *store.ValidationError
				if !errors.As(err, &ve) || ve.Index != 1 {
					t.Errorf("error %v does not name event index 1", err)
				}
			})
		}
		if n := count(t, b, `SELECT count(*) FROM events`); n != 0 {
			t.Errorf("rejected batches wrote %d events, want 0 (all-or-nothing)", n)
		}
	})

	t.Run("store-assigned fields ignored", func(t *testing.T) {
		b := newBackend(t)
		ev := msg("s1", ts, "x")
		ev.EventID, ev.Seq, ev.IngestedAt = "01ARZ3NDEKTSV4RRFFQ69G5FAV", 99, "1999-01-01T00:00:00Z"
		ev.ContentTruncated, ev.BlobSHA256, ev.Redacted, ev.SchemaVersion = true, strings.Repeat("0", 64), true, "9.9"
		res := mustAppend(t, b.Store, ev)
		got := mustGet(t, b.Store, res[0].EventID)
		if got.EventID == ev.EventID || got.Seq != 1 || got.Redacted || got.ContentTruncated || got.BlobSHA256 != "" ||
			got.SchemaVersion != store.SchemaVersion || got.IngestedAt == ev.IngestedAt {
			t.Errorf("store-assigned fields not replaced: %+v", got)
		}
		if !normalizedTS.MatchString(got.IngestedAt) {
			t.Errorf("ingested_at %q not normalized", got.IngestedAt)
		}
	})

	t.Run("unknown payload fields kept", func(t *testing.T) {
		b := newBackend(t)
		ev := msg("s1", ts, "x")
		ev.Payload = json.RawMessage(`{"role":"user","x_custom":{"deep":[1,2]},"big":12345678901234567890}`)
		got := mustGet(t, b.Store, mustAppend(t, b.Store, ev)[0].EventID)
		if !strings.Contains(string(got.Payload), `"x_custom":{"deep":[1,2]}`) || !strings.Contains(string(got.Payload), `12345678901234567890`) {
			t.Errorf("payload = %s, want unknown fields and exact numbers kept", got.Payload)
		}
	})

	t.Run("timestamps normalized", func(t *testing.T) {
		b := newBackend(t)
		for in, want := range map[string]string{
			"2026-12-01T12:00:00+02:00":      "2026-12-01T10:00:00.000000Z",
			"2026-12-01T10:00:00.123456789Z": "2026-12-01T10:00:00.123456Z",
		} {
			got := mustGet(t, b.Store, mustAppend(t, b.Store, msg("s1", in, "x"))[0].EventID)
			if got.TS != want {
				t.Errorf("ts %q stored as %q, want %q", in, got.TS, want)
			}
		}
	})

	t.Run("secrets scrubbed before write", func(t *testing.T) {
		b := newBackend(t)
		ev := msg("s1", ts, "my key is AKIAIOSFODNN7EXAMPLE")
		ev.Payload = json.RawMessage(`{"role":"user","headers":{"auth":"Bearer abcdef0123456789xyz"}}`)
		ev.Attrs = map[string]any{"sijill.note": "password=hunter22"}
		got := mustGet(t, b.Store, mustAppend(t, b.Store, ev)[0].EventID)
		all := *got.Content + string(got.Payload) + got.Attrs["sijill.note"].(string)
		for _, secret := range []string{"AKIAIOSFODNN7EXAMPLE", "abcdef0123456789xyz", "hunter22"} {
			if strings.Contains(all, secret) {
				t.Errorf("secret %q stored", secret)
			}
		}
		if n := count(t, b, `SELECT count(*) FROM events_fts WHERE events_fts MATCH 'AKIAIOSFODNN7EXAMPLE'`); n != 0 {
			t.Error("secret indexed by FTS")
		}
	})

	t.Run("keyed secrets scrubbed before write", func(t *testing.T) {
		// A tool call's parsed arguments hold the secret under its key, not as
		// "password=..." text; it must be caught all the same.
		b := newBackend(t)
		ev := msg("s1", ts, "x")
		ev.Payload = json.RawMessage(`{"role":"user","arguments":{"password":"hunter22"}}`)
		ev.Attrs = map[string]any{"api_key": "abcd1234"}
		got := mustGet(t, b.Store, mustAppend(t, b.Store, ev)[0].EventID)
		all := string(got.Payload) + fmt.Sprint(got.Attrs)
		for _, secret := range []string{"hunter22", "abcd1234"} {
			if strings.Contains(all, secret) {
				t.Errorf("secret %q stored", secret)
			}
		}
	})

	t.Run("ingest JSON", func(t *testing.T) {
		b := newBackend(t)
		ok := `[{"session_id":"s1","ts":"` + ts + `","actor":"user","kind":"note","content":"n","source":{"adapter":"x"},
		        "schema_version":"9.9","event_id":"not-a-ulid"}]`
		evs, err := b.Store.ParseEvents([]byte(ok))
		if err != nil {
			t.Fatalf("ParseEvents with store-assigned fields: %v", err)
		}
		mustAppend(t, b.Store, evs...)
		for name, bad := range map[string]string{
			"unknown top-level field": `[{"session_id":"s1","ts":"` + ts + `","actor":"user","kind":"note","content":"n","source":{"adapter":"x"},"extra":1}]`,
			"unknown source field":    `[{"session_id":"s1","ts":"` + ts + `","actor":"user","kind":"note","content":"n","source":{"adapter":"x","y":1}}]`,
			"not an array":            `{"events":[]}`,
		} {
			if _, err := b.Store.ParseEvents([]byte(bad)); !errors.Is(err, store.ErrInvalidArgument) {
				t.Errorf("%s: ParseEvents error = %v, want ErrInvalidArgument", name, err)
			}
		}
	})
}
