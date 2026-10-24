package api

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakePinger answers Ping with a fixed error.
type fakePinger struct{ err error }

// Ping returns the fixed error.
func (f fakePinger) Ping(context.Context) error { return f.err }

// probe mounts the probes over db and returns the status of GET path.
func probe(t *testing.T, db Pinger, path string) int {
	t.Helper()
	mux := http.NewServeMux()
	MountHealth(mux, db)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec.Code
}

// TestHealthzIgnoresDatabase checks that liveness is 200 even when the database is down.
func TestHealthzIgnoresDatabase(t *testing.T) {
	if got := probe(t, fakePinger{errors.New("down")}, "/healthz"); got != http.StatusOK {
		t.Fatalf("status %d", got)
	}
}

// TestReadyFollowsDatabase checks that readiness is 200 with the database and 503 without it.
func TestReadyFollowsDatabase(t *testing.T) {
	if got := probe(t, fakePinger{}, "/ready"); got != http.StatusOK {
		t.Fatalf("up: status %d", got)
	}
	if got := probe(t, fakePinger{errors.New("down")}, "/ready"); got != http.StatusServiceUnavailable {
		t.Fatalf("down: status %d", got)
	}
}

// TestLogRequestsWritesStatus checks one log line with method, path and the status written.
func TestLogRequestsWritesStatus(t *testing.T) {
	var out bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&out, nil))
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	LogRequests(log, next).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/articles", nil))
	line := out.String()
	for _, want := range []string{`"method":"POST"`, `"path":"/articles"`, `"status":418`} {
		if !strings.Contains(line, want) {
			t.Fatalf("log %s lacks %s", line, want)
		}
	}
}

// TestLogRequestsQuietsProbes checks that probe requests are below the default info level.
func TestLogRequestsQuietsProbes(t *testing.T) {
	var out bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&out, nil))
	mux := http.NewServeMux()
	MountHealth(mux, fakePinger{})
	LogRequests(log, mux).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/ready", nil))
	if out.Len() != 0 {
		t.Fatalf("probe logged at info: %s", out.String())
	}
}
