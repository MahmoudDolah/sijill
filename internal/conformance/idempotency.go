package conformance

import (
	"testing"

	"github.com/MahmoudDolah/sijill/internal/store"
)

func testIdempotency(t *testing.T, b Backend) {
	withRef := func(content, ref string) store.Event {
		e := msg("s1", "2026-12-01T10:00:00Z", content)
		e.Source.Ref = ref
		return e
	}
	first := mustAppend(t, b.Store, withRef("original", "r1"))[0]
	if first.Duplicate {
		t.Fatal("first append marked duplicate")
	}

	again := mustAppend(t, b.Store, withRef("changed", "r1"), withRef("new", "r2"), withRef("new again", "r2"))
	if again[0] != (store.AppendResult{EventID: first.EventID, SessionID: "s1", Seq: first.Seq, Duplicate: true}) {
		t.Errorf("re-append of r1 = %+v, want original ids with duplicate=true", again[0])
	}
	if again[1].Duplicate || again[1].EventID == "" {
		t.Errorf("r2 = %+v, want a new event", again[1])
	}
	if again[2].EventID != again[1].EventID || !again[2].Duplicate {
		t.Errorf("r2 repeated in the batch = %+v, want duplicate of %s", again[2], again[1].EventID)
	}
	if got := mustGet(t, b.Store, first.EventID); *got.Content != "original" {
		t.Errorf("duplicate overwrote content: %q", *got.Content)
	}
	if n := count(t, b, `SELECT count(*) FROM events`); n != 2 {
		t.Errorf("stored %d events, want 2", n)
	}
}
