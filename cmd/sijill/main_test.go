package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/MahmoudDolah/sijill"
)

func TestUsage(t *testing.T) {
	tests := []struct {
		name     string
		args     []string
		wantCode int
		wantOut  string // substring of stdout
		wantErr  string // substring of stderr
	}{
		{"no args", nil, exitUsage, "", "usage: sijill"},
		{"help", []string{"help"}, exitOK, "usage: sijill", ""},
		{"--help", []string{"--help"}, exitOK, "doctor", ""},
		{"version", []string{"version"}, exitOK, "sijill " + sijill.Version + " (go", ""},
		{"unknown", []string{"frobnicate"}, exitUsage, "", `unknown command "frobnicate"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := run(context.Background(), tt.args, &stdout, &stderr); code != tt.wantCode {
				t.Errorf("exit code = %d, want %d", code, tt.wantCode)
			}
			if !strings.Contains(stdout.String(), tt.wantOut) {
				t.Errorf("stdout = %q, want %q", stdout.String(), tt.wantOut)
			}
			if !strings.Contains(stderr.String(), tt.wantErr) {
				t.Errorf("stderr = %q, want %q", stderr.String(), tt.wantErr)
			}
		})
	}
}

func TestSkill(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"skill"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if stdout.String() != sijill.Skill || !strings.HasPrefix(stdout.String(), "---\nname: sijill-memory") {
		t.Errorf("sijill skill printed %.80q", stdout.String())
	}
}
