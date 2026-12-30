package proxy

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MahmoudDolah/sijill/internal/store"
)

// pendingEvent is an event plus the tool_call_id whose event becomes its
// parent_id, resolved when it is written (the call may still be queued).
type pendingEvent struct {
	ev               store.Event
	parentToolCallID string
}

// job is one unit of recording work, written in queue order as one
// transaction: a turn's events and its chain updates (§8.1.3).
type job struct {
	events []pendingEvent
	chains []chainWrite
	done   chan struct{} // closed once the job is written; set by flush
}

type chainWrite struct {
	session string
	from    int
	hashes  []string
	// dropped is the number of chain messages the turn's compaction marker
	// reports as dropped. If the write is lost, the marker is too, and the
	// next request has to report them (chains.forgetLocked).
	dropped int
}

// recorder writes through a bounded queue on one goroutine, so recording
// never blocks forwarding (I5, §8.1.3) and writes keep their order.
type recorder struct {
	st      Store
	log     *slog.Logger
	ch      chan job
	dropped atomic.Int64
	failed  atomic.Int64
	done    chan struct{}
	mu      sync.RWMutex // held for reading while sending on ch, for writing to close it
	closed  bool
	// lost is called, on the writer goroutine, when a job could not be
	// written, so the in-memory chains stop claiming its messages and the
	// next request records them. Jobs that enqueue drops are not passed to
	// it: enqueue's caller handles those.
	lost func(chains []chainWrite)
}

func newRecorder(st Store, size int, log *slog.Logger, lost func([]chainWrite)) *recorder {
	r := &recorder{st: st, log: log, ch: make(chan job, size), done: make(chan struct{}), lost: lost}
	go r.run()
	return r
}

// enqueue adds a job without blocking. A full or closed queue drops the
// job, logs it, counts it and returns false; the caller must then take the
// job's messages back out of the chains. enqueue does not call lost for
// that, because chains.commit calls it with the chains' lock held.
func (r *recorder) enqueue(j job) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.closed { // a turn that outlived shutdown's grace period
		r.dropped.Add(1)
		r.log.Error("recording queue closed; dropped a write", "events", len(j.events), "dropped_total", r.dropped.Load())
		return false
	}
	select {
	case r.ch <- j:
		return true
	default:
		r.dropped.Add(1)
		r.log.Error("recording queue full; the turn is recorded again with the next request",
			"events", len(j.events), "dropped_total", r.dropped.Load())
		return false
	}
}

var errRecorderClosed = errors.New("recording queue closed")

// flush waits until every job queued before it is written. Unlike
// enqueue it blocks, so only tests and shutdown use it.
func (r *recorder) flush(ctx context.Context) error {
	done := make(chan struct{})
	r.mu.RLock()
	if r.closed {
		r.mu.RUnlock()
		return errRecorderClosed
	}
	select {
	case r.ch <- job{done: done}:
	case <-ctx.Done():
		r.mu.RUnlock()
		return ctx.Err()
	}
	r.mu.RUnlock()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// close stops accepting jobs and waits for the queue to drain, or for ctx.
func (r *recorder) close(ctx context.Context) error {
	r.mu.Lock()
	if !r.closed {
		r.closed = true
		close(r.ch)
	}
	r.mu.Unlock()
	select {
	case <-r.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *recorder) run() {
	defer close(r.done)
	for j := range r.ch {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		r.write(ctx, j)
		cancel()
		if j.done != nil {
			close(j.done)
		}
	}
}

// write stores one job in one transaction. If it fails, nothing of it is
// stored, and the job's chains are handed to lost.
func (r *recorder) write(ctx context.Context, j job) {
	if len(j.events) == 0 && len(j.chains) == 0 {
		return
	}
	evs := make([]store.LinkedEvent, len(j.events))
	for i, p := range j.events {
		evs[i] = store.LinkedEvent{Event: p.ev, ParentToolCallID: p.parentToolCallID}
	}
	updates := make([]store.ChainUpdate, len(j.chains))
	for i, c := range j.chains {
		updates[i] = store.ChainUpdate{SessionID: c.session, From: c.from, Hashes: c.hashes}
	}
	if _, err := r.st.Record(ctx, evs, updates); err != nil {
		r.failed.Add(1)
		session := ""
		if len(j.events) > 0 {
			session = j.events[0].ev.SessionID
		}
		// Never log content: only what identifies the write.
		r.log.Error("recording failed; the turn is recorded again with the next request", "session", session,
			"events", len(j.events), "err", err)
		if r.lost != nil {
			r.lost(j.chains)
		}
	}
}
