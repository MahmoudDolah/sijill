package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/MahmoudDolah/sijill/internal/store"
)

// Ingester is the store side of the admin API.
type Ingester interface {
	ParseEvents(data []byte) ([]store.Event, error)
	Append(ctx context.Context, events []store.Event) ([]store.AppendResult, error)
	Projections(ctx context.Context) ([]store.ProjectionStatus, error)
	Redact(ctx context.Context, req store.RedactRequest) (store.RedactResult, error)
}

// AdminHandler serves /sijill/v1/* (SPEC §7.1, §8.1.8). It belongs on its
// own loopback listener, never on the proxy's. st may be nil when the
// store is unavailable.
func AdminHandler(st Ingester, proxy *Server) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /sijill/v1/events", func(w http.ResponseWriter, r *http.Request) {
		if st == nil {
			adminError(w, http.StatusServiceUnavailable, "unavailable", "store unavailable")
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
		if err != nil || len(body) > maxBody {
			adminError(w, http.StatusRequestEntityTooLarge, "invalid_argument", "body too large or unreadable")
			return
		}
		var in struct {
			Events json.RawMessage `json:"events"`
		}
		if err := json.Unmarshal(body, &in); err != nil || len(in.Events) == 0 {
			adminError(w, http.StatusBadRequest, "invalid_argument", `body must be {"events": [...]}`)
			return
		}
		evs, err := st.ParseEvents(in.Events)
		if err == nil {
			var res []store.AppendResult
			if res, err = st.Append(r.Context(), evs); err == nil {
				writeJSON(w, http.StatusOK, map[string]any{"results": res})
				return
			}
		}
		switch {
		case errors.Is(err, store.ErrInvalidArgument):
			adminError(w, http.StatusBadRequest, "invalid_argument", err.Error())
		case store.Unavailable(err):
			adminError(w, http.StatusServiceUnavailable, "unavailable", "store unavailable")
		default:
			adminError(w, http.StatusInternalServerError, "internal", "append failed")
		}
	})
	// Redaction (§11.2): {"target": {...}, "reason": "...", "dry_run": true}.
	// Never reachable by a model: it is on the admin listener only (I2).
	mux.HandleFunc("POST /sijill/v1/redact", func(w http.ResponseWriter, r *http.Request) {
		if st == nil {
			adminError(w, http.StatusServiceUnavailable, "unavailable", "store unavailable")
			return
		}
		var in struct {
			Target store.RedactTarget `json:"target"`
			Reason string             `json:"reason"`
			DryRun bool               `json:"dry_run"`
		}
		dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
		dec.DisallowUnknownFields() // a misspelled selector must not widen or drop a target silently
		if err := dec.Decode(&in); err != nil {
			adminError(w, http.StatusBadRequest, "invalid_argument",
				`body must be {"target": {"event_ids", "session_id", "before", "after"}, "reason", "dry_run"}`)
			return
		}
		res, err := st.Redact(r.Context(), store.RedactRequest{Target: in.Target, Reason: in.Reason, Adapter: "admin-api", DryRun: in.DryRun})
		switch {
		case err == nil:
			writeJSON(w, http.StatusOK, res)
		case errors.Is(err, store.ErrInvalidArgument):
			adminError(w, http.StatusBadRequest, "invalid_argument", err.Error())
		case errors.Is(err, store.ErrNotFound):
			adminError(w, http.StatusNotFound, "not_found", err.Error())
		case store.Unavailable(err):
			adminError(w, http.StatusServiceUnavailable, "unavailable", "store unavailable")
		default:
			adminError(w, http.StatusInternalServerError, "internal", "redaction failed")
		}
	})
	mux.HandleFunc("GET /sijill/v1/health", func(w http.ResponseWriter, r *http.Request) {
		stats := proxy.Stats()
		projections := []store.ProjectionStatus{}
		if st != nil {
			ps, err := st.Projections(r.Context())
			if err != nil {
				adminError(w, http.StatusServiceUnavailable, "unavailable", "store unavailable")
				return
			}
			projections = append(projections, ps...)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"store": st != nil, "queued_writes": stats.QueuedWrites, "dropped_writes": stats.DroppedWrites,
			"failed_writes": stats.FailedWrites, "divergences": stats.Divergences, "projections": projections,
		})
	})
	return mux
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func adminError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": msg}})
}
