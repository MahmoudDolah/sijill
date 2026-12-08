package projector

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/MahmoudDolah/sijill/internal/store"
)

type fixture struct {
	t    *testing.T
	st   *store.Store
	db   *sql.DB // read-only, like a memory_query reader
	path string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sijill.db")
	st, err := store.Open(context.Background(), path, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return &fixture{t: t, st: st, db: db, path: path}
}

// ev builds an event; ts is a second offset within a fixed day.
func ev(session string, sec int, actor, kind, content string) store.Event {
	e := store.Event{SessionID: session, TS: fmt.Sprintf("2026-12-01T10:00:%02d.000000Z", sec), Actor: actor, Kind: kind,
		Source: store.Source{Adapter: "test"}}
	if content != "" {
		e.Content = &content
	}
	return e
}

func withPayload(e store.Event, payload string) store.Event {
	e.Payload = json.RawMessage(payload)
	return e
}

func (f *fixture) append(evs ...store.Event) []string {
	f.t.Helper()
	res, err := f.st.Append(context.Background(), evs)
	if err != nil {
		f.t.Fatal(err)
	}
	ids := make([]string, len(res))
	for i, r := range res {
		ids[i] = r.EventID
	}
	return ids
}

func (f *fixture) run(p *Projector, rebuild ...string) []Result {
	f.t.Helper()
	res, err := p.Run(context.Background(), rebuild...)
	if err != nil {
		f.t.Fatal(err)
	}
	return res
}

// rows returns a query's rows as JSON, one string per row.
func (f *fixture) rows(q string, args ...any) []string {
	f.t.Helper()
	r, err := f.db.Query(q, args...)
	if err != nil {
		f.t.Fatal(err)
	}
	defer r.Close()
	cols, _ := r.Columns()
	var out []string
	for r.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := r.Scan(ptrs...); err != nil {
			f.t.Fatal(err)
		}
		b, _ := json.Marshal(vals)
		out = append(out, string(b))
	}
	return out
}

func (f *fixture) one(q string, args ...any) string {
	f.t.Helper()
	r := f.rows(q, args...)
	if len(r) != 1 {
		f.t.Fatalf("%s: %d rows %v", q, len(r), r)
	}
	return r[0]
}

func TestProjectionsFromScratch(t *testing.T) {
	f := newFixture(t)
	f.append(
		withPayload(ev("s1", 0, "harness", "session_start", ""), `{"project":"sijill"}`),
		ev("s1", 1, "user", "message", "<system-reminder>x</system-reminder>"), // cleans to nothing: not the title
		ev("s1", 2, "user", "message", "Why does internal/store/read.go panic with TypeError?"),
		bash(withPayload(ev("s1", 3, "assistant", "tool_call", "Bash git checkout -b fix/read"),
			`{"tool_call_id":"t1","arguments":{"command":"git checkout -b fix/read"}}`)),
		ev("s1", 4, "user", "note", "Always   run make test before pushing."),
	)
	internal := withPayload(ev("s1", 5, "assistant", "tool_call", "memory_search secret-path/x.go"),
		`{"tool_call_id":"m1","arguments":{"query":"secret-path/x.go"}}`)
	internal.Name, internal.Internal = "memory_search", true
	f.append(internal)
	f.append(withPayload(ev("s1", 6, "harness", "session_start", ""), `{"project":"later"}`)) // the latest ts wins

	res := f.run(New(f.st, Options{}))
	for _, r := range res {
		if r.Watermark != 7 || r.Processed != 7 || r.Rebuilt {
			t.Errorf("%+v", r)
		}
	}
	got := f.rows(`SELECT entity_type, value FROM v_entities ORDER BY entity_type, value`)
	for _, w := range []string{`["command","git"]`, `["error","TypeError"]`, `["git_ref","fix/read"]`, `["path","internal/store/read.go"]`, `["tool","Bash"]`} {
		if !contains(got, w) {
			t.Errorf("entities %v lack %s", got, w)
		}
	}
	for _, g := range got {
		if g == `["path","secret-path/x.go"]` || g == `["tool","memory_search"]` {
			t.Errorf("an internal event became an entity: %s", g)
		}
	}
	if got := f.one(`SELECT title, title_stale FROM v_sessions WHERE session_id = 's1'`); got != `["Why does internal/store/read.go panic with TypeError?",0]` {
		t.Errorf("title %s", got)
	}
	facts := f.rows(`SELECT key LIKE 'note:%', value, stale FROM v_facts ORDER BY key`)
	if want := []string{`[1,"Always run make test before pushing.",0]`, `[0,"later",0]`}; fmt.Sprint(facts) != fmt.Sprint(want) {
		t.Errorf("facts %v, want %v", facts, want)
	}
}

func bash(e store.Event) store.Event {
	e.Name = "Bash"
	return e
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func TestIncrementalAndProjectStaleness(t *testing.T) {
	f := newFixture(t)
	p := New(f.st, Options{})
	f.append(withPayload(ev("a", 10, "harness", "session_start", ""), `{"project":"alpha"}`))
	f.run(p)
	if got := f.one(`SELECT value, stale FROM v_facts`); got != `["alpha",0]` {
		t.Fatalf("after first run %s", got)
	}

	// A newer session names another project: stale until the projector runs.
	f.append(withPayload(ev("b", 20, "harness", "session_start", ""), `{"project":"beta"}`))
	if got := f.one(`SELECT value, stale FROM v_facts`); got != `["alpha",1]` {
		t.Errorf("before projection %s", got)
	}
	res := f.run(p)
	if got := f.one(`SELECT value, stale FROM v_facts`); got != `["beta",0]` {
		t.Errorf("after projection %s", got)
	}
	if res[2].Processed != 1 {
		t.Errorf("incremental run processed %d events", res[2].Processed)
	}

	// An imported older session arrives later in the log: it does not win.
	f.append(withPayload(ev("old", 5, "harness", "session_start", ""), `{"project":"ancient"}`))
	f.run(p)
	if got := f.one(`SELECT value, stale FROM v_facts`); got != `["beta",0]` {
		t.Errorf("older session won: %s", got)
	}
}

func TestRedactionRepair(t *testing.T) {
	f := newFixture(t)
	p := New(f.st, Options{})
	ids := f.append(
		withPayload(ev("s", 0, "harness", "session_start", ""), `{"project":"p1"}`),
		ev("s", 1, "user", "message", "first question about prc_v2"),
		ev("s", 2, "user", "message", "second question"),
		ev("s", 3, "user", "note", "remember prc_v2"),
	)
	f.run(p)
	redact := func(id string) {
		if _, err := f.st.Redact(context.Background(), store.RedactRequest{Target: store.RedactTarget{EventIDs: []string{id}}, Reason: "test"}); err != nil {
			t.Fatal(err)
		}
	}
	redact(ids[1])
	redact(ids[3])
	redact(ids[0])

	// Stale placeholders, without the redacted content, until the projector runs.
	if got := f.one(`SELECT title, title_stale FROM v_sessions WHERE session_id = 's'`); got != `[null,1]` {
		t.Errorf("title before repair %s", got)
	}
	if got := f.rows(`SELECT key LIKE 'note:%', value, stale FROM v_facts ORDER BY key`); fmt.Sprint(got) != fmt.Sprint([]string{`[1,"",1]`, `[0,"",1]`}) {
		t.Errorf("facts before repair %v", got)
	}

	f.run(p)
	if got := f.one(`SELECT title, title_stale FROM v_sessions WHERE session_id = 's'`); got != `["second question",0]` {
		t.Errorf("title after repair %s", got)
	}
	if got := f.rows(`SELECT key FROM v_facts`); len(got) != 0 {
		t.Errorf("facts after repair %v", got)
	}
	if got := f.rows(`SELECT * FROM provenance WHERE event_id IN (?, ?, ?)`, ids[0], ids[1], ids[3]); len(got) != 0 {
		t.Errorf("provenance still points at redacted events: %v", got)
	}
}

// seed appends n sessions with a title, a path and a note each.
func seed(f *fixture, n int) {
	for i := range n {
		s := fmt.Sprintf("s%03d", i)
		f.append(
			withPayload(ev(s, i%60, "harness", "session_start", ""), fmt.Sprintf(`{"project":"p%d"}`, i)),
			ev(s, i%60, "user", "message", fmt.Sprintf("question %d about src/file%d.go", i, i)),
			ev(s, i%60, "user", "note", fmt.Sprintf("note %d", i)),
		)
	}
}

func (f *fixture) snapshot() []string {
	var out []string
	for _, q := range []string{
		`SELECT entity_type, value, event_id FROM v_entities ORDER BY 1, 2, 3`,
		`SELECT session_id, title, title_stale FROM v_sessions ORDER BY 1`,
		`SELECT key, value, stale FROM v_facts ORDER BY 1`,
	} {
		out = append(out, f.rows(q)...)
	}
	return out
}

// TestRebuildSwapsAtomically is the M6 "done when": a rebuild with a bumped
// version builds a new generation in many small transactions while readers
// keep reading, and no read sees a partial state.
func TestRebuildSwapsAtomically(t *testing.T) {
	f := newFixture(t)
	seed(f, 120)
	f.run(New(f.st, Options{Batch: 50}))
	before := f.snapshot()
	counts := func() [3]int {
		var c [3]int
		for i, q := range []string{`SELECT count(*) FROM v_entities`, `SELECT count(*) FROM v_sessions WHERE title IS NOT NULL`, `SELECT count(*) FROM v_facts`} {
			if err := f.db.QueryRow(q).Scan(&c[i]); err != nil {
				t.Error(err)
			}
		}
		return c
	}
	full := counts()
	if full[0] == 0 || full[1] != 120 || full[2] != 121 {
		t.Fatalf("seeded counts %v", full)
	}

	var reads, bad atomic.Int64
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if c := counts(); c != full {
					bad.Add(1)
					t.Errorf("a read saw %v, want %v", c, full)
				}
				reads.Add(1)
			}
		}()
	}
	bumped := New(f.st, Options{Batch: 7, Versions: map[string]string{entitiesName: "2", titlesName: "2", factsName: "2"}})
	res := f.run(bumped)
	close(stop)
	wg.Wait()

	for _, r := range res {
		if !r.Rebuilt || r.Version != "2" || r.Generation != 1 {
			t.Errorf("%+v", r)
		}
	}
	if reads.Load() < 10 {
		t.Errorf("only %d reads during the rebuild", reads.Load())
	}
	if got := f.snapshot(); len(got) != len(before) || fmt.Sprint(got) != fmt.Sprint(before) {
		t.Error("rebuilt projections differ from the incremental ones")
	}
	for _, q := range []string{
		`SELECT count(*) FROM l1_entities WHERE generation <> 1`, `SELECT count(*) FROM l0_facts WHERE generation <> 1`,
		`SELECT count(*) FROM l1_session_titles WHERE generation <> 1`, `SELECT count(*) FROM provenance WHERE generation <> 1`,
	} {
		if got := f.one(q); got != "[0]" {
			t.Errorf("%s = %s: old generation not deleted", q, got)
		}
	}
	// Same version again: nothing to rebuild.
	if res := f.run(bumped); res[0].Rebuilt {
		t.Error("rebuilt again without a version change")
	}
	t.Logf("%d reads during the rebuild, %d bad", reads.Load(), bad.Load())
}

// failingWriter fails every transaction after the first n.
type failingWriter struct {
	w    Writer
	left atomic.Int64
}

var errInjected = errors.New("injected failure")

func (fw *failingWriter) WriteTx(ctx context.Context, fn func(ctx context.Context, tx *sql.Tx) error) error {
	if fw.left.Add(-1) < 0 {
		return errInjected
	}
	return fw.w.WriteTx(ctx, fn)
}

func TestInterruptedRebuildResumes(t *testing.T) {
	f := newFixture(t)
	seed(f, 40)
	f.run(New(f.st, Options{Batch: 10}))
	before := f.snapshot()

	fw := &failingWriter{w: f.st}
	fw.left.Store(6) // dies partway through the entities build
	_, err := New(fw, Options{Batch: 10}).Run(context.Background(), entitiesName)
	if !errors.Is(err, errInjected) {
		t.Fatalf("err = %v", err)
	}
	if got := f.one(`SELECT status, building_watermark > 0 FROM projection_state WHERE projection = 'l1_entities'`); got != `["building",1]` {
		t.Fatalf("state after the failure %s", got)
	}
	if got := f.snapshot(); fmt.Sprint(got) != fmt.Sprint(before) {
		t.Error("reads changed while the build was half done")
	}

	res := f.run(New(f.st, Options{Batch: 10})) // resumes: same version, status building
	if !res[0].Rebuilt || res[0].Processed >= 120 {
		t.Errorf("resume %+v: should continue, not start over", res[0])
	}
	if got := f.snapshot(); fmt.Sprint(got) != fmt.Sprint(before) {
		t.Error("resumed build differs")
	}
}

func TestConcurrentProjectors(t *testing.T) {
	f := newFixture(t)
	seed(f, 60)
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := New(f.st, Options{Batch: 5}).Run(context.Background()); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if got := f.one(`SELECT count(*) FROM v_sessions WHERE title IS NOT NULL`); got != "[60]" {
		t.Errorf("titles %s", got)
	}
	if got := f.one(`SELECT count(*) FROM (SELECT session_id, count(*) c FROM l1_session_titles GROUP BY session_id HAVING c > 1)`); got != "[0]" {
		t.Errorf("duplicate titles %s", got)
	}
}
