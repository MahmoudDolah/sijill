package conformance

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"testing"

	"github.com/MahmoudDolah/sijill/internal/store"
)

func testOrdering(t *testing.T, newBackend func(t *testing.T) Backend) {
	t.Run("seq contiguous under concurrent appends", func(t *testing.T) {
		b := newBackend(t)
		const workers, perWorker, sessions = 8, 25, 3
		var wg sync.WaitGroup
		errs := make(chan error, workers)
		for w := range workers {
			wg.Add(1)
			go func() { // each goroutine captures its own w (per-iteration loop variables, Go 1.22+)
				defer wg.Done()
				for i := range perWorker {
					batch := []store.Event{
						msg(fmt.Sprintf("s%d", (w+i)%sessions), "2026-12-01T10:00:00Z", fmt.Sprintf("w%d i%d a", w, i)),
						msg(fmt.Sprintf("s%d", (w+i+1)%sessions), "2026-12-01T10:00:00Z", fmt.Sprintf("w%d i%d b", w, i)),
					}
					if _, err := b.Store.Append(context.Background(), batch); err != nil {
						errs <- err
						return
					}
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatalf("concurrent Append: %v", err)
		}

		total := 0
		for s := range sessions {
			seqs := sessionSeqs(t, b, fmt.Sprintf("s%d", s))
			for i, seq := range seqs {
				if seq != int64(i+1) {
					t.Errorf("session s%d: seq %d at position %d (gap or duplicate)", s, seq, i+1)
				}
			}
			total += len(seqs)
		}
		if total != workers*perWorker*2 {
			t.Errorf("stored %d events, want %d", total, workers*perWorker*2)
		}
		if n := count(t, b, `SELECT event_count FROM sessions WHERE session_id = 's0'`) +
			count(t, b, `SELECT event_count FROM sessions WHERE session_id = 's1'`) +
			count(t, b, `SELECT event_count FROM sessions WHERE session_id = 's2'`); n != total {
			t.Errorf("sessions projection counts %d events, want %d", n, total)
		}
	})

	t.Run("event ids sort in log order", func(t *testing.T) {
		b := newBackend(t)
		for i := range 50 {
			mustAppend(t, b.Store, msg("s1", "2026-12-01T10:00:00Z", fmt.Sprint(i)))
		}
		rows, err := b.DB.QueryContext(context.Background(), `SELECT event_id FROM events ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
		if !sort.StringsAreSorted(ids) {
			t.Error("event_id order differs from log order")
		}
	})

	t.Run("seq within one batch", func(t *testing.T) {
		b := newBackend(t)
		res := mustAppend(t, b.Store,
			msg("a", "2026-12-01T10:00:00Z", "1"), msg("b", "2026-12-01T10:00:00Z", "1"),
			msg("a", "2026-12-01T10:00:00Z", "2"), msg("a", "2026-12-01T10:00:00Z", "3"))
		got := []int64{res[0].Seq, res[1].Seq, res[2].Seq, res[3].Seq}
		if want := []int64{1, 1, 2, 3}; fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("seqs = %v, want %v", got, want)
		}
	})
}

func sessionSeqs(t *testing.T, b Backend, session string) []int64 {
	t.Helper()
	rows, err := b.DB.QueryContext(context.Background(), `SELECT seq FROM events WHERE session_id = ? ORDER BY seq`, session)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var seqs []int64
	for rows.Next() {
		var seq int64
		if err := rows.Scan(&seq); err != nil {
			t.Fatal(err)
		}
		seqs = append(seqs, seq)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return seqs
}
