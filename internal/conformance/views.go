package conformance

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/MahmoudDolah/sijill/internal/store"
	"github.com/MahmoudDolah/sijill/internal/tools"
)

// specViews is the view table of SPEC §5, copied here on purpose: the suite
// checks the implementation against the spec, not against itself.
func specViews() [][]string {
	return [][]string{
		{"v_events", "event_id", "session_id", "seq", "ts", "actor", "kind", "name", "content", "content_truncated",
			"parent_id", "tool_call_id", "is_error", "model"},
		{"v_sessions", "session_id", "started_at", "last_event_at", "event_count", "client", "model", "project",
			"title", "summary", "summary_stale", "title_stale"},
		{"v_tool_calls", "call_event_id", "result_event_id", "session_id", "ts", "name", "arguments", "is_error",
			"result_excerpt"},
		{"v_feedback", "event_id", "session_id", "ts", "signal", "score", "target_event_id", "content"},
		{"v_facts", "key", "value", "as_of_event_id", "stale", "source_event_ids"},
		{"v_entities", "entity_type", "value", "event_id", "session_id", "ts"},
	}
}

func testViews(t *testing.T, b Backend) {
	c := seedCorpus(t, b)
	query := func(t *testing.T, sql string, params ...any) [][]any {
		t.Helper()
		in := sqlInput(sql)
		if len(params) > 0 {
			in = sqlInput(sql, `,"params":`+jsonString(params))
		}
		m := call(t, b, tools.Query, in)
		rows := [][]any{}
		for _, r := range m["rows"].([]any) {
			rows = append(rows, r.([]any))
		}
		return rows
	}
	row := func(t *testing.T, sql string, params ...any) string {
		t.Helper()
		rows := query(t, sql, params...)
		if len(rows) != 1 {
			t.Fatalf("%s: %d rows, want 1", sql, len(rows))
		}
		return jsonString(rows[0])
	}

	t.Run("columns", func(t *testing.T) {
		described := map[string][]string{}
		var order []string
		for _, v := range list(call(t, b, tools.Describe, `{"include":["views"]}`), "views") {
			order = append(order, v["name"].(string))
			for _, col := range v["columns"].([]any) {
				described[v["name"].(string)] = append(described[v["name"].(string)], col.(map[string]any)["name"].(string))
			}
		}
		var want []string
		for _, v := range specViews() {
			name, cols := v[0], v[1:]
			want = append(want, name)
			live := call(t, b, tools.Query, sqlInput("SELECT * FROM "+name+" LIMIT 0"))
			if got := jsonString(live["columns"]); got != jsonString(cols) {
				t.Errorf("%s columns %s, want %s", name, got, jsonString(cols))
			}
			if !slices.Equal(described[name], cols) {
				t.Errorf("memory_describe lists %s columns %v, want %v", name, described[name], cols)
			}
		}
		if !slices.Equal(order, want) {
			t.Errorf("memory_describe views %v, want %v", order, want)
		}
	})

	t.Run("v_events", func(t *testing.T) {
		if got := row(t, `SELECT count(*), sum(session_id = 's1') FROM v_events`); got != `[9,6]` {
			t.Errorf("count, s1 count = %s; internal events must be excluded", got)
		}
		got := row(t, `SELECT session_id, seq, ts, actor, kind, name, content, content_truncated, parent_id, tool_call_id, is_error
			FROM v_events WHERE event_id = ?`, c.result)
		want := fmt.Sprintf(`["s1",4,"2026-12-01T10:00:03.000000Z","tool","tool_result","bash","column prc_v2 numeric added by migration 0042",0,%q,"t1",0]`, c.call)
		if got != want {
			t.Errorf("tool result row %s, want %s", got, want)
		}
		if got := row(t, `SELECT content_truncated, length(content) <= 32787 FROM v_events WHERE event_id = ?`, c.long); got != `[1,1]` {
			t.Errorf("long event: %s", got)
		}
	})

	t.Run("v_sessions", func(t *testing.T) {
		got := row(t, `SELECT started_at, last_event_at, event_count, project, title, summary, summary_stale, title_stale FROM v_sessions WHERE session_id = 's1'`)
		if got != `["2026-12-01T10:00:00.000000Z","2026-12-01T10:00:07.000000Z",8,"sijill",null,null,null,null]` {
			t.Errorf("s1 = %s", got)
		}
	})

	t.Run("v_tool_calls", func(t *testing.T) {
		rows := query(t, `SELECT call_event_id, result_event_id, session_id, name, json_extract(arguments, '$.cmd'), is_error, result_excerpt FROM v_tool_calls`)
		want := fmt.Sprintf(`[[%q,%q,"s1","bash","psql -c '\\d items'",0,"column prc_v2 numeric added by migration 0042"]]`, c.call, c.result)
		if got := jsonString(rows); got != want {
			t.Errorf("tool calls %s, want %s (internal calls excluded)", got, want)
		}
	})

	t.Run("v_feedback", func(t *testing.T) {
		got := row(t, `SELECT event_id, signal, score, target_event_id, content FROM v_feedback`)
		if want := fmt.Sprintf(`[%q,"positive",1,%q,"exactly right"]`, c.feedback, c.answer); got != want {
			t.Errorf("feedback %s, want %s", got, want)
		}
	})

	t.Run("v_facts and v_entities read the active generation", func(t *testing.T) {
		exec(t, b, `INSERT INTO l0_facts (generation, key, value, source_event_ids, as_of_event_id, updated_at) VALUES
			(0, 'project.current', 'sijill', json_array(?), ?, 't'), (1, 'project.current', 'next', '[]', ?, 't')`, c.start, c.start, c.start)
		exec(t, b, `INSERT INTO l1_entities VALUES (0, 'tool', 'bash', ?, 's1', 't'), (1, 'tool', 'other', ?, 's1', 't')`, c.call, c.call)
		// As if the projector had processed the whole log; otherwise the session_start is still pending and the fact is stale (§9.5).
		exec(t, b, `UPDATE projection_state SET watermark = (SELECT max(id) FROM events) WHERE projection = 'l0_facts'`)
		if got := row(t, `SELECT key, value, as_of_event_id, stale, source_event_ids FROM v_facts`); got != fmt.Sprintf(`["project.current","sijill",%q,0,"[\"%s\"]"]`, c.start, c.start) {
			t.Errorf("facts %s", got)
		}
		if got := row(t, `SELECT entity_type, value, event_id, session_id FROM v_entities`); got != fmt.Sprintf(`["tool","bash",%q,"s1"]`, c.call) {
			t.Errorf("entities %s", got)
		}
		facts := list(call(t, b, tools.Describe, `{"include":["facts"]}`), "facts")
		if len(facts) != 1 || facts[0]["value"] != "sijill" || facts[0]["stale"] != false {
			t.Errorf("memory_describe facts %v", facts)
		}
	})

	t.Run("v_events content is NULL when redacted", func(t *testing.T) {
		if _, err := b.Store.Redact(context.Background(), store.RedactRequest{
			Target: store.RedactTarget{EventIDs: []string{c.answer}}, Reason: "conformance",
		}); err != nil {
			t.Fatal(err)
		}
		if got := row(t, `SELECT content FROM v_events WHERE event_id = ?`, c.answer); got != `[null]` {
			t.Errorf("redacted content %s", got)
		}
	})

	t.Run("describe", func(t *testing.T) {
		m := call(t, b, tools.Describe, `{}`)
		st := m["store"].(map[string]any)
		// 9 public corpus events plus the redaction event, which is public too.
		if num(st["event_count"]) != 10 || num(st["session_count"]) != 3 || st["schema_version"] != "0.1" ||
			st["first_ts"] != "2026-11-20T09:00:00.000000Z" {
			t.Errorf("store = %v", st) // three sessions: s1, s2 and the admin session holding the redaction event
		}
		sessions := list(m, "recent_sessions")
		if len(sessions) == 0 || sessions[0]["session_id"] != store.AdminSession {
			t.Errorf("recent_sessions = %v", sessions)
		}
		if h, _ := m["help"].(string); !strings.Contains(h, "OR") || !strings.Contains(h, "bm25") {
			t.Errorf("help = %q", h)
		}
		if m["budget"] != nil {
			t.Errorf("budget = %v, want null without an adapter loop", m["budget"])
		}
		only := call(t, b, tools.Describe, `{"include":["help"]}`)
		if _, ok := only["store"]; ok {
			t.Errorf("include [help] returned store")
		}
	})

	// Last: it adds events, which the subtests above would count.
	t.Run("v_tool_calls links calls to results", func(t *testing.T) {
		ev := func(ts, actor, kind, content, payload, parent string) store.Event {
			e := store.Event{SessionID: "tc", TS: ts, Actor: actor, Kind: kind, Name: "bash", Payload: json.RawMessage(payload),
				ParentID: parent, Source: store.Source{Adapter: "conformance"}}
			if content != "" {
				e.Content = str(content)
			}
			return e
		}
		calls := mustAppend(t, b.Store,
			ev("2026-12-05T10:00:00Z", "assistant", "tool_call", "", `{"tool_call_id":"c1","arguments":{}}`, ""),
			ev("2026-12-05T10:00:01Z", "assistant", "tool_call", "", `{"tool_call_id":"c1","arguments":{}}`, ""), // the id reused
			ev("2026-12-05T10:00:02Z", "assistant", "tool_call", "", `{"tool_call_id":"c3","arguments":{}}`, ""),
			ev("2026-12-05T10:00:03Z", "assistant", "tool_call", "", `{"tool_call_id":"c4","arguments":{}}`, ""))
		results := mustAppend(t, b.Store,
			ev("2026-12-05T10:00:04Z", "tool", "tool_result", "second", `{"tool_call_id":"c1","is_error":false}`, calls[1].EventID),
			ev("2026-12-05T10:00:05Z", "tool", "tool_result", "first", `{"tool_call_id":"c1","is_error":false}`, calls[0].EventID),
			ev("2026-12-05T10:00:06Z", "tool", "tool_result", "unlinked", `{"tool_call_id":"c3","is_error":true}`, ""))
		got := jsonString(query(t, `SELECT call_event_id, result_event_id, is_error, result_excerpt FROM v_tool_calls
			WHERE session_id = 'tc' ORDER BY ts`))
		want := jsonString([][]any{
			{calls[0].EventID, results[1].EventID, 0, "first"}, // by parent_id, not the other result with the same tool_call_id
			{calls[1].EventID, results[0].EventID, 0, "second"},
			{calls[2].EventID, results[2].EventID, 1, "unlinked"}, // by tool_call_id when the result has no parent_id
			{calls[3].EventID, nil, nil, nil},                     // no result
		})
		if got != want {
			t.Errorf("tool calls\n got %s\nwant %s", got, want)
		}
	})
}
