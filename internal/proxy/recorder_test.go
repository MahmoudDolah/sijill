package proxy

import (
	"context"
	"log/slog"
	"testing"

	"github.com/MahmoudDolah/sijill/internal/store"
)

// A turn still running when shutdown closes the queue (the grace period ran
// out) must not panic when it queues its recording; the write is dropped
// and counted.
func TestEnqueueAfterClose(t *testing.T) {
	r := newRecorder(nil, 4, slog.New(slog.DiscardHandler))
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
