package proxy

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MahmoudDolah/sijill/internal/store"
)

// A turn still running when shutdown closes the queue (the grace period ran
// out) must not panic when it queues its recording; the write is dropped
// and counted.
func TestEnqueueAfterClose(t *testing.T) {
	r := newRecorder(nil, 4, slog.New(slog.DiscardHandler), nil)
	if err := r.close(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if p := recover(); p != nil {
			t.Fatalf("enqueue after close panicked: %v", p)
		}
	}()
	r.enqueue(job{events: []pendingEvent{{ev: store.Event{SessionID: "s"}}}})
	if got := r.dropped.Load(); got != 1 {
		t.Errorf("dropped = %d, want 1", got)
	}
	if err := r.flush(context.Background()); err == nil {
		t.Error("flush after close succeeded")
	}
}

// failingStore fails Record while fail is set.
type failingStore struct {
	*store.Store
	fail atomic.Bool
}

func (f *failingStore) Record(ctx context.Context, evs []store.LinkedEvent, chains []store.ChainUpdate) ([]store.AppendResult, error) {
	if f.fail.Load() {
		return nil, errors.New("disk full")
	}
	return f.Store.Record(ctx, evs, chains)
}

// A turn whose write fails is stored neither in part nor in the chain, and
// the next request of the conversation records it (review M5): before, the
// chain was saved anyway and those messages were never recorded.
func TestFailedWriteIsRecordedLater(t *testing.T) {
	e := newEnv(t, defaultOpts())
	fs := &failingStore{Store: e.st}
	e.front.Close()
	_ = e.srv.Close(context.Background())
	opts := defaultOpts()
	opts.Upstream, opts.Logger = e.up.srv.URL+"/v1", slog.New(slog.DiscardHandler)
	srv, err := New(context.Background(), fs, e.tl, opts)
	if err != nil {
		t.Fatal(err)
	}
	e.srv, e.front = srv, httptest.NewServer(srv.Handler())

	e.up.push(answer(t, "prc_v2."), answer(t, "prc_usd."), answer(t, "Yes."))
	e.chat(req(sys, user1))
	fs.fail.Store(true)
	e.chat(req(sys, user1, ansA, user2))
	if failed := srv.Stats().FailedWrites; failed != 1 {
		t.Errorf("failed writes = %d, want 1 (one per turn)", failed)
	}
	if got := kinds(e.events()); got != "harness/session_start system/message user/message assistant/message" {
		t.Fatalf("after the failed turn: %s, want only turn 1", got)
	}
	fs.fail.Store(false)
	e.chat(req(sys, user1, ansA, user2, ansB, `{"role":"user","content":"Sure?"}`))
	evs := e.events()
	want := "harness/session_start system/message user/message assistant/message " +
		"user/message assistant/message user/message assistant/message"
	if got := kinds(evs); got != want {
		t.Fatalf("events: %s\nwant:   %s", got, want)
	}
	for _, r := range evs {
		if r.session != evs[0].session {
			t.Errorf("event in session %s, want %s", r.session, evs[0].session)
		}
	}
}

// Two overlapping requests of one conversation (a client retry while the
// first is still running) record its new messages once, and each response
// is chained after the request it answers, so the next turn continues the
// session without a divergence (review M3). Before, the later response was
// chained after the earlier one, and the next turn replayed history.
func TestOverlappingRequests(t *testing.T) {
	e := newEnv(t, defaultOpts())
	e.up.push(answer(t, "prc_v2."))
	e.chat(req(sys, user1))

	var arrived sync.WaitGroup
	arrived.Add(2)
	slow := func() (int, string) {
		arrived.Done()
		arrived.Wait() // both requests are in flight before either is answered
		return answer(t, "prc_usd.")()
	}
	e.up.push(slow, slow)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() { // not e.chat, which keeps the response headers in e
			defer wg.Done()
			resp, err := http.Post(e.front.URL+"/v1/chat/completions", "application/json",
				strings.NewReader(req(sys, user1, ansA, user2)))
			if err != nil {
				t.Error(err)
				return
			}
			_ = resp.Body.Close()
		}()
	}
	wg.Wait()

	e.up.push(answer(t, "Yes."))
	e.chat(req(sys, user1, ansA, user2, ansB, `{"role":"user","content":"Sure?"}`))
	evs := e.events()
	want := "harness/session_start system/message user/message assistant/message " +
		"user/message assistant/message assistant/message user/message assistant/message"
	if got := kinds(evs); got != want {
		t.Fatalf("events: %s\nwant:   %s", got, want)
	}
	for _, r := range evs {
		if r.session != evs[0].session {
			t.Errorf("event in session %s, want %s", r.session, evs[0].session)
		}
	}
}

// blockingStore holds every Record call until the gate is closed.
type blockingStore struct {
	*store.Store
	entered chan struct{} // receives once per Record call
	gate    chan struct{}
}

func (b *blockingStore) Record(ctx context.Context, evs []store.LinkedEvent, chains []store.ChainUpdate) ([]store.AppendResult, error) {
	b.entered <- struct{}{}
	<-b.gate
	return b.Store.Record(ctx, evs, chains)
}

// fullQueue restarts e's proxy with a recording queue of one that is full
// until the returned function is called, which empties it. Turns that end
// in between are dropped.
func fullQueue(t *testing.T, e *env) (drain func()) {
	t.Helper()
	bs := &blockingStore{Store: e.st, entered: make(chan struct{}, 64), gate: make(chan struct{})}
	e.front.Close()
	_ = e.srv.Close(context.Background())
	opts := defaultOpts()
	opts.QueueSize = 1
	opts.Upstream, opts.Logger = e.up.srv.URL+"/v1", slog.New(slog.DiscardHandler)
	srv, err := New(context.Background(), bs, e.tl, opts)
	if err != nil {
		t.Fatal(err)
	}
	e.srv, e.front = srv, httptest.NewServer(srv.Handler())
	open := sync.OnceFunc(func() { close(bs.gate) })
	t.Cleanup(open) // before e.stop, which waits for the queue

	filler := job{events: []pendingEvent{sessionStartEvent("filler", time.Now())}}
	srv.rec.enqueue(filler)
	<-bs.entered // the writer holds the first; the second fills the queue
	srv.rec.enqueue(filler)
	return func() {
		open()
		if err := srv.Flush(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

// send posts a chat request without waiting for its recording.
func send(t *testing.T, e *env, body string, headers ...string) {
	r, _ := http.NewRequest(http.MethodPost, e.front.URL+"/v1/chat/completions", strings.NewReader(body))
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Error(err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status %d", resp.StatusCode)
	}
}

// waitDropped waits until n turns were dropped: a turn ends after its
// client has the response.
func waitDropped(t *testing.T, e *env, n int64) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); e.srv.Stats().DroppedWrites < n; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("dropped writes = %d, want %d", e.srv.Stats().DroppedWrites, n)
		}
	}
}

// conversation returns the recorded events without fullQueue's fillers,
// and fails unless they are all in one session.
func conversation(t *testing.T, e *env) []row {
	t.Helper()
	var out []row
	for _, r := range e.events() {
		if r.session == "filler" {
			continue
		}
		out = append(out, r)
		if r.session != out[0].session {
			t.Errorf("event in session %s, want %s", r.session, out[0].session)
		}
	}
	return out
}

const user3 = `{"role":"user","content":"Sure?"}`

// Turns dropped because the queue is full are recorded with the
// conversation's next request that finds room, also when several in a row
// are dropped.
func TestDroppedTurnIsRecordedLater(t *testing.T) {
	e := newEnv(t, defaultOpts())
	e.up.push(answer(t, "prc_v2."), answer(t, "prc_usd."), answer(t, "Yes."), answer(t, "Bye."))
	e.chat(req(sys, user1))

	drain := fullQueue(t, e)
	send(t, e, req(sys, user1, ansA, user2))
	waitDropped(t, e, 1)
	send(t, e, req(sys, user1, ansA, user2, ansB, user3))
	waitDropped(t, e, 2)
	drain()

	e.chat(req(sys, user1, ansA, user2, ansB, user3, `{"role":"assistant","content":"Yes."}`, `{"role":"user","content":"Thanks."}`))
	want := "harness/session_start system/message user/message assistant/message " +
		"user/message assistant/message user/message assistant/message user/message assistant/message"
	if got := kinds(conversation(t, e)); got != want {
		t.Fatalf("events: %s\nwant:   %s", got, want)
	}
}

// If the dropped turn was the first of a session named by the client, the
// next request starts the session.
func TestDroppedFirstTurn(t *testing.T) {
	e := newEnv(t, defaultOpts())
	e.up.push(answer(t, "prc_v2."), answer(t, "prc_usd."))
	drain := fullQueue(t, e)
	send(t, e, req(sys, user1), SessionHeader, "mine")
	waitDropped(t, e, 1)
	drain()

	e.chat(req(sys, user1, ansA, user2), SessionHeader, "mine")
	want := "harness/session_start system/message user/message assistant/message user/message assistant/message"
	if got := kinds(conversation(t, e)); got != want {
		t.Fatalf("events: %s\nwant:   %s", got, want)
	}
}

// A turn that is still running when an earlier turn of its session is
// dropped matched messages that were never recorded. Its own recording
// must not claim them again, or no later request would record them.
func TestDropDuringOverlappingTurn(t *testing.T) {
	e := newEnv(t, defaultOpts())
	e.up.push(answer(t, "prc_v2."))
	e.chat(req(sys, user1))
	drain := fullQueue(t, e)

	arrived := make(chan struct{})
	held := func(release chan struct{}) func() (int, string) {
		return func() (int, string) {
			arrived <- struct{}{}
			<-release
			return answer(t, "prc_usd.")()
		}
	}
	first, retry := make(chan struct{}), make(chan struct{})
	e.up.push(held(first), held(retry))
	var wg sync.WaitGroup
	for range 2 { // in order: the retry finds the first request's message claimed
		wg.Add(1)
		go func() {
			defer wg.Done()
			send(t, e, req(sys, user1, ansA, user2))
		}()
		<-arrived
	}
	close(first)
	waitDropped(t, e, 1)
	drain()
	close(retry)
	wg.Wait()

	e.up.push(answer(t, "Yes."))
	e.chat(req(sys, user1, ansA, user2, ansB, user3))
	evs := conversation(t, e)
	// The retry's own answer is logged, then again with the question it needs.
	want := "harness/session_start system/message user/message assistant/message " +
		"assistant/message user/message assistant/message user/message assistant/message"
	if got := kinds(evs); got != want {
		t.Fatalf("events: %s\nwant:   %s", got, want)
	}
	if evs[5].content != "And the old one?" {
		t.Errorf("recorded %q, want the dropped question", evs[5].content)
	}
}

// If the lost turn was one where the client had rewritten its history, the
// request that records it later still writes the compaction marker, with
// the counts the lost turn would have had, and flags the replayed messages.
func TestDroppedDivergentTurn(t *testing.T) {
	const (
		edited = `{"role":"user","content":"Edited question"}`
		sys2   = `{"role":"system","content":"You are verbose."}`
		ansC   = `{"role":"assistant","content":"Other."}`
		thanks = `{"role":"user","content":"Thanks."}`
	)
	for _, tc := range []struct {
		name    string
		dropped []string // requests lost in a row
		next    string
		marker  string
		tail    string
	}{
		{"edited", []string{req(sys, user1, ansA, edited)}, req(sys, user1, ansA, edited, ansC, user3),
			`{"dropped_count":2,"kept_prefix_len":3}`, "user/message assistant/message user/message"},
		{"regenerated", []string{req(sys, user1, ansA, user2)}, req(sys, user1, ansA, user2, ansC, user3),
			`{"dropped_count":1,"kept_prefix_len":4}`, "assistant/message user/message"},
		{"two in a row", []string{req(sys, user1, ansA, edited), req(sys, user1, ansA, edited, ansC, user3)},
			req(sys, user1, ansA, edited, ansC, user3, ansC, thanks),
			`{"dropped_count":2,"kept_prefix_len":3}`,
			"user/message assistant/message user/message assistant/message user/message"},
		{"from the start", []string{req(sys2, user1)}, req(sys2, user1, ansC, user3),
			`{"dropped_count":5,"kept_prefix_len":0}`, "system/message user/message assistant/message user/message"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, defaultOpts())
			e.up.push(answer(t, "prc_v2."), answer(t, "prc_usd."))
			e.chat(req(sys, user1), SessionHeader, "mine")
			e.chat(req(sys, user1, ansA, user2), SessionHeader, "mine")
			before := len(e.events())

			drain := fullQueue(t, e)
			for i, body := range tc.dropped {
				e.up.push(answer(t, "Other."))
				send(t, e, body, SessionHeader, "mine")
				waitDropped(t, e, int64(i+1))
			}
			drain()
			e.up.push(answer(t, "Yes."), answer(t, "Bye."))
			e.chat(tc.next, SessionHeader, "mine")

			tail := conversation(t, e)[before:]
			if got, want := kinds(tail), "harness/compaction_marker "+tc.tail+" assistant/message"; got != want {
				t.Fatalf("events: %s\nwant:   %s", got, want)
			}
			for _, r := range tail[1 : len(tail)-1] {
				if r.attrs["sijill.replayed"] != true {
					t.Errorf("%q is not flagged as replayed", r.content)
				}
			}
			checkMarker(t, e, tc.marker)

			// The divergence is reported once.
			yes := `{"role":"assistant","content":"Yes."}`
			e.chat(strings.TrimSuffix(tc.next, "]}")+","+yes+","+thanks+"]}", SessionHeader, "mine")
			checkMarker(t, e, tc.marker)
		})
	}
}

// checkMarker fails unless the log holds exactly one compaction marker,
// with this payload.
func checkMarker(t *testing.T, e *env, want string) {
	t.Helper()
	var n int
	var payload string
	if err := openRaw(t, e.path).QueryRow(`SELECT count(*), coalesce(max(payload), '') FROM events
		WHERE kind = 'compaction_marker'`).Scan(&n, &payload); err != nil {
		t.Fatal(err)
	}
	if n != 1 || payload != want {
		t.Errorf("%d markers, last %s; want one, %s", n, payload, want)
	}
}
