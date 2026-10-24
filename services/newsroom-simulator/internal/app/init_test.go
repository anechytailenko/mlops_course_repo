package app

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/airflow"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/corpus"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/corpus/corpustest"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/replay"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/sections"
)

// fakeNewsroom answers POST /admin/reset with resetStatus and every POST /articles with 201,
// recording the request lines in order.
type fakeNewsroom struct {
	mu          sync.Mutex
	lines       []string
	resetStatus int
}

// ServeHTTP records the request and answers it.
func (f *fakeNewsroom) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	io.Copy(io.Discard, r.Body)
	f.mu.Lock()
	f.lines = append(f.lines, r.Method+" "+r.URL.Path)
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/admin/reset":
		w.WriteHeader(f.resetStatus)
		if f.resetStatus == http.StatusOK {
			io.WriteString(w, `{"articles":52,"writers":7}`)
		} else {
			io.WriteString(w, `{"detail":"reset is disabled: set ALLOW_RESET=true"}`)
		}
	default:
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{}`)
	}
}

// initBackend returns a backend over the fixture day and a fake article-service.
func initBackend(t *testing.T, f *fakeNewsroom) *Backend {
	t.Helper()
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	root := t.TempDir()
	corpustest.Write(t, root, corpustest.Day, true, corpustest.Results(t))
	m, err := sections.Load(corpustest.SectionMap())
	if err != nil {
		t.Fatal(err)
	}
	return NewBackend(Options{NewsroomURL: server.URL, Corpus: corpus.NewReader(root), Sections: m, Now: time.Now})
}

// TestInitResetsFirstThenCreatesTheDrafts: the reset comes before any draft, its counts are in the
// report, then the two in-scope articles are created.
func TestInitResetsFirstThenCreatesTheDrafts(t *testing.T) {
	f := &fakeNewsroom{resetStatus: http.StatusOK}
	report := &replay.Report{}
	if err := initBackend(t, f).InitOLTP("tok")(context.Background(), report); err != nil {
		t.Fatal(err)
	}
	if got := report.Snapshot().String(); got != "created 2, deleted_articles 52, deleted_writers 7, out_of_scope 1" {
		t.Fatal(got)
	}
	if f.lines[0] != "POST /admin/reset" || len(f.lines) != 3 {
		t.Fatal(f.lines)
	}
}

// TestInitStopsWhenTheResetIsOff: a 403 from article-service fails the job and no draft is sent.
func TestInitStopsWhenTheResetIsOff(t *testing.T) {
	f := &fakeNewsroom{resetStatus: http.StatusForbidden}
	err := initBackend(t, f).InitOLTP("tok")(context.Background(), &replay.Report{})
	if err == nil || !strings.Contains(err.Error(), "ALLOW_RESET") || len(f.lines) != 1 {
		t.Fatalf("%v %v", err, f.lines)
	}
}

// fakeLakehouseAirflow answers like Airflow for the run of lakehouse_init, which ends in final.
type fakeLakehouseAirflow struct {
	mu    sync.Mutex
	lines []string
	final string
}

// ServeHTTP records the request line and answers it.
func (f *fakeLakehouseAirflow) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	io.Copy(io.Discard, r.Body)
	f.mu.Lock()
	f.lines = append(f.lines, r.Method+" "+r.URL.Path)
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.URL.Path == "/auth/token":
		io.WriteString(w, `{"access_token":"tok"}`)
	case r.Method == http.MethodPost:
		io.WriteString(w, `{"dag_id":"lakehouse_init","dag_run_id":"manual__1","state":"queued"}`)
	case r.Method == http.MethodGet:
		io.WriteString(w, `{"dag_id":"lakehouse_init","dag_run_id":"manual__1","state":"`+f.final+`"}`)
	default:
		io.WriteString(w, `{}`)
	}
}

// lakehouseBackend returns a backend over a fake Airflow whose run ends in final.
func lakehouseBackend(t *testing.T, final string, allowReset bool) (*Backend, *fakeLakehouseAirflow) {
	t.Helper()
	f := &fakeLakehouseAirflow{final: final}
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	LakehousePoll = time.Millisecond
	return NewBackend(Options{Airflow: airflow.New(server.URL, "admin", "x", server.Client()), AllowReset: allowReset}), f
}

// TestInitLakehouseUnpausesTriggersAndFollowsTheRun: login, unpause, trigger, poll; success ends the job.
func TestInitLakehouseUnpausesTriggersAndFollowsTheRun(t *testing.T) {
	b, f := lakehouseBackend(t, "success", true)
	report := &replay.Report{}
	if err := b.InitLakehouse()(context.Background(), report); err != nil {
		t.Fatal(err)
	}
	want := "POST /auth/token,PATCH /api/v2/dags/lakehouse_init,POST /api/v2/dags/lakehouse_init/dagRuns,GET /api/v2/dags/lakehouse_init/dagRuns/manual__1"
	if got := strings.Join(f.lines, ","); got != want || report.Snapshot().String() != "lakehouse_init_run 1, success 1" {
		t.Fatalf("%s / %s", got, report.Snapshot())
	}
}

// TestInitLakehouseFailsOnAFailedRunWithoutResetOrWithoutAirflow: a failed run, ALLOW_RESET off and
// no Airflow password each fail the job; the last two call nothing.
func TestInitLakehouseFailsOnAFailedRunWithoutResetOrWithoutAirflow(t *testing.T) {
	failed, _ := lakehouseBackend(t, "failed", true)
	if err := failed.InitLakehouse()(context.Background(), &replay.Report{}); err == nil || !strings.Contains(err.Error(), "failed") {
		t.Fatal(err)
	}
	off, f := lakehouseBackend(t, "success", false)
	if err := off.InitLakehouse()(context.Background(), &replay.Report{}); err != ErrResetOff || len(f.lines) != 0 {
		t.Fatal(err, f.lines)
	}
	none := NewBackend(Options{AllowReset: true})
	if err := none.InitLakehouse()(context.Background(), &replay.Report{}); err != ErrNoAirflow {
		t.Fatal(err)
	}
}
