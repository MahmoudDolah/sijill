package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigCheck(t *testing.T) {
	home := t.TempDir()
	good := filepath.Join(home, "good.yaml")
	bad := filepath.Join(home, "bad.yaml")
	typo := filepath.Join(home, "typo.yaml")
	for p, body := range map[string]string{
		good: "proxy:\n  listen: 127.0.0.1:9000\ntelemetry:\n  otlp_endpoint: http://otel:4318\n",
		bad:  "proxy:\n  queue_size: 0\n",
		typo: "proxy:\n  listn: 127.0.0.1:9000\n",
	} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name     string
		args     []string
		environ  []string
		wantCode int
		wantOut  string
		wantErr  string
	}{
		{"ok, with a note", []string{"check", "--config", good}, nil, exitOK, "proxy.listen                         127.0.0.1:9000", ""},
		{"ignored key noted", []string{"check", "--config", good}, nil, exitOK, "note: telemetry.otlp_endpoint is ignored", ""},
		{"from env", []string{"check", "--config", good}, []string{"SIJILL_PROXY_UPSTREAM=http://gpu/v1"}, exitOK, "env SIJILL_PROXY_UPSTREAM", ""},
		{"invalid value", []string{"check", "--config", bad}, nil, exitFailure, "invalid: proxy.l0_max_tokens must be >= 0 and proxy.queue_size >= 1", ""},
		{"unknown file key", []string{"check", "--config", typo}, nil, exitFailure, "", "field listn not found"},
		{"unknown variable", []string{"check", "--config", good}, []string{"SIJILL_PROXY_LISTN=x"}, exitFailure, "unknown: SIJILL_PROXY_LISTN", ""},
		{"missing named file", []string{"check", "--config", filepath.Join(home, "none.yaml")}, nil, exitFailure, "", "no such file"},
		{"no file", []string{"check"}, nil, exitOK, "config file: none", ""},
		{"no subcommand", nil, nil, exitUsage, "", "usage: sijill config check"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := map[string]string{"HOME": home}
			for _, kv := range tt.environ {
				k, v, _ := strings.Cut(kv, "=")
				env[k] = v
			}
			var stdout, stderr bytes.Buffer
			code := configCheck(tt.args, &stdout, &stderr, func(k string) string { return env[k] }, tt.environ)
			if code != tt.wantCode {
				t.Errorf("exit %d, want %d\nstdout:\n%s\nstderr:\n%s", code, tt.wantCode, stdout.String(), stderr.String())
			}
			if !strings.Contains(stdout.String(), tt.wantOut) {
				t.Errorf("stdout lacks %q:\n%s", tt.wantOut, stdout.String())
			}
			if !strings.Contains(stderr.String(), tt.wantErr) {
				t.Errorf("stderr = %q, want %q", stderr.String(), tt.wantErr)
			}
		})
	}
}

func TestConfigCheckJSON(t *testing.T) {
	home := t.TempDir()
	var stdout, stderr bytes.Buffer
	env := map[string]string{"HOME": home, "SIJILL_ADMIN_TOKEN": "s3cret"}
	code := configCheck([]string{"check", "--json"}, &stdout, &stderr, func(k string) string { return env[k] }, []string{"SIJILL_ADMIN_TOKEN=s3cret"})
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if strings.Contains(stdout.String(), "s3cret") {
		t.Error("config check printed the admin token")
	}
	var got struct {
		OK       bool `json:"ok"`
		Settings []struct {
			Key, Source string
			Value       any
		} `json:"settings"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil || !got.OK || len(got.Settings) == 0 {
		t.Errorf("JSON %s (%v)", stdout.String(), err)
	}
}
