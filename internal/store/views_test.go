package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// TestToolCallsViewUsesIndexes guards v_tool_calls against the quadratic
// plan it once had: with an OR in the join, every call scanned every
// tool_result in the store, and a store-wide query timed out at a few
// thousand calls. Each result lookup must be one index search.
func TestToolCallsViewUsesIndexes(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "s.db"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rows, err := st.reader.QueryContext(ctx, `EXPLAIN QUERY PLAN SELECT count(*) FROM v_tool_calls`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, notUsed int
		var detail string
		if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	got := strings.Join(plan, "\n")
	for _, want := range []string{"INDEX events_parent", "INDEX events_tool_call"} {
		if !strings.Contains(got, want) {
			t.Errorf("plan does not use %s:\n%s", want, got)
		}
	}
	if strings.Count(got, "events_kind") > 1 || strings.Contains(got, "TEMP B-TREE") {
		t.Errorf("plan scans events for each call:\n%s", got)
	}
}
