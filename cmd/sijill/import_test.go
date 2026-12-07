package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestImportClaudeCode(t *testing.T) {
	const src = "../../testdata/claudecode/projects"
	db := filepath.Join(t.TempDir(), "sub", "sijill.db") // the directory does not exist yet

	code, out, errw := runCLI(t, "import", "claude-code", "--db", db, "--dry-run", src)
	if code != exitOK || !strings.Contains(out, "dry run: nothing written") || !strings.Contains(out, "unknown:x-future-record") {
		t.Fatalf("dry run: exit %d\n%s\n%s", code, out, errw)
	}
	if code, _, _ := runCLI(t, "search", "--db", db, "x"); code != exitFailure {
		t.Errorf("dry run created a store")
	}

	code, out, errw = runCLI(t, "import", "claude-code", "--db", db, src)
	if code != exitOK || !strings.Contains(out, "events      21 (21 new, 0 already stored)") {
		t.Fatalf("import: exit %d\n%s\n%s", code, out, errw)
	}
	code, out, _ = runCLI(t, "import", "claude-code", "--db", db, "--json", src)
	var rep struct{ Written, Duplicates int }
	if err := json.Unmarshal([]byte(out), &rep); code != exitOK || err != nil || rep.Written != 0 || rep.Duplicates != 21 {
		t.Errorf("re-import: exit %d, %+v, %v", code, rep, err)
	}

	code, out, _ = runCLI(t, "search", "--db", db, "roundHalfEven")
	if code != exitOK || !strings.Contains(out, "cc:5f0c2a9e-1b7d-4c3e-9a61-2d8e4f7b0c11") {
		t.Errorf("search after import: exit %d\n%s", code, out)
	}

	if code, _, errw := runCLI(t, "import", "codex"); code != exitUsage || !strings.Contains(errw, "sources: claude-code") {
		t.Errorf("unknown source: exit %d, %s", code, errw)
	}
	if code, _, _ := runCLI(t, "import", "claude-code", "--db", db, filepath.Join(t.TempDir(), "missing")); code != exitFailure {
		t.Errorf("missing path: exit %d", code)
	}
}
