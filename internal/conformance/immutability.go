package conformance

import (
	"context"
	"testing"
)

func testImmutability(t *testing.T, b Backend) {
	res := mustAppend(t, b.Store, msg("s1", "2026-12-01T10:00:00Z", "original"))
	id := res[0].EventID
	for _, q := range []string{
		`UPDATE events SET content = 'edited' WHERE event_id = ?`,
		`UPDATE events SET ts = '2020-01-01T00:00:00.000000Z' WHERE event_id = ?`,
		`UPDATE events SET redacted = 1 WHERE event_id = ?`, // redaction must also clear content
		`UPDATE events SET redacted = 1, content = NULL, payload = NULL, attrs = NULL, seq = 7 WHERE event_id = ?`,
		`DELETE FROM events WHERE event_id = ?`,
	} {
		if _, err := b.DB.ExecContext(context.Background(), q, id); err == nil {
			t.Errorf("accepted: %s", q)
		}
	}
	if got := mustGet(t, b.Store, id); got.Content == nil || *got.Content != "original" {
		t.Errorf("event changed: %+v", got)
	}
}
