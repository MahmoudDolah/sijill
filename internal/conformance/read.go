package conformance

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/MahmoudDolah/sijill/internal/store"
	"github.com/MahmoudDolah/sijill/internal/tools"
)

func testRead(t *testing.T, b Backend) {
	c := seedCorpus(t, b)
	read := func(t *testing.T, input string) map[string]any {
		t.Helper()
		return call(t, b, tools.Read, input)
	}
	ids := func(m map[string]any) []string {
		var out []string
		for _, e := range list(m, "events") {
			out = append(out, e["event_id"].(string))
		}
		return out
	}
	wantIDs := func(t *testing.T, m map[string]any, want ...string) {
		t.Helper()
		if got := ids(m); !slices.Equal(got, want) {
			t.Errorf("events %v, want %v", got, want)
		}
	}
	wantMore := func(t *testing.T, m map[string]any, before, after bool) {
		t.Helper()
		if m["has_more_before"] != before || m["has_more_after"] != after {
			t.Errorf("has_more_before %v, has_more_after %v; want %v, %v", m["has_more_before"], m["has_more_after"], before, after)
		}
	}
	const unknown = "01ZZZZZZZZZZZZZZZZZZZZZZZZ"

	t.Run("by ids", func(t *testing.T) {
		m := read(t, fmt.Sprintf(`{"event_ids":[%q,%q,%q,%q]}`, c.result, c.internalResult, unknown, c.result))
		wantIDs(t, m, c.result, c.internalResult) // request order, duplicates dropped, internal included
		if got := m["missing_event_ids"]; jsonString(got) != fmt.Sprintf(`[%q]`, unknown) {
			t.Errorf("missing_event_ids = %v", got)
		}
		if m["session"] != nil {
			t.Errorf("session = %v, want null in event_ids mode", m["session"])
		}
		e := list(m, "events")[0]
		if e["parent_id"] != c.call || e["tool_call_id"] != "t1" || e["name"] != "bash" || e["redacted"] != false {
			t.Errorf("tool result view: %v", e)
		}
		wantCode(t, b, tools.Read, fmt.Sprintf(`{"event_ids":[%q]}`, unknown), tools.CodeNotFound)
	})

	t.Run("window", func(t *testing.T) {
		m := read(t, fmt.Sprintf(`{"session_id":"s1","around_event_id":%q,"before":1,"after":1}`, c.result))
		wantIDs(t, m, c.call, c.result, c.answer) // the internal events between result and answer are skipped
		wantMore(t, m, true, true)
		if s, _ := m["session"].(map[string]any); s == nil || s["session_id"] != "s1" || num(s["event_count"]) != 8 || s["project"] != "sijill" {
			t.Errorf("session = %v", m["session"])
		}

		m = read(t, `{"session_id":"s1","before":1,"after":0}`)
		wantIDs(t, m, c.answer, c.feedback)
		wantMore(t, m, true, false)

		m = read(t, `{"session_id":"s1"}`) // defaults 5 and 5: the last 11 public events
		wantIDs(t, m, c.start, c.question, c.call, c.result, c.answer, c.feedback)
		wantMore(t, m, false, false)

		m = read(t, fmt.Sprintf(`{"session_id":"s1","around_event_id":%q,"before":0,"after":25}`, c.start))
		wantIDs(t, m, c.start, c.question, c.call, c.result, c.answer, c.feedback)
		wantMore(t, m, false, false)

		wantCode(t, b, tools.Read, fmt.Sprintf(`{"session_id":"s1","around_event_id":%q}`, c.deploy), tools.CodeNotFound)
		wantCode(t, b, tools.Read, fmt.Sprintf(`{"session_id":"s1","around_event_id":%q}`, unknown), tools.CodeNotFound)
		wantCode(t, b, tools.Read, `{"session_id":"nope"}`, tools.CodeNotFound)
		wantCode(t, b, tools.Read, `{"session_id":"s1","before":26}`, tools.CodeInvalidArgument)
	})

	t.Run("range", func(t *testing.T) {
		m := read(t, `{"session_id":"s1","from_seq":2,"to_seq":6}`)
		wantIDs(t, m, c.question, c.call, c.result) // seq 5 and 6 are internal
		wantMore(t, m, true, true)
		m = read(t, `{"session_id":"s2","from_seq":1,"to_seq":50}`)
		wantIDs(t, m, c.deploy, c.deployed, c.long)
		wantMore(t, m, false, false)
		wantCode(t, b, tools.Read, `{"session_id":"s1","from_seq":1,"to_seq":51}`, tools.CodeInvalidArgument)
		wantCode(t, b, tools.Read, `{"session_id":"s1","from_seq":5,"to_seq":4}`, tools.CodeInvalidArgument)
		wantCode(t, b, tools.Read, `{"session_id":"s1","from_seq":5}`, tools.CodeInvalidArgument)
	})

	t.Run("modes", func(t *testing.T) {
		for _, in := range []string{
			`{}`,
			fmt.Sprintf(`{"event_ids":[%q],"session_id":"s1"}`, c.result),
			fmt.Sprintf(`{"event_ids":[%q],"before":2}`, c.result),
			`{"session_id":"s1","from_seq":1,"to_seq":2,"before":1}`,
			`{"before":1}`,
			`{"event_ids":[]}`,
			`{"event_ids":["a","b","c","d","e","f","g","h","i","j","k","l","m","n","o","p","q","r","s","t","u"]}`,
		} {
			wantCode(t, b, tools.Read, in, tools.CodeInvalidArgument)
		}
	})

	t.Run("limits", func(t *testing.T) {
		e := list(read(t, fmt.Sprintf(`{"event_ids":[%q]}`, c.long)), "events")[0]
		content := e["content"].(string)
		if utf8.RuneCountInString(content) != 4000 || !strings.HasSuffix(content, "…") || e["content_truncated"] != true || e["has_blob"] != true {
			t.Errorf("default cap: %d runes, truncated %v, has_blob %v", utf8.RuneCountInString(content), e["content_truncated"], e["has_blob"])
		}
		e = list(read(t, fmt.Sprintf(`{"event_ids":[%q],"max_chars_per_event":200}`, c.long)), "events")[0]
		if n := utf8.RuneCountInString(e["content"].(string)); n != 200 {
			t.Errorf("max_chars_per_event 200: %d runes", n)
		}
		// The stored content carries the truncation marker inside the cap; the blob does not.
		stored := list(read(t, fmt.Sprintf(`{"event_ids":[%q],"max_chars_per_event":32768}`, c.long)), "events")[0]
		full := list(read(t, fmt.Sprintf(`{"event_ids":[%q],"max_chars_per_event":32768,"full_content":true}`, c.long)), "events")[0]
		if !strings.Contains(stored["content"].(string), "[truncated]") || strings.Contains(full["content"].(string), "[truncated]") {
			t.Errorf("full_content did not return the blob")
		}
		if full["content_truncated"] != true {
			t.Errorf("blob over the cap should still report content_truncated")
		}
		e = list(read(t, fmt.Sprintf(`{"event_ids":[%q],"full_content":true}`, c.question)), "events")[0]
		if e["content_truncated"] != false || e["has_blob"] != false {
			t.Errorf("short event: %v", e)
		}
		wantCode(t, b, tools.Read, fmt.Sprintf(`{"event_ids":[%q],"max_chars_per_event":100}`, c.long), tools.CodeInvalidArgument)
	})

	t.Run("redacted events are gaps", func(t *testing.T) {
		if _, err := b.Store.Redact(context.Background(), store.RedactRequest{
			Target: store.RedactTarget{EventIDs: []string{c.deployed}}, Reason: "conformance",
		}); err != nil {
			t.Fatal(err)
		}
		m := read(t, `{"session_id":"s2","from_seq":1,"to_seq":3}`)
		wantIDs(t, m, c.deploy, c.deployed, c.long)
		e := list(m, "events")[1]
		if e["content"] != nil || e["redacted"] != true {
			t.Errorf("redacted event: %v", e)
		}
	})
}
