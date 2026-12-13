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
