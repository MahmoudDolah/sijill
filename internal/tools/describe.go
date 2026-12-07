package tools

import (
	"context"
	"slices"

	"github.com/MahmoudDolah/sijill"
	"github.com/MahmoudDolah/sijill/internal/search"
	"github.com/MahmoudDolah/sijill/internal/store"
)

// DescribeInput is memory_describe's input.
type DescribeInput struct {
	Include []string `json:"include,omitempty"`
}

// DescribeOutput is memory_describe's output. Sections not asked for are
// omitted. omitzero (Go 1.24+) drops a nil slice but keeps an empty one, so
// a requested section with no rows still appears as [].
type DescribeOutput struct {
	Store          *StoreInfo         `json:"store,omitzero"`
	Facts          []store.Fact       `json:"facts,omitzero"`
	RecentSessions []store.SessionRef `json:"recent_sessions,omitzero"`
	Views          []View             `json:"views,omitzero"`
	Help           string             `json:"help,omitzero"`
	Budget         *Remaining         `json:"budget"`
}

// StoreInfo is the store section of memory_describe.
type StoreInfo struct {
	EventCount    int64   `json:"event_count"`
	SessionCount  int64   `json:"session_count"`
	FirstTS       *string `json:"first_ts"`
	LastTS        *string `json:"last_ts"`
	SijillVersion string  `json:"sijill_version"`
	SchemaVersion string  `json:"schema_version"`
}

const searchSyntaxHint = `Use plain words, "exact phrases", a OR b, a NOT b, and a trailing * for prefixes.`

// Help is the search and query help text memory_describe returns.
func Help() string {
	return `Search: words must all match; "exact phrase"; a OR b; a NOT b; AND and (parentheses) group; ` +
		`migrat* matches prefixes. Other punctuation is searched as plain text. ` + search.Ranking +
		` Query: one SELECT (or WITH ... SELECT) over the views listed here, with ? placeholders and params; ` +
		`at most 500 rows (default 100), cells cut at 2,000 characters, 2 s time limit.`
}

// Describe runs memory_describe (SPEC §6.2).
func (t *Tools) Describe(ctx context.Context, in DescribeInput, budget Budget) (DescribeOutput, error) {
	want := func(section string) bool { return len(in.Include) == 0 || slices.Contains(in.Include, section) }
	var out DescribeOutput
	if want("store") {
		st, err := t.store.Stats(ctx)
		if err != nil {
			return DescribeOutput{}, err
		}
		out.Store = &StoreInfo{
			EventCount: st.EventCount, SessionCount: st.SessionCount, FirstTS: st.FirstTS, LastTS: st.LastTS,
			SijillVersion: sijill.Version, SchemaVersion: store.SchemaVersion,
		}
	}
	if want("facts") {
		facts, err := t.store.Facts(ctx, 20)
		if err != nil {
			return DescribeOutput{}, err
		}
		out.Facts = facts
	}
	if want("sessions") {
		sessions, err := t.store.RecentSessions(ctx, 10)
		if err != nil {
			return DescribeOutput{}, err
		}
		out.RecentSessions = sessions
	}
	if want("views") {
		out.Views = Catalog()
	}
	if want("help") {
		out.Help = Help()
	}
	if budget != nil {
		r := budget.Remaining()
		out.Budget = &r
	}
	return out, nil
}
