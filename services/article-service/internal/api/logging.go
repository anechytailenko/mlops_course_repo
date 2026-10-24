package api

import (
	"log/slog"
	"net/http"
	"time"
)

// statusRecorder is an http.ResponseWriter that remembers the status code written through it.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

// WriteHeader records the status and passes it on.
func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

// probePaths are logged at debug level: Docker and Kubernetes call them every few seconds.
var probePaths = map[string]bool{"/healthz": true, "/ready": true}

// LogRequests wraps next and writes one log line per request: method, path, status, duration.
// It is a Decorator around the whole mux; probes are logged at debug level, the rest at info.
func LogRequests(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		level := slog.LevelInfo
		if probePaths[r.URL.Path] {
			level = slog.LevelDebug
		}
		log.Log(r.Context(), level, "request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration_ms", time.Since(start).Milliseconds(),
		)
	})
}
