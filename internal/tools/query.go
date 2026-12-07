package tools

import (
	"context"
	"encoding/json"
	"time"
)

// QueryInput is memory_query's input. Params arrive as json.Number (see
// decode), so integers bind as integers.
type QueryInput struct {
	SQL    string `json:"sql"`
	Params []any  `json:"params,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

// QueryOutput is memory_query's output.
type QueryOutput struct {
	Columns   []string `json:"columns"`
	Rows      [][]any  `json:"rows"`
	RowCount  int      `json:"row_count"`
	Truncated bool     `json:"truncated"`
	ElapsedMS float64  `json:"elapsed_ms"`
}

// Query runs memory_query (SPEC §6.5) through the SQL guard.
func (t *Tools) Query(ctx context.Context, in QueryInput) (QueryOutput, error) {
	params := make([]any, len(in.Params))
	for i, p := range in.Params {
		params[i] = bindable(p)
	}
	res, err := t.query.Query(ctx, in.SQL, params, in.Limit)
	if err != nil {
		return QueryOutput{}, err
	}
	return QueryOutput{
		Columns: res.Columns, Rows: res.Rows, RowCount: res.RowCount, Truncated: res.Truncated,
		ElapsedMS: float64(res.Elapsed) / float64(time.Millisecond),
	}, nil
}

// bindable converts a decoded JSON param to a driver value: integers to
// int64, other numbers to float64, booleans to 0/1 as SQLite stores them.
func bindable(p any) any {
	switch v := p.(type) {
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return i
		}
		f, _ := v.Float64() // the schema guarantees a number
		return f
	case bool:
		if v {
			return int64(1)
		}
		return int64(0)
	}
	return p
}
