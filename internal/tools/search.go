package tools

import (
	"context"

	"github.com/MahmoudDolah/sijill/internal/search"
	"github.com/MahmoudDolah/sijill/internal/store"
)

// SearchInput is memory_search's input.
type SearchInput struct {
	Query           string   `json:"query"`
	SessionID       string   `json:"session_id,omitempty"`
	Actor           []string `json:"actor,omitempty"`
	Kind            []string `json:"kind,omitempty"`
	Since           string   `json:"since,omitempty"`
	Until           string   `json:"until,omitempty"`
	IncludeInternal bool     `json:"include_internal,omitempty"`
	Limit           int      `json:"limit,omitempty"`
	Offset          int      `json:"offset,omitempty"`
}

// SearchOutput is memory_search's output.
type SearchOutput struct {
	Hits          []store.Hit `json:"hits"`
	TotalEstimate *int        `json:"total_estimate"`
	NextOffset    *int        `json:"next_offset"`
	QueryUsed     string      `json:"query_used"`
	Hint          *string     `json:"hint"`
}

const emptyHint = `No matches. Try broader or fewer words, alternatives with OR (deploy OR release), ` +
	`or a prefix (migrat*).`

// rewrittenHint tells the model its query did not run as written (§6.3).
const rewrittenHint = `Your query was changed to parse; query_used is what ran. AND, OR and NOT each need ` +
	`a term or (group) on both sides: write a NOT b, not a AND NOT b or NOT b alone.`

// Search runs memory_search (SPEC §6.3).
func (t *Tools) Search(ctx context.Context, in SearchInput) (SearchOutput, error) {
	limit := in.Limit
	if limit == 0 {
		limit = 10
	}
	res, err := t.store.Search(ctx, store.SearchRequest{
		Query: in.Query,
		Filters: search.Filters{
			SessionID: in.SessionID, Actors: in.Actor, Kinds: in.Kind,
			Since: in.Since, Until: in.Until, IncludeInternal: in.IncludeInternal,
		},
		Limit: limit, Offset: in.Offset,
	})
	if err != nil {
		return SearchOutput{}, err
	}
	out := SearchOutput{Hits: res.Hits, TotalEstimate: &res.Total, QueryUsed: res.QueryUsed}
	if next := in.Offset + len(res.Hits); len(res.Hits) > 0 && next < res.Total {
		out.NextOffset = &next
	}
	if len(res.Hits) == 0 {
		h := emptyHint
		if in.Offset > 0 && res.Total > 0 {
			h = "No more matches past this offset."
		}
		out.Hint = &h
	}
	if res.Rewritten {
		h := rewrittenHint
		if out.Hint != nil {
			h = *out.Hint + " " + h
		}
		out.Hint = &h
	}
	return out, nil
}
