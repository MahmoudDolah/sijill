package conformance

import (
	"strings"
	"testing"
	"time"

	"github.com/MahmoudDolah/sijill/internal/tools"
)

// testErrors checks that each SPEC §6.6 code is produced in its documented
// situation.
func testErrors(t *testing.T, newBackend func(t *testing.T) Backend) {
	b := newBackend(t)
	c := seedCorpus(t, b)

	t.Run("invalid_argument", func(t *testing.T) {
		for _, c := range []struct{ tool, input string }{
			{tools.Search, `{}`},
			{tools.Search, `{"query":""}`},
			{tools.Search, `{"query":"x","limit":51}`},
			{tools.Search, `{"query":"x","bogus":1}`},
			{tools.Search, `{"query":"x","since":"last week"}`},
			{tools.Search, `{"query":"x","actor":["robot"]}`},
			{tools.Read, `{}`},
			{tools.Query, `{"sql":"SELECT 1","params":[{"a":1}]}`},
			{tools.Describe, `{"include":["everything"]}`},
			{tools.Describe, `not json`},
			{"memory_write", `{}`},
		} {
			wantCode(t, b, c.tool, c.input, tools.CodeInvalidArgument)
		}
	})

	t.Run("syntax_error", func(t *testing.T) {
		wantCode(t, b, tools.Query, sqlInput(`SELECT FROM WHERE`), tools.CodeSyntaxError)
		wantCode(t, b, tools.Query, sqlInput(`SELECT nope FROM v_events`), tools.CodeSyntaxError)
		wantCode(t, b, tools.Query, sqlInput(`SELECT ?`), tools.CodeSyntaxError)
	})

	t.Run("not_found", func(t *testing.T) {
		wantCode(t, b, tools.Read, `{"event_ids":["01ZZZZZZZZZZZZZZZZZZZZZZZZ"]}`, tools.CodeNotFound)
		wantCode(t, b, tools.Read, `{"session_id":"nope"}`, tools.CodeNotFound)
		wantCode(t, b, tools.Search, `{"query":"x","session_id":"nope"}`, tools.CodeNotFound)
	})

	t.Run("forbidden", func(t *testing.T) {
		wantCode(t, b, tools.Query, sqlInput(`SELECT * FROM events`), tools.CodeForbidden)
	})

	t.Run("timeout", func(t *testing.T) {
		wantCode(t, b, tools.Query, sqlInput(`WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c WHERE x < 1000000000000)
			SELECT count(*) FROM c`), tools.CodeTimeout)
	})

	t.Run("budget_exhausted", func(t *testing.T) {
		budget := tools.NewTurnBudget(tools.Limits{Calls: 2, ResultTokens: 12000, Wall: 10 * time.Second})
		m := rawCall(t, b, tools.Describe, `{"include":["help"]}`, budget)
		if r, _ := m["budget"].(map[string]any); r == nil || num(r["calls_remaining"]) != 1 {
			t.Errorf("budget after one call = %v", m["budget"])
		}
		rawCall(t, b, tools.Search, `{"query":"prc_v2"}`, budget)
		m = rawCall(t, b, tools.Search, `{"query":"prc_v2"}`, budget)
		e, _ := m["error"].(map[string]any)
		if e == nil || e["code"] != tools.CodeBudgetExhausted || !strings.Contains(e["hint"].(string), "Answer with what you have") {
			t.Errorf("third call = %v, want budget_exhausted", m)
		}

		tokens := tools.NewTurnBudget(tools.Limits{Calls: 8, ResultTokens: 10, Wall: 10 * time.Second})
		rawCall(t, b, tools.Describe, `{}`, tokens)
		m = rawCall(t, b, tools.Describe, `{"include":["help"]}`, tokens)
		if e, _ := m["error"].(map[string]any); e == nil || e["code"] != tools.CodeBudgetExhausted {
			t.Errorf("after the token budget: %v", m)
		}
	})

	t.Run("result over the remaining budget", func(t *testing.T) {
		// One result may not take the turn past its token budget: the long
		// event read whole is about 8,000 tokens, over the 2,000 left.
		budget := tools.NewTurnBudget(tools.Limits{Calls: 8, ResultTokens: 2000, Wall: 10 * time.Second})
		m := rawCall(t, b, tools.Read, `{"event_ids":["`+c.long+`"],"max_chars_per_event":32768}`, budget)
		e, _ := m["error"].(map[string]any)
		if e == nil || e["code"] != tools.CodeInvalidArgument || !strings.Contains(e["message"].(string), "2000") ||
			!strings.Contains(e["hint"].(string), "max_chars_per_event") {
			t.Fatalf("oversized read = %v, want invalid_argument naming the tokens left", m)
		}
		// The refusal counts as a call and charges only its own size, so a
		// smaller read still fits.
		m = rawCall(t, b, tools.Read, `{"event_ids":["`+c.long+`"],"max_chars_per_event":1000}`, budget)
		if m["error"] != nil {
			t.Fatalf("smaller read = %v", m)
		}
		if r := budget.Remaining(); r.CallsRemaining != 6 || r.ResultTokensRemaining <= 0 {
			t.Errorf("budget after both calls = %+v", r)
		}
	})

	t.Run("unavailable", func(t *testing.T) {
		b := newBackend(t)
		if err := b.Close(); err != nil {
			t.Fatal(err)
		}
		wantCode(t, b, tools.Search, `{"query":"x"}`, tools.CodeUnavailable)
		wantCode(t, b, tools.Read, `{"session_id":"s1"}`, tools.CodeUnavailable)
		wantCode(t, b, tools.Query, sqlInput(`SELECT 1`), tools.CodeUnavailable)
		wantCode(t, b, tools.Describe, `{}`, tools.CodeUnavailable)
	})

	// internal has no documented trigger a conformance test can provoke;
	// it is the catch-all for everything else.
}
