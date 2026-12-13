package claudecode

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MahmoudDolah/sijill/internal/store"
)

const (
	fixtures = "../../../testdata/claudecode/projects"
	mainSID  = "cc:5f0c2a9e-1b7d-4c3e-9a61-2d8e4f7b0c11"
	agentSID = mainSID + ":agent:a1b2c3d4"
)

var quiet = slog.New(slog.DiscardHandler)

func openStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "sijill.db"), store.Options{Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func importAll(t *testing.T, s Appender, dry bool) Report {
	t.Helper()
	files, err := Files([]string{fixtures})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 {
		t.Fatalf("found %d files, want 2", len(files))
	}
	rep, err := New(s, Options{DryRun: dry, Logger: quiet}).ImportFiles(context.Background(), files)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

// session returns a session's events in seq order, via the read path the tools use.
func session(t *testing.T, s *store.Store, sid string) []store.Event {
	t.Helper()
	w, err := s.ReadRange(context.Background(), sid, 1, 50)
	if err != nil {
		t.Fatal(err)
	}
	return w.Events
}

func TestImportFixtures(t *testing.T) {
	s := openStore(t)
	rep := importAll(t, s, false)

	wantEvents := map[string]int{"session_start": 2, "message": 10, "tool_call": 4, "tool_result": 4, "compaction_marker": 1}
	if !maps.Equal(rep.Events, wantEvents) {
		t.Errorf("events %v, want %v", rep.Events, wantEvents)
	}
	wantSkipped := map[string]int{
		"summary": 1, "file-history-snapshot": 1, "assistant:thinking": 1, "user:image": 1,
		"system:local_command": 1, "unknown:x-future-record": 2, "attachment:total_tokens_reminder": 1, "ai-title": 1,
	}
	if !maps.Equal(rep.Skipped, wantSkipped) {
		t.Errorf("skipped %v, want %v", rep.Skipped, wantSkipped)
	}
	if rep.Files != 2 || rep.Records != 28 || rep.Sessions != 2 || rep.Written != 21 || rep.Duplicates != 0 ||
		rep.Malformed != 1 || rep.Invalid != 0 || rep.WarningCount != 2 {
		t.Errorf("report %+v", rep)
	}

	evs := session(t, s, mainSID)
	type row struct{ actor, kind, name string }
	want := []row{
		{"harness", "session_start", ""}, {"harness", "message", ""}, {"user", "message", ""},
		{"assistant", "message", ""}, {"assistant", "tool_call", "Grep"}, {"tool", "tool_result", "Grep"},
		{"assistant", "message", ""}, {"user", "message", ""}, {"assistant", "tool_call", "Bash"},
		{"tool", "tool_result", "Bash"}, {"assistant", "tool_call", "Task"}, {"tool", "tool_result", "Task"},
		{"harness", "compaction_marker", ""}, {"harness", "message", ""}, {"user", "message", ""},
		{"user", "message", ""},
	}
	if len(evs) != len(want) {
		t.Fatalf("main session has %d events, want %d", len(evs), len(want))
	}
	for i, w := range want {
		if e := evs[i]; e.Actor != w.actor || e.Kind != w.kind || e.Name != w.name {
			t.Errorf("event %d = %s/%s %q, want %s/%s %q", i+1, e.Actor, e.Kind, e.Name, w.actor, w.kind, w.name)
		}
	}

	// Timestamps are preserved (normalized) and source fields set.
	if evs[2].TS != "2026-11-02T09:00:05.000000Z" || evs[2].Source.Adapter != Adapter || evs[2].Source.Client != Client {
		t.Errorf("user message %+v", evs[2])
	}
	if evs[3].Source.Model != "claude-sonnet-5-5" {
		t.Errorf("assistant model %q", evs[3].Source.Model)
	}
	var start struct{ CWD, Project, ClientVersion string }
	_ = json.Unmarshal(evs[0].Payload, &struct {
		CWD           *string `json:"cwd"`
		Project       *string `json:"project"`
		ClientVersion *string `json:"client_version"`
	}{&start.CWD, &start.Project, &start.ClientVersion})
	if start.CWD != "/work/billing" || start.Project != "billing" || start.ClientVersion != "2.1.0" ||
		evs[0].Attrs["sijill.cc.git_branch"] != "main" {
		t.Errorf("session_start %+v attrs %v", start, evs[0].Attrs)
	}

	// Tool results point at their calls; errors and arguments survive.
	for _, pair := range [][2]int{{4, 5}, {8, 9}, {10, 11}} {
		call, res := evs[pair[0]], evs[pair[1]]
		if res.ParentID != call.EventID {
			t.Errorf("%s result parent %q, want %q", res.Name, res.ParentID, call.EventID)
		}
	}
	if string(evs[9].Payload) != `{"is_error":true,"tool_call_id":"toolu_02"}` ||
		*evs[9].Content != "--- FAIL: TestInvoiceTotal (0.00s)\n    money_test.go:22: got 1001, want 1000" {
		t.Errorf("Bash result %s %q", evs[9].Payload, *evs[9].Content)
	}
	if string(evs[8].Payload) != `{"arguments":{"command":"go test ./money/...","description":"Run money tests"},"tool_call_id":"toolu_02"}` ||
		*evs[8].Content != "Bash\ncommand: go test ./money/...\ndescription: Run money tests" {
		t.Errorf("Bash call %s %q", evs[8].Payload, *evs[8].Content)
	}
	if string(evs[6].Payload) != `{"finish_reason":"end_turn","role":"assistant"}` {
		t.Errorf("assistant payload %s", evs[6].Payload)
	}
	if *evs[7].Content != "Run the money tests, and here is the failing screenshot." {
		t.Errorf("text next to an image: %q", *evs[7].Content)
	}

	// The compaction marker counts the events before it; the summary after it is the harness's.
	if string(evs[12].Payload) != `{"dropped_count":11,"kept_prefix_len":0,"pre_tokens":48211,"trigger":"manual"}` {
		t.Errorf("compaction marker %s", evs[12].Payload)
	}
	if evs[13].Attrs["sijill.cc.compact_summary"] != true || evs[1].Attrs["sijill.cc.meta"] != true {
		t.Errorf("harness messages: %v / %v", evs[13].Attrs, evs[1].Attrs)
	}

	if *evs[15].Content != "Also update the refund path." || evs[15].Attrs["sijill.cc.queued"] != true {
		t.Errorf("queued prompt %+v", evs[15])
	}

	// The subagent run is its own session, linked to its parent.
	agent := session(t, s, agentSID)
	if len(agent) != 5 || agent[0].Attrs["sijill.cc.parent_session"] != mainSID || agent[0].Attrs["sijill.cc.agent_id"] != "a1b2c3d4" {
		t.Fatalf("agent session: %d events, start attrs %v", len(agent), agent[0].Attrs)
	}
	if agent[3].ParentID != agent[2].EventID || agent[4].Source.Model != "claude-haiku-5-5" {
		t.Errorf("agent events %+v", agent[2:])
	}

	// Search finds imported content, tool calls included.
	res, err := s.Search(context.Background(), store.SearchRequest{Query: "money", Limit: 10})
	if err != nil || res.Total < 2 {
		t.Errorf("search money: %d hits, %v", res.Total, err)
	}
}

func TestReimportWritesNothing(t *testing.T) {
	s := openStore(t)
	first := importAll(t, s, false)
	second := importAll(t, s, false)
	if second.Written != 0 || second.Duplicates != first.Written {
		t.Errorf("re-import wrote %d, duplicates %d (first import wrote %d)", second.Written, second.Duplicates, first.Written)
	}
	if n := len(session(t, s, mainSID)); n != 16 {
		t.Errorf("main session has %d events after re-import", n)
	}
}

func TestDryRunWritesNothing(t *testing.T) {
	s := openStore(t)
	rep := importAll(t, s, true)
	if rep.Written != 0 || !rep.DryRun || rep.Events["tool_result"] != 4 || rep.Sessions != 2 {
		t.Errorf("dry run report %+v", rep)
	}
	if st, err := s.Stats(context.Background()); err != nil || st.EventCount != 0 {
		t.Errorf("dry run stored %d events (%v)", st.EventCount, err)
	}
	if rep := importAll(t, nil, true); rep.Events["message"] != 10 { // no store at all
		t.Errorf("storeless dry run %+v", rep)
	}
}

func TestSourcesUntouched(t *testing.T) {
	files, err := Files([]string{fixtures})
	if err != nil {
		t.Fatal(err)
	}
	digest := func() map[string][32]byte {
		out := map[string][32]byte{}
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			out[f] = sha256.Sum256(b)
		}
		return out
	}
	before := digest()
	importAll(t, openStore(t), false)
	if !maps.Equal(before, digest()) {
		t.Error("import changed a source transcript")
	}
}

func TestSessionKey(t *testing.T) {
	tests := []struct {
		r    record
		want string
	}{
		{record{SessionID: "abc"}, "cc:abc"},
		{record{SessionID: "abc", IsSidechain: true, AgentID: "x1"}, "cc:abc:agent:x1"},
		{record{SessionID: "abc", IsSidechain: true}, "cc:abc"},
		{record{SessionID: "a b/c"}, "cc:a_b_c"},
	}
	for _, tt := range tests {
		if got := sessionKey(tt.r); got != tt.want {
			t.Errorf("sessionKey(%+v) = %q, want %q", tt.r, got, tt.want)
		}
	}
}

// countingStore counts write transactions.
type countingStore struct {
	*store.Store
	calls int
}

func (c *countingStore) AppendLinked(ctx context.Context, evs []store.LinkedEvent) ([]store.AppendResult, error) {
	c.calls++
	return c.Store.AppendLinked(ctx, evs)
}

// Records are written in batches, one transaction per file here, not one
// per record (review M4); parents still resolve within a batch.
func TestImportBatches(t *testing.T) {
	cs := &countingStore{Store: openStore(t)}
	rep := importAll(t, cs, false)
	if cs.calls != rep.Files {
		t.Errorf("%d write transactions for %d files (%d records), want one per file", cs.calls, rep.Files, rep.Records)
	}
}

// An invalid record in a batch is skipped alone: the batch is retried
// record by record, and the session_start it carried moves to the
// session's next record.
func TestImportInvalidRecordInBatch(t *testing.T) {
	dir := t.TempDir()
	lines := []string{
		`{"type":"user","uuid":"u1","timestamp":"yesterday","sessionId":"s","cwd":"/w/p","message":{"role":"user","content":"bad time"}}`,
		`{"type":"user","uuid":"u2","timestamp":"2026-11-02T09:00:00Z","sessionId":"s","cwd":"/w/p","message":{"role":"user","content":"run it"}}`,
		`{"type":"assistant","uuid":"u3","timestamp":"2026-11-02T09:00:01Z","sessionId":"s","message":{"role":"assistant","model":"m","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls"}}]}}`,
		`{"type":"user","uuid":"u4","timestamp":"2026-11-02T09:00:02Z","sessionId":"s","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"a.go"}]}}`,
	}
	f := filepath.Join(dir, "s.jsonl")
	if err := os.WriteFile(f, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cs := &countingStore{Store: openStore(t)}
	rep, err := New(cs, Options{Logger: quiet}).ImportFiles(context.Background(), []string{f})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Invalid != 1 || rep.Written != 4 || cs.calls != 1+len(lines) {
		t.Errorf("report %+v after %d transactions; want 1 invalid, 4 written, a failed batch then one per record", rep, cs.calls)
	}
	evs := session(t, cs.Store, "cc:s")
	if len(evs) != 4 || evs[0].Kind != "session_start" || evs[1].Kind != "message" {
		t.Fatalf("events %+v", evs)
	}
	if evs[3].Kind != "tool_result" || evs[3].ParentID != evs[2].EventID {
		t.Errorf("result parent %q, want %q", evs[3].ParentID, evs[2].EventID)
	}
}
