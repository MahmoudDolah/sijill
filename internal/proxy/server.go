// Package proxy is the OpenAI-compatible proxy of SPEC §8.1: it forwards
// chat requests to an upstream model server, records the conversation,
// injects the memory tools and L0 facts, and runs the memory tool loop.
// Streamed requests (§8.1.7) get the same memory, in one client stream.
package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/MahmoudDolah/sijill/internal/store"
	"github.com/MahmoudDolah/sijill/internal/tools"
)

// SessionHeader names a session explicitly (§8.1.2).
const SessionHeader = "X-Sijill-Session"

// maxBody caps a chat request or upstream response read into memory.
const maxBody = 64 << 20

// Store is what the proxy needs from the event store.
type Store interface {
	Append(ctx context.Context, events []store.Event) ([]store.AppendResult, error)
	GetEvent(ctx context.Context, eventID string) (store.Event, error)
	GetSession(ctx context.Context, sessionID string) (store.SessionRef, error)
	Facts(ctx context.Context, n int) ([]store.Fact, error)
	LoadChains(ctx context.Context) ([]store.Chain, error)
	Record(ctx context.Context, events []store.LinkedEvent, chains []store.ChainUpdate) ([]store.AppendResult, error)
}

// Tools runs memory tools; *tools.Tools implements it.
type Tools interface {
	Call(ctx context.Context, name string, input json.RawMessage, budget tools.Budget) json.RawMessage
	Definitions() []tools.Definition
}

// Options configures a Server.
type Options struct {
	Upstream    string // base URL ending in /v1, e.g. http://127.0.0.1:11434/v1
	InjectTools bool
	InjectL0    bool
	L0MaxTokens int
	Budget      tools.Limits
	QueueSize   int
	Client      *http.Client     // defaults to a client with no overall timeout
	Now         func() time.Time // defaults to time.Now
	Logger      *slog.Logger
}

// Server is the proxy. A nil store makes it a plain pass-through (fail
// open, I4).
type Server struct {
	opts     Options
	upstream *url.URL
	st       Store
	tools    Tools
	memory   map[string]bool // memory tool names
	toolDefs []json.RawMessage
	chains   *chains
	rec      *recorder
	diverged atomic.Int64 // requests whose history diverged from their session's chain (§8.1.3)
	log      *slog.Logger
	pass     *httputil.ReverseProxy
}

// New builds a Server and loads persisted session chains. st and tl may
// both be nil to run without memory.
func New(ctx context.Context, st Store, tl Tools, opts Options) (*Server, error) {
	u, err := url.Parse(strings.TrimRight(opts.Upstream, "/"))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("proxy upstream %q is not an absolute URL", opts.Upstream)
	}
	if opts.Client == nil {
		opts.Client = &http.Client{}
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.QueueSize < 1 {
		opts.QueueSize = 1024
	}
	s := &Server{opts: opts, upstream: u, st: st, tools: tl, chains: newChains(), log: opts.Logger, memory: map[string]bool{}}
	s.pass = &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL = s.upstreamURL(r.In.URL)
			r.Out.Host = u.Host
			r.Out.Header.Del(SessionHeader)
		},
		ErrorLog: slog.NewLogLogger(opts.Logger.Handler(), slog.LevelError),
	}
	if st == nil || tl == nil {
		s.st, s.tools = nil, nil
		return s, nil
	}
	for _, d := range tl.Definitions() {
		s.memory[d.Name] = true
	}
	s.toolDefs = openAITools(tl.Definitions())
	persisted, err := st.LoadChains(ctx)
	if err != nil {
		opts.Logger.Error("loading session chains failed; sessions start fresh", "err", err)
	}
	s.chains.load(persisted)
	s.rec = newRecorder(st, opts.QueueSize, opts.Logger, s.chains.forget)
	return s, nil
}

// Close drains the recording queue.
func (s *Server) Close(ctx context.Context) error {
	if s.rec == nil {
		return nil
	}
	return s.rec.close(ctx)
}

// Flush waits until all recording queued so far is written.
func (s *Server) Flush(ctx context.Context) error {
	if s.rec == nil {
		return nil
	}
	return s.rec.flush(ctx)
}

// Stats are the proxy's recording counters, reported by the admin API's
// health endpoint (§8.1.8).
type Stats struct {
	QueuedWrites  int64 `json:"queued_writes"`
	DroppedWrites int64 `json:"dropped_writes"`
	FailedWrites  int64 `json:"failed_writes"`
	Divergences   int64 `json:"divergences"`
}

// Stats reports the recording counters.
func (s *Server) Stats() Stats {
	st := Stats{Divergences: s.diverged.Load()}
	if s.rec != nil {
		st.QueuedWrites, st.DroppedWrites, st.FailedWrites = int64(len(s.rec.ch)), s.rec.dropped.Load(), s.rec.failed.Load()
	}
	return st
}

// upstreamURL maps /v1/<rest> on the proxy to <upstream>/<rest>.
func (s *Server) upstreamURL(in *url.URL) *url.URL {
	out := *s.upstream
	out.Path = s.upstream.Path + strings.TrimPrefix(in.Path, "/v1")
	out.RawQuery = in.RawQuery
	return &out
}

// Handler serves the OpenAI-compatible API (§8.1.1).
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", s.chat)
	mux.Handle("/v1/", s.pass) // everything else under /v1/ passes through, unrecorded
	return mux
}

// chat handles one chat completion.
func (s *Server) chat(w http.ResponseWriter, r *http.Request) {
	received := s.opts.Now()
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || len(body) > maxBody {
		http.Error(w, "request body too large or unreadable", http.StatusRequestEntityTooLarge)
		return
	}
	var req map[string]json.RawMessage
	if s.st == nil || json.Unmarshal(body, &req) != nil {
		s.forwardRaw(w, r, body) // no memory, or not JSON: let upstream answer
		return
	}
	var stream bool
	var n int
	_ = json.Unmarshal(req["stream"], &stream)
	_ = json.Unmarshal(req["n"], &n)
	if stream && n > 1 {
		s.forwardRaw(w, r, body) // several streamed choices: forwarded unrecorded (§8.1.7 rule 9)
		return
	}
	msgs, err := parseMessages(req["messages"])
	if err != nil {
		s.forwardRaw(w, r, body)
		return
	}

	t := &turn{s: s, r: r, req: req, body: body, msgs: msgs, received: received}
	t.identify()
	defer t.commit()
	t.recordRequest()
	if stream {
		t.runStream(w)
		return
	}
	t.run(w)
}

// forwardRaw sends the client's bytes upstream unchanged and copies the
// response back (fail open).
func (s *Server) forwardRaw(w http.ResponseWriter, r *http.Request, body []byte) {
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	s.pass.ServeHTTP(w, r)
}

// reply is an upstream response, read in full and closed.
type reply struct {
	status int
	header http.Header
	body   []byte
}

// post sends a chat request upstream with the client's headers and returns
// the response with its body read.
func (s *Server) post(ctx context.Context, in *http.Request, body []byte) (reply, error) {
	resp, err := s.open(ctx, in, body)
	if err != nil {
		return reply{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return reply{}, err
	}
	return reply{status: resp.StatusCode, header: resp.Header, body: data}, nil
}

// open sends a chat request upstream with the client's headers. The caller
// reads and closes the body.
func (s *Server) open(ctx context.Context, in *http.Request, body []byte) (*http.Response, error) {
	// The host is the configured upstream; only the path comes from the client.
	out, err := http.NewRequestWithContext(ctx, http.MethodPost, s.upstreamURL(in.URL).String(), bytes.NewReader(body)) //nolint:gosec // G704: fixed upstream host
	if err != nil {
		return nil, err
	}
	for k, v := range in.Header {
		switch http.CanonicalHeaderKey(k) {
		case SessionHeader, "Content-Length", "Accept-Encoding", "Connection", "Keep-Alive", "Te", "Trailer",
			"Transfer-Encoding", "Upgrade", "Proxy-Connection":
			continue // hop-by-hop, ours, or would stop the transport from decompressing for us
		}
		out.Header[k] = v // Authorization passes upstream unchanged and is never logged or recorded
	}
	out.Header.Set("Content-Type", "application/json")
	return s.opts.Client.Do(out) //nolint:gosec // G704: fixed upstream host
}

func writeResponse(w http.ResponseWriter, rep reply) {
	for _, k := range []string{"Content-Type", "X-Request-Id", "Openai-Processing-Ms"} {
		if v := rep.header.Get(k); v != "" {
			w.Header().Set(k, v)
		}
	}
	w.WriteHeader(rep.status)
	_, _ = w.Write(rep.body)
}

// errFailOpen ends the memory path: the request is redone as the client sent it.
var errFailOpen = errors.New("memory unavailable")
