package proxy

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGuard(t *testing.T) {
	const token = "s3cret-admin-token"
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	tests := []struct {
		name    string
		opts    GuardOptions
		method  string
		host    string
		headers map[string]string
		want    int
	}{
		{"program on loopback IP", GuardOptions{}, "POST", "127.0.0.1:8787", nil, 200},
		{"program on IPv6 loopback", GuardOptions{}, "POST", "[::1]:8787", nil, 200},
		{"program on a LAN IP", GuardOptions{}, "POST", "192.168.1.20:8787", nil, 200},
		{"localhost", GuardOptions{}, "POST", "localhost:8787", nil, 200},
		{"a .localhost name", GuardOptions{}, "POST", "sijill.localhost:8787", nil, 200},
		{"DNS rebinding: a foreign name", GuardOptions{}, "POST", "evil.example:8787", nil, 421},
		{"rebinding, read too", GuardOptions{}, "GET", "evil.example:8787", nil, 421},
		{"allowed name", GuardOptions{AllowedHosts: []string{"Sijill."}}, "POST", "sijill:8787", nil, 200},
		{"cross-site POST by Sec-Fetch-Site", GuardOptions{}, "POST", "127.0.0.1:8788",
			map[string]string{"Sec-Fetch-Site": "cross-site"}, 403},
		{"another local port is cross-origin too", GuardOptions{}, "POST", "127.0.0.1:8788",
			map[string]string{"Sec-Fetch-Site": "same-site"}, 403},
		{"cross-origin POST by Origin (older browsers)", GuardOptions{}, "POST", "127.0.0.1:8788",
			map[string]string{"Origin": "https://evil.example"}, 403},
		{"cross-site GET is safe", GuardOptions{}, "GET", "127.0.0.1:8788",
			map[string]string{"Sec-Fetch-Site": "cross-site"}, 200},
		{"text/plain body refused", GuardOptions{RequireJSON: true}, "POST", "127.0.0.1:8788",
			map[string]string{"Content-Type": "text/plain;charset=UTF-8"}, 415},
		{"no content type refused", GuardOptions{RequireJSON: true}, "POST", "127.0.0.1:8788", nil, 415},
		{"JSON body", GuardOptions{RequireJSON: true}, "POST", "127.0.0.1:8788",
			map[string]string{"Content-Type": "application/json; charset=utf-8"}, 200},
		{"GET needs no content type", GuardOptions{RequireJSON: true}, "GET", "127.0.0.1:8788", nil, 200},
		{"token missing", GuardOptions{Token: token}, "GET", "127.0.0.1:8788", nil, 401},
		{"token wrong", GuardOptions{Token: token}, "GET", "127.0.0.1:8788",
			map[string]string{"Authorization": "Bearer nope"}, 401},
		{"token right", GuardOptions{Token: token}, "GET", "127.0.0.1:8788",
			map[string]string{"Authorization": "Bearer " + token}, 200},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logs bytes.Buffer
			tt.opts.Logger = slog.New(slog.NewTextHandler(&logs, nil))
			req := httptest.NewRequest(tt.method, "http://"+tt.host+"/sijill/v1/events", strings.NewReader(`{}`))
			req.Host = tt.host
			for k, v := range tt.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			Guard(ok, tt.opts).ServeHTTP(rec, req)
			if rec.Code != tt.want {
				t.Errorf("status %d, want %d (%s)", rec.Code, tt.want, rec.Body)
			}
			if strings.Contains(logs.String(), token) || strings.Contains(logs.String(), "Bearer") {
				t.Errorf("the token or Authorization header was logged: %s", logs.String())
			}
		})
	}
}
