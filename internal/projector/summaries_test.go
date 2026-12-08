package projector

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MahmoudDolah/sijill/internal/llm"
	"github.com/MahmoudDolah/sijill/internal/store"
)

// fakeModel answers summary requests and records what it was asked.
type fakeModel struct {
	mu      sync.Mutex
	calls   int
	prompts []string
	reply   func(prompt string) (string, error) // nil: a summary naming the first user line
}

func (m *fakeModel) Chat(_ context.Context, r llm.Request) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	prompt := r.Messages[len(r.Messages)-1].Content
	m.prompts = append(m.prompts, prompt)
	if m.reply != nil {
		return m.reply(prompt)
	}
	first := ""
	for _, l := range strings.Split(prompt, "\n") {
		if s, ok := strings.CutPrefix(l, "[user] "); ok {
			first = s
			break
		}
	}
	return fmt.Sprintf("<think>\n</think>\n```json\n{\"title\": \"About %s\", \"summary\": \"The user said %s.\", \"topics\": [\"t1\", \"\"]}\n```", first, first), nil
}

// clock is a settable time source.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newSummarizer(f *fixture, m Chatter, c *clock, model string) *Summarizer {
	return NewSummarizer(f.st, m, SummaryOptions{Model: model, Now: c.now})
}

func (f *fixture) summarize(s *Summarizer, rebuild bool) SummaryResult {
	f.t.Helper()
	res, err := s.Run(context.Background(), rebuild)
	if err != nil {
		f.t.Fatal(err)
	}
	return res
}

func TestSummariesIdleCacheAndRebuild(t *testing.T) {
	f := newFixture(t)
	f.append(
		ev("old", 0, "user", "message", "plan a trip to Lisbon"),
		ev("old", 1, "assistant", "message", "Here is a plan."),
		ev("fresh", 50, "user", "message", "what is 2+2"),
	)
	internalOnly := ev("tools", 2, "assistant", "message", "internal traffic")
	internalOnly.Internal = true
	f.append(internalOnly)

	c := &clock{time.Date(2026, 12, 1, 10, 15, 0, 0, time.UTC)} // nothing has been idle for 15 minutes yet
	m := &fakeModel{}
	s := newSummarizer(f, m, c, "m1")

	res := f.summarize(s, false)
	if !res.Rebuilt || res.ModelCalls != 0 || res.Summarized != 0 {
		t.Fatalf("first run (version 1 → %s): %+v", s.Version(), res)
	}
	if got := f.one(`SELECT version, status, watermark FROM projection_state WHERE projection = 'l1_session_summaries'`); got != `["1/p1/m1","active",4]` {
		t.Fatalf("state %s", got)
	}

	c.t = c.t.Add(30 * time.Second) // "old" (last event 10:00:01) is idle now; "fresh" (10:00:50) not
	res = f.summarize(s, false)
	if res.ModelCalls != 1 || res.Summarized != 1 || res.Rebuilt {
		t.Fatalf("idle run: %+v", res)
	}
	if got := f.one(`SELECT title, summary, summary_stale, title_stale FROM v_sessions WHERE session_id = 'old'`); got != `["About plan a trip to Lisbon","The user said plan a trip to Lisbon.",0,0]` {
		t.Fatalf("v_sessions: %s", got)
	}
	if got := f.one(`SELECT topics FROM l1_session_summaries WHERE session_id = 'old'`); got != `["[\"t1\"]"]` {
		t.Fatalf("topics: %s", got)
	}
	if got := f.one(`SELECT summary, summary_stale FROM v_sessions WHERE session_id = 'fresh'`); got != `[null,null]` {
		t.Fatalf("fresh session summarized early: %s", got)
	}
	if got := f.one(`SELECT count(*) FROM provenance WHERE projection = 'l1_session_summaries' AND derived_key = 'old'`); got != `[2]` {
		t.Fatalf("provenance: %s", got)
	}
	if got := f.one(`SELECT count(*) FROM llm_cache_sources`); got != `[2]` {
		t.Fatalf("llm_cache_sources: %s", got)
	}

	// Nothing due: no calls.
	if res = f.summarize(s, false); res.ModelCalls != 0 || res.Summarized != 0 {
		t.Fatalf("idle again: %+v", res)
	}

	// A forced rebuild with the same model and prompt calls the model zero times.
	res = f.summarize(s, true)
	if !res.Rebuilt || res.ModelCalls != 0 || res.Summarized != 1 || res.Generation != 2 {
		t.Fatalf("rebuild: %+v", res)
	}
	if got := f.one(`SELECT DISTINCT generation FROM l1_session_summaries`); got != `[2]` {
		t.Fatalf("old generation kept: %s", got)
	}
	if got := f.one(`SELECT title FROM v_sessions WHERE session_id = 'old'`); got != `["About plan a trip to Lisbon"]` {
		t.Fatalf("after rebuild: %s", got)
	}

	// A new model is a new version: rebuilt, with fresh calls.
	s2 := newSummarizer(f, m, c, "m2")
	res = f.summarize(s2, false)
	if !res.Rebuilt || res.ModelCalls != 1 || m.calls != 2 {
		t.Fatalf("new model: %+v, calls %d", res, m.calls)
	}

	// "fresh" goes idle; and a new event in "old" makes its summary stale until it is redone.
	f.append(ev("old", 59, "user", "message", "also Porto"))
	if got := f.one(`SELECT summary_stale, title_stale FROM v_sessions WHERE session_id = 'old'`); got != `[1,1]` {
		t.Fatalf("stale after new event: %s", got)
	}
	c.t = c.t.Add(time.Hour)
	res = f.summarize(s2, false)
	if res.ModelCalls != 2 || res.Summarized != 2 {
		t.Fatalf("second wave: %+v", res)
	}
	if got := f.one(`SELECT summary_stale FROM v_sessions WHERE session_id = 'old'`); got != `[0]` {
		t.Fatalf("still stale: %s", got)
	}
	if got := f.one(`SELECT watermark FROM projection_state WHERE projection = 'l1_session_summaries'`); got != `[5]` {
		t.Fatalf("watermark: %s", got)
	}
}

func TestSummariesSessionEndAndFailures(t *testing.T) {
	f := newFixture(t)
	f.append(ev("s", 0, "user", "message", "hello"), ev("s", 1, "harness", "session_end", ""))
	c := &clock{time.Date(2026, 12, 1, 10, 0, 2, 0, time.UTC)} // not idle, but ended
	fail := true
	m := &fakeModel{}
	m.reply = func(string) (string, error) {
		if fail {
			return "", errors.New("upstream down")
		}
		return `{"title":"Greeting","summary":"A greeting.","topics":"not a list"}`, nil
	}
	s := newSummarizer(f, m, c, "m")
	res := f.summarize(s, false)
	if res.Failed != 1 || res.Summarized != 0 || res.Watermark != 0 {
		t.Fatalf("failure: %+v", res)
	}
	// Within the retry wait the session is not tried again, and the build is not switched in.
	if res = f.summarize(s, false); res.ModelCalls != 0 || m.calls != 1 {
		t.Fatalf("retried early: %+v", res)
	}
	if got := f.one(`SELECT status FROM projection_state WHERE projection = 'l1_session_summaries'`); got != `["building"]` {
		t.Fatalf("status %s", got)
	}
	fail = false
	c.t = c.t.Add(11 * time.Minute)
	res = f.summarize(s, false)
	if res.Summarized != 1 || res.Watermark != 2 {
		t.Fatalf("retry: %+v", res)
	}
	if got := f.one(`SELECT title, topics FROM l1_session_summaries`); got != `["Greeting",null]` {
		t.Fatalf("row %s", got)
	}

	// An unparseable reply is a failure, not a cached summary.
	m.reply = func(string) (string, error) { return "I cannot do that.", nil }
	if _, err := parseSummary("I cannot do that."); err == nil {
		t.Fatal("parsed a reply with no JSON")
	}
	if _, err := parseSummary(`{"title":"x","summary":"  "}`); err == nil {
		t.Fatal("parsed a reply with no summary")
	}
}

func TestSummariesRedaction(t *testing.T) {
	f := newFixture(t)
	ids := f.append(
		ev("s", 0, "user", "message", "my secret plan is Lisbon"),
		ev("s", 1, "user", "message", "and a public plan"),
	)
	c := &clock{time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)}
	m := &fakeModel{}
	s := newSummarizer(f, m, c, "m")
	f.summarize(s, false)
	if got := f.one(`SELECT title FROM v_sessions`); got != `["About my secret plan is Lisbon"]` {
		t.Fatalf("title %s", got)
	}
	if _, err := f.st.Redact(context.Background(), store.RedactRequest{Target: store.RedactTarget{EventIDs: []string{ids[0]}}, Reason: "test"}); err != nil {
		t.Fatal(err)
	}
	if got := f.one(`SELECT summary, summary_stale FROM v_sessions WHERE session_id = 's'`); got != `[null,1]` {
		t.Fatalf("after redaction: %s", got)
	}
	if got := f.one(`SELECT count(*) FROM llm_cache`); got != `[0]` {
		t.Fatalf("cache kept a redacted source: %s", got)
	}
	res := f.summarize(s, false)
	if res.ModelCalls != 1 || res.Summarized != 1 {
		t.Fatalf("resummarize: %+v", res)
	}
	if strings.Contains(m.prompts[len(m.prompts)-1], "secret") {
		t.Fatal("redacted content reached the model")
	}
	if got := f.one(`SELECT title, summary_stale FROM v_sessions WHERE session_id = 's'`); got != `["About and a public plan",0]` {
		t.Fatalf("recomputed: %s", got)
	}
}

func TestSummaryTranscript(t *testing.T) {
	f := newFixture(t)
	var evs []store.Event
	for i := range 40 { // 40 × ~2000 characters: well over transcriptChars
		evs = append(evs, ev("long", i, "user", "message", fmt.Sprintf("m%02d %s", i, strings.Repeat("word ", 600))))
	}
	evs = append(evs, bash(withPayload(ev("long", 45, "assistant", "tool_call", ""), `{"tool_call_id":"t","arguments":{"command":"ls -la"}}`)))
	f.append(evs...)
	s := newSummarizer(f, &fakeModel{}, &clock{time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)}, "m")
	var tr transcript
	err := s.p.tx(context.Background(), func(ctx context.Context, w *txn) (err error) {
		tr, err = s.transcript(ctx, w.tx, dueSession{sessionID: "long", startedAt: "2026-12-01T10:00:00.000000Z"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.text) > transcriptChars+200 {
		t.Errorf("transcript is %d characters", len(tr.text))
	}
	for _, want := range []string{"Conversation started 2026-12-01", "[user] m00 ", "[user] m39 ", "events left out …]", `[tool call] Bash {"command":"ls -la"}`} {
		if !strings.Contains(tr.text, want) {
			t.Errorf("transcript lacks %q", want)
		}
	}
	if strings.Contains(tr.text, "[user] m20 ") {
		t.Error("the middle was kept")
	}
	if n := strings.Count(tr.text, "\n\n[user]") + strings.Count(tr.text, "\n\n[tool call]"); n != len(tr.sources) {
		t.Errorf("%d lines but %d sources", n, len(tr.sources))
	}
}
