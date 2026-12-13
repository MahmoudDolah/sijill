package conformance

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/MahmoudDolah/sijill/internal/tools"
)

func testSearch(t *testing.T, b Backend) {
	c := seedCorpus(t, b)
	search := func(t *testing.T, input string) map[string]any {
		t.Helper()
		return call(t, b, tools.Search, input)
	}
	same := func(t *testing.T, input string, want ...string) {
		t.Helper()
		got := hitIDs(search(t, input))
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s: hits %v, want %v", input, got, want)
		}
	}

	t.Run("terms are ANDed", func(t *testing.T) {
		same(t, `{"query":"prc_v2 migration"}`, c.question, c.result)
	})
	t.Run("phrase", func(t *testing.T) {
		same(t, `{"query":"\"staging cluster\""}`, c.deployed)
		same(t, `{"query":"\"cluster staging\""}`)
	})
	t.Run("OR", func(t *testing.T) {
		same(t, `{"query":"deprecated OR cluster"}`, c.answer, c.deployed)
	})
	t.Run("NOT", func(t *testing.T) {
		same(t, `{"query":"prc_v2 NOT migration"}`, c.answer)
	})
	t.Run("stemming", func(t *testing.T) { // porter: deploy, deployed and deploying share a stem
		same(t, `{"query":"deploy"}`, c.deploy, c.deployed)
	})
	t.Run("prefix", func(t *testing.T) {
		same(t, `{"query":"deploy*"}`, c.deploy, c.deployed)
	})
	t.Run("AND and parentheses", func(t *testing.T) {
		same(t, `{"query":"(deprecated OR numeric) AND prc_v2"}`, c.answer, c.result)
	})
	t.Run("operators outside the syntax are text", func(t *testing.T) {
		m := search(t, `{"query":"content:deploy"}`)
		if q := m["query_used"]; q != `"content:deploy"` {
			t.Errorf("query_used = %v", q)
		}
		m = search(t, `{"query":"NEAR(release staging)"}`)
		if q := m["query_used"].(string); !strings.HasPrefix(q, `"NEAR"`) {
			t.Errorf("query_used = %q, want NEAR quoted", q)
		}
	})
	t.Run("NUL is a separator", func(t *testing.T) {
		// FTS5 reads a NUL as the end of the query and fails with an error
		// that is not a syntax error, so it must never reach the MATCH.
		m := search(t, `{"query":"deploy\u0000ed"}`)
		if m["error"] != nil {
			t.Fatalf("error %v", m["error"])
		}
		same(t, `{"query":"\"staging\u0000cluster\""}`, c.deployed)
	})
	t.Run("operators repaired", func(t *testing.T) {
		// FTS5 operators are binary. A dangling or doubled operator is dropped,
		// AND NOT is NOT, a NOT with nothing on its left goes with its operand,
		// and parentheses are balanced; the hint says the query was changed.
		for _, tt := range []struct {
			query, used string
			want        []string
		}{
			{"release OR", "release", []string{c.deploy, c.deployed}},
			{"OR OR release", "release", []string{c.deploy, c.deployed}},
			{"(cluster", "( cluster )", []string{c.deployed}},
			{"cluster)", "cluster", []string{c.deployed}},
			{"prc_v2 AND NOT migration", "prc_v2 NOT migration", []string{c.answer}},
			{"deprecated OR NOT migration", "deprecated", []string{c.answer}},
			{"NOT migration", "", nil},
		} {
			q, _ := json.Marshal(tt.query)
			m := search(t, `{"query":`+string(q)+`}`)
			if q := m["query_used"]; q != tt.used {
				t.Errorf("%s: query_used = %v, want %q", tt.query, q, tt.used)
			}
			got := hitIDs(m)
			slices.Sort(got)
			slices.Sort(tt.want)
			if !slices.Equal(got, tt.want) {
				t.Errorf("%s: hits %v, want %v", tt.query, got, tt.want)
			}
			if h, _ := m["hint"].(string); !strings.Contains(h, "query_used is what ran") {
				t.Errorf("%s: hint %q does not say the query was changed", tt.query, h)
			}
		}
		if h := search(t, `{"query":"prc_v2 NOT migration"}`)["hint"]; h != nil {
			t.Errorf("hint on a query that ran as written: %v", h)
		}
	})
	t.Run("filters", func(t *testing.T) {
		same(t, `{"query":"prc_v2","actor":["assistant"]}`, c.answer)
		same(t, `{"query":"prc_v2","kind":["tool_result"]}`, c.result)
		same(t, `{"query":"release OR prc_v2","session_id":"s2"}`, c.deploy, c.deployed)
		same(t, `{"query":"release OR prc_v2","since":"2026-12-01T00:00:00Z"}`, c.question, c.result, c.answer)
		same(t, `{"query":"release OR prc_v2","until":"2026-11-20T09:00:01Z"}`, c.deploy)
		same(t, `{"query":"release OR prc_v2","since":"2026-11-20T10:00:01+01:00","until":"2026-12-01T10:00:02Z"}`, c.deployed, c.question)
	})
	t.Run("internal events excluded by default", func(t *testing.T) {
		same(t, `{"query":"zanzibar"}`)
		same(t, `{"query":"zanzibar","include_internal":true}`, c.internalResult)
	})
	t.Run("snippets", func(t *testing.T) {
		m := search(t, `{"query":"deprecated"}`)
		h := list(m, "hits")[0]
		if s := h["snippet"].(string); !strings.Contains(s, "«deprecated»") {
			t.Errorf("snippet %q lacks «deprecated»", s)
		}
		m = search(t, `{"query":"needleword"}`)
		s := list(m, "hits")[0]["snippet"].(string)
		if !strings.Contains(s, "«needleword»") || len(strings.Fields(s)) > 40 {
			t.Errorf("snippet of a long event: %d words: %.200q", len(strings.Fields(s)), s)
		}
	})
	t.Run("ranking", func(t *testing.T) {
		hits := list(search(t, `{"query":"prc_v2 OR bash","limit":50}`), "hits")
		for i := 1; i < len(hits); i++ {
			prev, _ := hits[i-1]["score"].(json.Number).Float64()
			cur, _ := hits[i]["score"].(json.Number).Float64()
			if prev < cur {
				t.Errorf("hits not ordered by score: %v then %v", prev, cur)
			}
		}
		// A match in the tool name (weight 2.0) outranks the same term in content.
		if ids := hitIDs(search(t, `{"query":"bash"}`)); len(ids) == 0 || ids[0] != c.call && ids[0] != c.result {
			t.Errorf("bash hits %v", ids)
		}
	})
	t.Run("paging", func(t *testing.T) {
		all := hitIDs(search(t, `{"query":"release OR prc_v2 OR deploy*","limit":50}`))
		if len(all) != 5 {
			t.Fatalf("got %d hits, want 5: %v", len(all), all)
		}
		p1 := search(t, `{"query":"release OR prc_v2 OR deploy*","limit":2}`)
		if num(p1["total_estimate"]) != 5 || num(p1["next_offset"]) != 2 {
			t.Errorf("page 1: total %v next %v", p1["total_estimate"], p1["next_offset"])
		}
		p3 := search(t, `{"query":"release OR prc_v2 OR deploy*","limit":2,"offset":4}`)
		if p3["next_offset"] != nil || len(hitIDs(p3)) != 1 {
			t.Errorf("last page: next %v hits %v", p3["next_offset"], hitIDs(p3))
		}
		got := append(hitIDs(p1), hitIDs(search(t, `{"query":"release OR prc_v2 OR deploy*","limit":2,"offset":2}`))...)
		got = append(got, hitIDs(p3)...)
		if !slices.Equal(got, all) {
			t.Errorf("pages %v, want %v", got, all)
		}
	})
	t.Run("empty result hint", func(t *testing.T) {
		m := search(t, `{"query":"xylophone"}`)
		if len(hitIDs(m)) != 0 || m["hint"] == nil || m["hint"] == "" {
			t.Errorf("empty result: %v", m)
		}
	})
}
