package search

import (
	"strings"
)

// Filters narrow a search. Timestamps must already be normalized (SPEC §3.3).
type Filters struct {
	SessionID       string
	Actors          []string
	Kinds           []string
	Since           string // inclusive
	Until           string // exclusive
	IncludeInternal bool
}

// Ranking describes the ranking for memory_describe's help text.
const Ranking = "Ranking: bm25 with content weighted 1.0 and tool name 2.0; ties go to the newer event."

// SnippetTokens is the snippet length in tokens (SPEC §6.3: about 32).
const SnippetTokens = 32

// where builds the shared WHERE clause. match is the FTS5 query.
func where(match string, f Filters) (string, []any) {
	var b strings.Builder
	args := []any{match}
	b.WriteString(" WHERE events_fts MATCH ? AND e.redacted = 0")
	if !f.IncludeInternal {
		b.WriteString(" AND e.internal = 0")
	}
	if f.SessionID != "" {
		b.WriteString(" AND e.session_id = ?")
		args = append(args, f.SessionID)
	}
	in := func(col string, vals []string) {
		if len(vals) == 0 {
			return
		}
		b.WriteString(" AND " + col + " IN (?" + strings.Repeat(",?", len(vals)-1) + ")")
		for _, v := range vals {
			args = append(args, v)
		}
	}
	in("e.actor", f.Actors)
	in("e.kind", f.Kinds)
	if f.Since != "" {
		b.WriteString(" AND e.ts >= ?")
		args = append(args, f.Since)
	}
	if f.Until != "" {
		b.WriteString(" AND e.ts < ?")
		args = append(args, f.Until)
	}
	return b.String(), args
}

const from = ` FROM events_fts JOIN events e ON e.id = events_fts.rowid`

// HitsSQL returns the ranked, paged hit query. Columns: event_id,
// session_id, seq, ts, actor, kind, name, snippet, score, session title,
// title stale. Session titles come from v_sessions, which joins the active
// summary generation.
func HitsSQL(match string, f Filters, limit, offset int) (string, []any) {
	w, args := where(match, f)
	q := `SELECT e.event_id, e.session_id, e.seq, e.ts, e.actor, e.kind, e.name,
	        snippet(events_fts, -1, '«', '»', '…', 32),
	        -bm25(events_fts, 1.0, 2.0) AS score,
	        vs.title, vs.summary_stale` + from + `
	      LEFT JOIN v_sessions vs ON vs.session_id = e.session_id` + w + `
	      ORDER BY score DESC, e.ts DESC, e.id DESC
	      LIMIT ? OFFSET ?`
	return q, append(args, limit, offset)
}

// CountSQL returns the query counting all matches, for total_estimate.
func CountSQL(match string, f Filters) (string, []any) {
	w, args := where(match, f)
	return `SELECT count(*)` + from + w, args
}
