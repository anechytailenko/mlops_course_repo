package api

import (
	"context"
	"log/slog"
	"net/http"
	"time"
)

// Pinger checks that a dependency answers; *pgxpool.Pool implements it.
type Pinger interface {
	Ping(ctx context.Context) error
}

// readyTimeout bounds the database ping of /ready, so a hung database fails the probe quickly.
const readyTimeout = 2 * time.Second

// MountHealth adds the probes outside the OpenAPI contract: GET /healthz is 200 while the process
// runs (liveness); GET /ready is 200 if db answers a ping and 503 otherwise (readiness, design 6.2).
func MountHealth(mux *http.ServeMux, db Pinger) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeProbe(w, http.StatusOK, "ok")
	})
	mux.HandleFunc("GET /ready", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), readyTimeout)
		defer cancel()
		if err := db.Ping(ctx); err != nil {
			slog.WarnContext(r.Context(), "not ready", "err", err)
			writeProbe(w, http.StatusServiceUnavailable, "database unavailable")
			return
		}
		writeProbe(w, http.StatusOK, "ready")
	})
}

// writeProbe writes a plain-text probe answer with the given status.
func writeProbe(w http.ResponseWriter, status int, text string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(text + "\n"))
}
