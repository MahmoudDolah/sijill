package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/MahmoudDolah/sijill/internal/search"
)

func TestSearchSmoke(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t, Options{})
	c1, c2 := "the price column is prc_v2 after migration 0042", "unrelated chatter"
	_, err := s.Append(ctx, []Event{
		{SessionID: "s1", TS: "2026-12-01T10:00:00Z", Actor: "user", Kind: "message", Content: &c1,
			Payload: json.RawMessage(`{"role":"user"}`), Source: Source{Adapter: "t"}},
		{SessionID: "s1", TS: "2026-12-01T10:00:01Z", Actor: "user", Kind: "message", Content: &c2,
			Payload: json.RawMessage(`{"role":"user"}`), Source: Source{Adapter: "t"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.Search(ctx, SearchRequest{Query: "migrat* NOT", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if res.QueryUsed != `migrat*` || !res.Rewritten {
		t.Errorf("query_used = %q, rewritten %v, want the dangling NOT dropped", res.QueryUsed, res.Rewritten)
	}
	res, err = s.Search(ctx, SearchRequest{Query: "prc_v2", Limit: 10})
	if err != nil || len(res.Hits) != 1 || res.Total != 1 {
		t.Fatalf("hits %+v total %d err %v", res.Hits, res.Total, err)
	}
	if h := res.Hits[0]; h.Snippet != "the price column is «prc_v2» after migration 0042" || h.Score <= 0 {
		t.Errorf("hit = %+v", h)
	}
	_, err = s.Search(ctx, SearchRequest{Query: "x", Filters: search.Filters{SessionID: "nope"}, Limit: 10})
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown session: %v", err)
	}
	_, err = s.Search(ctx, SearchRequest{Query: "x", Filters: search.Filters{Since: "yesterday"}, Limit: 10})
	if !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("bad since: %v", err)
	}
}
