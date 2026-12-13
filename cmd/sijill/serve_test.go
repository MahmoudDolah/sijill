package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MahmoudDolah/sijill/internal/config"
	"github.com/MahmoudDolah/sijill/internal/store"
)

// startServe runs serve on ephemeral ports against a fake upstream and
// returns the proxy and admin base URLs and a stop function that waits
// for a clean shutdown.
func startServe(t *testing.T, storePath string, edit ...func(*config.Config)) (proxyURL, adminURL string, stop func()) {
	t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"x","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(up.Close)

	cfg := config.Default(t.TempDir())
	cfg.Store.Path = storePath
	cfg.Proxy.Listen, cfg.Admin.Listen, cfg.Proxy.Upstream = "127.0.0.1:0", "127.0.0.1:0", up.URL+"/v1"
	for _, e := range edit {
		e(&cfg)
	}
	ctx, cancel := context.WithCancel(context.Background())
	addrs := make(chan [2]string, 1)
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, cfg, slog.New(slog.DiscardHandler), func(p, a string) { addrs <- [2]string{p, a} })
	}()
	select {
	case a := <-addrs:
		proxyURL, adminURL = "http://"+a[0], "http://"+a[1]
	case err := <-done:
		t.Fatalf("serve exited early: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not start")
	}
	return proxyURL, adminURL, func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serve: %v", err)
		}
	}
}

func get(t *testing.T, url string) string {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func chat(t *testing.T, base string) string {
	t.Helper()
	resp, err := http.Post(base+"/v1/chat/completions", "application/json",
		strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"hello"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func TestServeRecordsAndDrains(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", "sijill.db") // the directory does not exist yet
	p, a, stop := startServe(t, path)
	if got := chat(t, p); !strings.Contains(got, `"hi"`) {
		t.Fatalf("chat: %s", got)
	}
	if got := get(t, a+"/sijill/v1/health"); !strings.Contains(got, `"store":true`) {
		t.Errorf("health: %s", got)
	}
	// The background projector gives the new session a title within a run or two.
	ro, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	var title sql.NullString
	for deadline := time.Now().Add(3 * projectorInterval); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		_ = ro.QueryRow(`SELECT title FROM v_sessions WHERE title IS NOT NULL`).Scan(&title)
		if title.Valid {
			break
		}
	}
	if title.String != "hello" {
		t.Errorf("title %q, want the projector to have titled the session", title.String)
	}
	// Health reports the projector as caught up (§8.1.8).
	var health struct {
		Projections []struct {
			Name string `json:"name"`
			Lag  int64  `json:"lag"`
		} `json:"projections"`
	}
	lags := map[string]int64{}
	for deadline := time.Now().Add(3 * projectorInterval); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if err := json.Unmarshal([]byte(get(t, a+"/sijill/v1/health")), &health); err != nil {
			t.Fatal(err)
		}
		for _, p := range health.Projections {
			lags[p.Name] = p.Lag
		}
		if lag, ok := lags["l1_session_titles"]; ok && lag == 0 {
			break
		}
	}
	if lag, ok := lags["l1_session_titles"]; !ok || lag != 0 {
		t.Errorf("health projections %+v, want l1_session_titles caught up", health.Projections)
	}
	stop() // shutdown drains the queue, so the turn is on disk afterwards

	st, err := store.Open(context.Background(), path, store.Options{MustExist: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s, err := st.Stats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s.EventCount != 3 || s.SessionCount != 1 { // session_start, user, assistant
		t.Errorf("stats after shutdown: %+v", s)
	}
}

func TestServeWithoutStore(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	p, a, stop := startServe(t, filepath.Join(blocker, "sijill.db")) // a file where a directory should be
	defer stop()
	if got := chat(t, p); !strings.Contains(got, `"hi"`) {
		t.Errorf("chat without a store: %s", got)
	}
	if got := get(t, a+"/sijill/v1/health"); !strings.Contains(got, `"store":false`) || !strings.Contains(got, `"projections":[]`) {
		t.Errorf("health: %s", got)
	}
}

// TestServeExtraScrubPatterns checks that scrub.extra_patterns reach the
// store: a custom secret in a chat is stored as [REDACTED:custom_1].
func TestServeExtraScrubPatterns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sijill.db")
	p, _, stop := startServe(t, path, func(c *config.Config) {
		c.Scrub.ExtraPatterns = []string{`\bACME-[0-9]{6}\b`}
	})
	resp, err := http.Post(p+"/v1/chat/completions", "application/json",
		strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"my badge is ACME-123456"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	stop() // drains the recording queue

	ro, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	var content string
	if err := ro.QueryRow(`SELECT content FROM v_events WHERE actor = 'user'`).Scan(&content); err != nil {
		t.Fatal(err)
	}
	if content != "my badge is [REDACTED:custom_1]" {
		t.Errorf("stored %q, want the custom pattern scrubbed", content)
	}
}

// A config key the binary cannot act on yet must not be ignored silently.
func TestServeWarnsOnUnsupportedTelemetry(t *testing.T) {
	for _, tt := range []struct {
		endpoint string
		warn     bool
	}{{"", false}, {"http://127.0.0.1:4318", true}} {
		var buf strings.Builder
		cfg := config.Default(t.TempDir())
		cfg.Telemetry.OTLPEndpoint = tt.endpoint
		warnUnsupported(cfg, slog.New(slog.NewTextHandler(&buf, nil)))
		if got := strings.Contains(buf.String(), "telemetry.otlp_endpoint"); got != tt.warn {
			t.Errorf("endpoint %q: warned = %v, want %v (log %q)", tt.endpoint, got, tt.warn, buf.String())
		}
	}
}
