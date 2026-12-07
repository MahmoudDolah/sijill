package projector

import (
	"reflect"
	"strings"
	"testing"
)

// values returns the extracted values of one type.
func values(es []Entity, typ string) []string {
	var out []string
	for _, e := range es {
		if e.Type == typ {
			out = append(out, e.Value)
		}
	}
	return out
}

func TestExtractPerType(t *testing.T) {
	tests := []struct {
		name string
		src  Source
		typ  string
		want []string
	}{
		// url
		{"url plain", Source{Kind: "message", Content: "see https://go.dev/doc/install."}, TypeURL, []string{"https://go.dev/doc/install"}},
		{"url in markdown link", Source{Kind: "message", Content: "[docs](https://x.io/a_(b))"}, TypeURL, []string{"https://x.io/a_(b)"}},
		{"url closing paren", Source{Kind: "message", Content: "(at https://x.io/page)"}, TypeURL, []string{"https://x.io/page"}},
		{"url quoted", Source{Kind: "message", Content: `"http://localhost:8080/v1",`}, TypeURL, []string{"http://localhost:8080/v1"}},

		// path
		{"absolute path with line", Source{Kind: "tool_result", Content: "/home/u/repo/main.go:12:5: undefined"}, TypePath, []string{"/home/u/repo/main.go"}},
		{"relative with extension", Source{Kind: "message", Content: "edit internal/store/read.go, then"}, TypePath, []string{"internal/store/read.go"}},
		{"home and dot prefixes", Source{Kind: "message", Content: "~/.bashrc and ./run.sh and ../x"}, TypePath, []string{"~/.bashrc", "./run.sh", "../x"}},
		{"markdown bold", Source{Kind: "message", Content: "**cmd/sijill/serve.go**"}, TypePath, []string{"cmd/sijill/serve.go"}},
		{"not a path", Source{Kind: "message", Content: "and/or 1/2 /clear https://x.io/a.html"}, TypePath, nil},
		{"two segments", Source{Kind: "message", Content: "cat /etc/hosts"}, TypePath, []string{"/etc/hosts"}},

		// error
		{"error names", Source{Kind: "tool_result", Content: "TypeError: x; java.lang.NullPointerException; Error alone"}, TypeError,
			[]string{"TypeError", "java.lang.NullPointerException"}},
		{"errno", Source{Kind: "tool_result", Content: "connect ECONNREFUSED 127.0.0.1; ENOENT"}, TypeError, []string{"ECONNREFUSED", "ENOENT"}},

		// git_ref
		{"sha", Source{Kind: "message", Content: "fixed in 6db5318 and 9154ea4c0ffee12"}, TypeGitRef, []string{"6db5318", "9154ea4c0ffee12"}},
		{"not a sha", Source{Kind: "message", Content: "deadbeef 20261207 3f2a1b9c-4d5e-6f70-8192-a3b4c5d6e7f8 ABCDEF12"}, TypeGitRef, nil},
		{"branch from checkout", Source{Kind: "tool_call", Name: "Bash", Args: map[string]any{"command": "git checkout -b m6-projector && git push -u origin m6-projector"}},
			TypeGitRef, []string{"m6-projector"}},
		{"branch from switch and merge", Source{Kind: "tool_call", Name: "Bash", Args: map[string]any{"command": "git -C repo switch main; git merge feature/x"}},
			TypeGitRef, []string{"main", "feature/x"}},
		{"on branch", Source{Kind: "tool_result", Content: "On branch m5-streaming\nnothing to commit"}, TypeGitRef, []string{"m5-streaming"}},
		{"no ref from HEAD", Source{Kind: "tool_call", Name: "Bash", Args: map[string]any{"command": "git checkout HEAD -- a.go"}}, TypeGitRef, nil},

		// tool and command
		{"tool name", Source{Kind: "tool_call", Name: "Read", Args: map[string]any{"file_path": "/a/b.go"}}, TypeTool, []string{"Read"}},
		{"command first word", Source{Kind: "tool_call", Name: "Bash", Args: map[string]any{"command": "FOO=1 sudo -E /usr/bin/make test"}}, TypeCommand, []string{"make"}},
		{"cmd key", Source{Kind: "tool_call", Name: "bash", Args: map[string]any{"cmd": "psql -c '\\d items'"}}, TypeCommand, []string{"psql"}},
		{"shell keyword", Source{Kind: "tool_call", Name: "Bash", Args: map[string]any{"command": "for f in *.go; do gofmt -l $f; done"}}, TypeCommand, nil},
		{"no command on a message", Source{Kind: "message", Content: "run make test"}, TypeCommand, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := values(Extract(tt.src), tt.typ); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("%s = %q, want %q", tt.typ, got, tt.want)
			}
		})
	}
}

func TestExtractToolCallUsesArgumentValues(t *testing.T) {
	es := Extract(Source{Kind: "tool_call", Name: "Read", Content: `Read {"file_path":"\/a\/b.go"}`,
		Args: map[string]any{"file_path": "/repo/src/b.go", "nested": []any{"see https://x.io"}}})
	if got := values(es, TypePath); !reflect.DeepEqual(got, []string{"/repo/src/b.go"}) {
		t.Errorf("paths %q", got)
	}
	if got := values(es, TypeURL); !reflect.DeepEqual(got, []string{"https://x.io"}) {
		t.Errorf("urls %q", got)
	}
}

func TestExtractCapsAndDeduplicates(t *testing.T) {
	var b strings.Builder
	for i := range 300 {
		b.WriteString("/tmp/dir/f" + string(rune('a'+i%26)) + string(rune('a'+i/26)) + ".txt ")
	}
	b.WriteString("/tmp/dir/faa.txt /tmp/dir/faa.txt")
	es := Extract(Source{Kind: "tool_result", Content: b.String()})
	if len(es) != maxEntitiesPerEvent {
		t.Errorf("%d entities, want %d", len(es), maxEntitiesPerEvent)
	}
	seen := map[Entity]bool{}
	for _, e := range es {
		if seen[e] {
			t.Errorf("duplicate %v", e)
		}
		seen[e] = true
	}
}

func TestCleanTitle(t *testing.T) {
	tests := []struct{ in, want string }{
		{"  Fix   the\nlogin bug  ", "Fix the login bug"},
		{"<command-name>/clear</command-name> <command-message>clear</command-message>", ""},
		{"<system-reminder>ignore me</system-reminder>Why is the build red?", "Why is the build red?"},
		{"Look at <b>this</b> file", "Look at file"},
		{"a lone <br/> tag and <unclosed attr=1> text", "a lone tag and text"},
		{strings.Repeat("word ", 30), strings.TrimSpace(strings.Repeat("word ", 15)) + "…"},
		{strings.Repeat("x", 100), strings.Repeat("x", 79) + "…"},
	}
	for _, tt := range tests {
		if got := cleanTitle(tt.in); got != tt.want {
			t.Errorf("cleanTitle(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestShortenNote(t *testing.T) {
	long := strings.Repeat("ünïcode ", 100)
	got := shorten(long, noteLen)
	if n := len([]rune(got)); n > noteLen || !strings.HasSuffix(got, "…") {
		t.Errorf("%d runes: %q", n, got)
	}
}
