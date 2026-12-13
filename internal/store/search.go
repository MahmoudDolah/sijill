package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/MahmoudDolah/sijill/internal/search"
)

// SearchRequest is a memory_search call after schema validation. Since and
// Until are RFC 3339 and are normalized here.
type SearchRequest struct {
	Query string
	search.Filters
	Limit  int
	Offset int
}

// Hit is one search result.
type Hit struct {
	EventID           string  `json:"event_id"`
	SessionID         string  `json:"session_id"`
	SessionTitle      *string `json:"session_title"`
	SessionTitleStale *bool   `json:"session_title_stale"`
	Seq               int64   `json:"seq"`
	TS                string  `json:"ts"`
	Actor             string  `json:"actor"`
	Kind              string  `json:"kind"`
	Name              *string `json:"name"`
	Snippet           string  `json:"snippet"`
	Score             float64 `json:"score"`
}

// SearchResult is a page of hits plus the FTS5 query that produced it.
type SearchResult struct {
	Hits      []Hit
	Total     int
	QueryUsed string
	Rewritten bool // the query's operators were repaired, or it ran fully quoted (SPEC §6.3)
}

// ErrSearchSyntax means neither the sanitized query nor its fully quoted
// fallback parsed.
var ErrSearchSyntax = errors.New("search syntax error")

// Search runs a full-text search (SPEC §6.3): sanitize and repair, and if
// FTS5 cannot parse the result, retry once with every token quoted.
func (s *Store) Search(ctx context.Context, req SearchRequest) (SearchResult, error) {
	var err error
	for _, ts := range []*string{&req.Since, &req.Until} {
		if *ts == "" {
			continue
		}
		if *ts, err = normalizeTS(*ts); err != nil {
			return SearchResult{}, fmt.Errorf("%w: %w", ErrInvalidArgument, err)
		}
	}
	if req.SessionID != "" {
		if err := s.sessionExists(ctx, req.SessionID); err != nil {
			return SearchResult{}, err
		}
	}

	match, repaired := search.Sanitize(req.Query)
	res, err := s.searchOnce(ctx, match, req)
	if isFTSSyntax(err) {
		match, repaired = search.Fallback(req.Query), true
		res, err = s.searchOnce(ctx, match, req)
		if isFTSSyntax(err) {
			return SearchResult{}, fmt.Errorf("%w: %w", ErrSearchSyntax, err)
		}
	}
	if err != nil {
		return SearchResult{}, fmt.Errorf("search: %w", err)
	}
	res.QueryUsed, res.Rewritten = match, repaired
	return res, nil
}

// isFTSSyntax recognizes FTS5's query parse errors ("fts5: syntax error
// near …", "unknown special query", unbalanced parentheses and the like),
// which all arrive as SQLITE_ERROR with an "fts5:" message.
func isFTSSyntax(err error) bool {
	return err != nil && strings.Contains(err.Error(), "fts5:")
}

func (s *Store) searchOnce(ctx context.Context, match string, req SearchRequest) (SearchResult, error) {
	if strings.TrimSpace(match) == "" {
		return SearchResult{Hits: []Hit{}}, nil
	}
	res := SearchResult{Hits: []Hit{}}
	q, args := search.CountSQL(match, req.Filters)
	if err := s.reader.QueryRowContext(ctx, q, args...).Scan(&res.Total); err != nil {
		return SearchResult{}, err
	}
	if res.Total == 0 || req.Offset >= res.Total {
		return res, nil
	}
	q, args = search.HitsSQL(match, req.Filters, req.Limit, req.Offset)
	rows, err := s.reader.QueryContext(ctx, q, args...)
	if err != nil {
		return SearchResult{}, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			h           Hit
			name, title sql.NullString
			stale       sql.NullBool
		)
		if err := rows.Scan(&h.EventID, &h.SessionID, &h.Seq, &h.TS, &h.Actor, &h.Kind, &name,
			&h.Snippet, &h.Score, &title, &stale); err != nil {
			return SearchResult{}, err
		}
		if name.Valid {
			h.Name = &name.String
		}
		if title.Valid {
			h.SessionTitle = &title.String
		}
		if stale.Valid {
			h.SessionTitleStale = &stale.Bool
		}
		res.Hits = append(res.Hits, h)
	}
	return res, rows.Err()
}
