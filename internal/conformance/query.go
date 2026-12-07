package conformance

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/MahmoudDolah/sijill/internal/tools"
)

func sqlInput(sql string, extra ...string) string {
	raw, _ := json.Marshal(sql)
	return `{"sql":` + string(raw) + strings.Join(extra, "") + `}`
}

func testQuerySafety(t *testing.T, b Backend) {
	c := seedCorpus(t, b)

	t.Run("forbidden", func(t *testing.T) {
		for _, q := range []string{
			`INSERT INTO events (event_id) VALUES ('x')`,
			`UPDATE events SET content = 'x'`,
			`DELETE FROM events`,
			`CREATE TABLE x (a)`,
			`DROP VIEW v_events`,
			`ATTACH 'other.db' AS other`,
			`PRAGMA table_info(events)`,
			`SELECT 1; SELECT 2`,
			`SELECT * FROM v_events; DELETE FROM events`,
			`SELECT * FROM events`,
			`SELECT payload FROM events`,
			`SELECT * FROM blobs`,
			`SELECT * FROM sqlite_master`,
			`SELECT * FROM v_events WHERE event_id IN (SELECT event_id FROM events WHERE internal = 1)`,
			`WITH x AS (SELECT * FROM events) SELECT * FROM x`,
			`WITH v_events AS (SELECT * FROM events) SELECT * FROM v_events`,
			`WITH "V_Sessions" AS (SELECT * FROM meta) SELECT * FROM "V_Sessions"`,
			`SELECT load_extension('evil')`,
		} {
			wantCode(t, b, tools.Query, sqlInput(q), tools.CodeForbidden)
		}
	})

	t.Run("views and recursive CTEs allowed", func(t *testing.T) {
		m := call(t, b, tools.Query, sqlInput(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 3)
			SELECT i, (SELECT count(*) FROM v_events) FROM n`))
		if jsonString(m["rows"]) != `[[1,9],[2,9],[3,9]]` || jsonString(m["columns"]) != `["i","(SELECT count(*) FROM v_events)"]` {
			t.Errorf("rows %v columns %v", jsonString(m["rows"]), m["columns"])
		}
		m = call(t, b, tools.Query, sqlInput(`SELECT event_id FROM v_events WHERE session_id = ? AND seq = ?`, `,"params":["s1",4]`))
		if jsonString(m["rows"]) != `[["`+c.result+`"]]` || num(m["row_count"]) != 1 || m["truncated"] != false {
			t.Errorf("params: %v", m)
		}
	})

	t.Run("row caps", func(t *testing.T) {
		const many = `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 1000) SELECT i FROM n`
		m := call(t, b, tools.Query, sqlInput(many))
		if num(m["row_count"]) != 100 || m["truncated"] != true {
			t.Errorf("default cap: %v rows, truncated %v", m["row_count"], m["truncated"])
		}
		m = call(t, b, tools.Query, sqlInput(many, `,"limit":500`))
		if num(m["row_count"]) != 500 {
			t.Errorf("limit 500: %v rows", m["row_count"])
		}
		m = call(t, b, tools.Query, sqlInput(many, `,"limit":3`))
		if num(m["row_count"]) != 3 || m["truncated"] != true {
			t.Errorf("limit 3: %v rows", m["row_count"])
		}
		wantCode(t, b, tools.Query, sqlInput(many, `,"limit":501`), tools.CodeInvalidArgument)
	})

	t.Run("cell cap", func(t *testing.T) {
		m := call(t, b, tools.Query, sqlInput(`SELECT content FROM v_events WHERE event_id = ?`, `,"params":["`+c.long+`"]`))
		cell := m["rows"].([]any)[0].([]any)[0].(string)
		if utf8.RuneCountInString(cell) != 2000 || !strings.HasSuffix(cell, "…") || m["truncated"] != true {
			t.Errorf("cell: %d runes, truncated %v", utf8.RuneCountInString(cell), m["truncated"])
		}
	})

	t.Run("timeout", func(t *testing.T) {
		wantCode(t, b, tools.Query, sqlInput(`WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c WHERE x < 1000000000000)
			SELECT count(*) FROM c`), tools.CodeTimeout)
	})
}
