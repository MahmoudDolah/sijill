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
	mux.HandleFunc("GET /sijill/v1/health", func(w http.ResponseWriter, r *http.Request) {
		queued, dropped, failed := proxy.Stats()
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
			"store": st != nil, "queued_writes": queued, "dropped_writes": dropped, "failed_writes": failed,
			"projections": projections,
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
