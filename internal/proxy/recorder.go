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

// job is one unit of recording work, written in queue order.
type job struct {
	events []pendingEvent
	chain  *chainWrite
	done   chan struct{} // closed once the job is written; set by flush
}

type chainWrite struct {
	session string
	from    int
	hashes  []string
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
	callIDs map[string]string // session + "\x00" + tool_call_id -> event id, written by run only
}

func newRecorder(st Store, size int, log *slog.Logger) *recorder {
	r := &recorder{st: st, log: log, ch: make(chan job, size), done: make(chan struct{}), callIDs: map[string]string{}}
	go r.run()
	return r
}

// enqueue adds a job without blocking. A full or closed queue drops the
// job, logs it and counts it.
func (r *recorder) enqueue(j job) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.closed { // a turn that outlived shutdown's grace period
		r.dropped.Add(1)
		r.log.Error("recording queue closed; dropped a write", "events", len(j.events), "dropped_total", r.dropped.Load())
		return
	}
	select {
	case r.ch <- j:
	default:
		r.dropped.Add(1)
		r.log.Error("recording queue full; dropped a write", "events", len(j.events), "dropped_total", r.dropped.Load())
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

func (r *recorder) write(ctx context.Context, j job) {
	for _, p := range j.events {
		ev := p.ev
		if p.parentToolCallID != "" {
			r.resolveParent(ctx, &ev, p.parentToolCallID)
		}
		// One event per Append: a later event's parent may be an earlier one in the same job.
		res, err := r.st.Append(ctx, []store.Event{ev})
		if err != nil {
			r.failed.Add(1)
			// Never log content: only what identifies the event.
			r.log.Error("recording failed", "session", ev.SessionID, "kind", ev.Kind, "err", err)
			continue
		}
		if ev.Kind == "tool_call" {
			if id := toolCallID(ev); id != "" {
				if len(r.callIDs) > 100000 { // bound the cache; FindToolCall covers what it forgets
					clear(r.callIDs)
				}
				r.callIDs[ev.SessionID+"\x00"+id] = res[0].EventID
			}
		}
	}
	if c := j.chain; c != nil {
		if err := r.st.SaveChain(ctx, c.session, c.from, c.hashes); err != nil {
			r.failed.Add(1)
			r.log.Error("saving session chain failed", "session", c.session, "err", err)
		}
	}
}

func (r *recorder) resolveParent(ctx context.Context, ev *store.Event, callID string) {
	id, ok := r.callIDs[ev.SessionID+"\x00"+callID]
	if !ok {
		var err error
		id, err = r.st.FindToolCall(ctx, ev.SessionID, callID)
		if err != nil {
			if !errors.Is(err, store.ErrNotFound) {
				r.log.Warn("looking up tool call failed", "session", ev.SessionID, "err", err)
			}
			return
		}
	}
	ev.ParentID = id
	if ev.Name == "" {
		if call, err := r.st.GetEvent(ctx, id); err == nil {
			ev.Name = call.Name
		}
	}
}
