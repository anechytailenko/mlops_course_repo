package airflow

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeAirflow answers the calls of the client and records them; the run goes queued → running →
// success over three reads.
type fakeAirflow struct {
	mu    sync.Mutex
	lines []string
	reads int
}

// ServeHTTP records "METHOD path auth" and answers like Airflow 3.
func (f *fakeAirflow) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lines = append(f.lines, r.Method+" "+r.URL.RequestURI()+" "+r.Header.Get("Authorization")+" "+string(body))
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.URL.Path == "/auth/token":
		io.WriteString(w, `{"access_token":"tok"}`)
	case r.Method == http.MethodPost:
		io.WriteString(w, `{"dag_id":"lakehouse_init","dag_run_id":"manual__1","state":"queued"}`)
	case strings.HasSuffix(r.URL.Path, "/dagRuns/manual__1"):
		f.reads++
		state := map[int]string{1: "queued", 2: "running"}[f.reads]
		if state == "" {
			state = "success"
		}
		json.NewEncoder(w).Encode(Run{DagID: "lakehouse_init", RunID: "manual__1", State: state})
	case strings.HasSuffix(r.URL.Path, "/dagRuns"):
		io.WriteString(w, `{"dag_runs":[{"dag_id":"newsroom_cdc_hourly","dag_run_id":"scheduled__2","state":"success","data_interval_end":"2026-11-30T12:00:00Z"}],"total_entries":37}`)
	case r.Method == http.MethodGet:
		io.WriteString(w, `{"is_paused":true}`)
	default:
		io.WriteString(w, `{}`)
	}
}

// TestTriggerAndWait: login once, unpause, trigger, then poll until success; only the token
// request carries the password.
func TestTriggerAndWait(t *testing.T) {
	f := &fakeAirflow{}
	server := httptest.NewServer(f)
	defer server.Close()
	ctx := context.Background()
	s, err := New(server.URL, "admin", "s3cret", server.Client()).Login(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Unpause(ctx, "lakehouse_init"); err != nil {
		t.Fatal(err)
	}
	run, err := s.Trigger(ctx, "lakehouse_init")
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	done, err := s.Wait(ctx, run, time.Millisecond, func(r Run) { seen = append(seen, r.State) })
	if err != nil || done.State != "success" || strings.Join(seen, ",") != "queued,running,success" {
		t.Fatalf("%v %+v %v", err, done, seen)
	}
	for _, line := range f.lines[1:] {
		if strings.Contains(line, "s3cret") || !strings.Contains(line, "Bearer tok") {
			t.Fatal(line)
		}
	}
	if !strings.Contains(f.lines[1], `PATCH /api/v2/dags/lakehouse_init Bearer tok {"is_paused":false}`) {
		t.Fatal(f.lines[1])
	}
}

// TestLatestAndPaused read the lakehouse line: the latest run with its interval and the run count.
func TestLatestAndPaused(t *testing.T) {
	server := httptest.NewServer(&fakeAirflow{})
	defer server.Close()
	ctx := context.Background()
	s, _ := New(server.URL, "admin", "x", server.Client()).Login(ctx)
	run, total, ok, err := s.Latest(ctx, "newsroom_cdc_hourly")
	if err != nil || !ok || total != 37 || run.DataIntervalEnd != "2026-11-30T12:00:00Z" {
		t.Fatalf("%v %+v %d", err, run, total)
	}
	if paused, err := s.Paused(ctx, "newsroom_cdc_hourly"); err != nil || !paused {
		t.Fatal(paused, err)
	}
}

// TestAnErrorNamesTheStatusNotThePassword: a 401 of the token call is an error without the password.
func TestAnErrorNamesTheStatusNotThePassword(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"detail":"Invalid credentials"}`)
	}))
	defer server.Close()
	_, err := New(server.URL, "admin", "s3cret", server.Client()).Login(context.Background())
	if err == nil || !strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "s3cret") {
		t.Fatal(err)
	}
}
