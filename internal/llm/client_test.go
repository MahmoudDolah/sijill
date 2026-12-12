package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestChat(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		want    string
		wantErr string
	}{
		{"ok", 200, `{"choices":[{"message":{"content":"hi"}}]}`, "hi", ""},
		{"http error", 500, `{"error":"boom"}`, "", "HTTP 500"},
		{"no choices", 200, `{"choices":[]}`, "", "no choices"},
		{"not json", 200, `<html>`, "", "decoding"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/chat/completions" {
					t.Errorf("path %s", r.URL.Path)
				}
				_ = json.NewDecoder(r.Body).Decode(&got)
				w.WriteHeader(tt.status)
				fmt.Fprint(w, tt.body)
			}))
			defer srv.Close()
			out, err := New(srv.URL+"/v1/", nil).Chat(context.Background(), Request{
				Model: "m", MaxTokens: 10, JSON: true, Messages: []Message{{Role: "user", Content: "x"}},
			})
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || out != tt.want {
				t.Fatalf("got %q, %v", out, err)
			}
			b, _ := json.Marshal(got)
			if want := `{"max_tokens":10,"messages":[{"content":"x","role":"user"}],"model":"m","response_format":{"type":"json_object"},"temperature":0}`; string(b) != want {
				t.Errorf("request %s", b)
			}
		})
	}
}
