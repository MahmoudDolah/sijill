package proxy

import (
	"crypto/subtle"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"strings"
)

// GuardOptions configures Guard.
type GuardOptions struct {
	// AllowedHosts are host names (without port) accepted in the Host header
	// besides IP literals, localhost and *.localhost, for clients that reach
	// the listener by name (a container network alias, say).
	AllowedHosts []string
	// Token, when set, must arrive as "Authorization: Bearer <token>".
	Token string
	// RequireJSON makes requests with a body (any method but GET, HEAD and
	// OPTIONS) carry Content-Type: application/json.
	RequireJSON bool
	Logger      *slog.Logger
}

// Guard protects a listener that is meant for local programs, not browsers
// (SPEC §8.1.8). A loopback address alone does not keep web pages out: a
// page can POST to 127.0.0.1 with a CORS-simple request (text/plain, no
// preflight), and DNS rebinding can point a page's own name at 127.0.0.1 so
// that even its reads succeed. Guard rejects:
//
//   - a Host header that names neither an IP address, localhost, nor an
//     allowed host (defeats DNS rebinding, which needs a name);
//   - a cross-origin browser request with an unsafe method, as told by
//     Sec-Fetch-Site or Origin (http.CrossOriginProtection);
//   - with RequireJSON, a body that is not application/json, which a page
//     can only send after a CORS preflight that Sijill never approves;
//   - with Token, a request without the bearer token.
//
// Programs (SDKs, curl, the eval harness) send no Sec-Fetch-Site or Origin
// and are unaffected. The token and the Authorization header are never logged.
func Guard(next http.Handler, opts GuardOptions) http.Handler {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	allowed := map[string]bool{}
	for _, h := range opts.AllowedHosts {
		allowed[normalizeHost(h)] = true
	}
	deny := func(w http.ResponseWriter, r *http.Request, status int, msg string) {
		opts.Logger.Warn("request refused", "reason", msg, "method", r.Method, "path", r.URL.Path, "host", r.Host)
		writeJSON(w, status, map[string]any{"error": map[string]string{"code": "forbidden", "message": msg}})
	}

	cop := http.NewCrossOriginProtection()

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !hostAllowed(r.Host, allowed) {
			deny(w, r, http.StatusMisdirectedRequest, "unrecognized Host header; add the name to allowed_hosts to use it")
			return
		}
		if cop.Check(r) != nil {
			deny(w, r, http.StatusForbidden, "cross-origin browser requests are not accepted")
			return
		}
		if opts.Token != "" && !tokenOK(r.Header.Get("Authorization"), opts.Token) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="sijill"`)
			deny(w, r, http.StatusUnauthorized, "missing or wrong bearer token")
			return
		}
		if opts.RequireJSON && hasBody(r.Method) {
			if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
				deny(w, r, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// hostAllowed reports whether a Host header names this machine in a way
// DNS rebinding cannot forge: an IP literal, localhost or a *.localhost
// name (which resolvers keep on loopback), or a configured name. An empty
// Host (HTTP/1.0) is allowed: there is no name to rebind.
func hostAllowed(hostport string, allowed map[string]bool) bool {
	h := normalizeHost(hostport)
	switch {
	case h == "":
		return true
	case net.ParseIP(h) != nil:
		return true
	case h == "localhost" || strings.HasSuffix(h, ".localhost"):
		return true
	}
	return allowed[h]
}

// normalizeHost strips the port and IPv6 brackets, lower-cases, and drops a
// trailing dot.
func normalizeHost(hostport string) string {
	h := hostport
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		h = host
	}
	h = strings.TrimSuffix(strings.TrimPrefix(h, "["), "]")
	return strings.TrimSuffix(strings.ToLower(h), ".")
}

func tokenOK(header, token string) bool {
	got, ok := strings.CutPrefix(header, "Bearer ")
	return ok && subtle.ConstantTimeCompare([]byte(strings.TrimSpace(got)), []byte(token)) == 1
}

func hasBody(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	return true
}
