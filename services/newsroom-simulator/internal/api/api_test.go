package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/humatest"

	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/articleapi"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/corpus"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/jobs"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/replay"
)

// fakeBackend accepts the token "good", answers authErr for any other, and records the token each
// publish job got.
type fakeBackend struct {
	authErr   error
	tokens    []string
	release   chan struct{}
	syncToken string
}

// Authorize accepts "good" and returns authErr otherwise.
func (f *fakeBackend) Authorize(_ context.Context, token string) error {
	if token == "good" {
		return nil
	}
	return f.authErr
}

// PublishAll records the token and returns a task that publishes two articles, waiting for release
// when it is set.
func (f *fakeBackend) PublishAll(token string) jobs.Task {
	f.tokens = append(f.tokens, token)
	return func(ctx context.Context, r *replay.Report) error {
		if f.release != nil {
			<-f.release
		}
		r.Add(replay.Published, "")
		r.Add(replay.Published, "")
		return nil
	}
}

// UpdateCorpus returns a task that writes one day.
func (f *fakeBackend) UpdateCorpus() jobs.Task {
	return func(ctx context.Context, r *replay.Report) error {
		r.Add("days_written", "")
		return nil
	}
}

// SyncOLTP returns a task that creates one draft and records the token it got.
func (f *fakeBackend) SyncOLTP(token string) jobs.Task {
	f.syncToken = token
	return func(ctx context.Context, r *replay.Report) error {
		r.Add("created", "")
		return nil
	}
}

// InitOLTP returns a task that reports one deleted article.
func (f *fakeBackend) InitOLTP(token string) jobs.Task {
	return func(ctx context.Context, r *replay.Report) error {
		r.Add("deleted_articles", "")
		return nil
	}
}

// InitLakehouse returns a task that reports a successful run of lakehouse_init.
func (f *fakeBackend) InitLakehouse() jobs.Task {
	return func(ctx context.Context, r *replay.Report) error {
		r.Add("success", "")
		return nil
	}
}

// Lakehouse reports 37 runs of the CDC DAG, or authErr as an unreachable Airflow.
func (f *fakeBackend) Lakehouse(context.Context) (Lakehouse, error) {
	if f.authErr != nil {
		return Lakehouse{}, f.authErr
	}
	return Lakehouse{AirflowSet: true, Runs: 37, LastRun: &LakehouseRun{RunID: "scheduled__x", State: "success"}}, nil
}

// Status reports a two-day corpus.
func (f *fakeBackend) Status() (Status, error) {
	return Status{Corpus: corpus.State{FirstDay: "2026-07-01", LastDay: "2026-07-02", Days: 2, MissingDays: []string{}}, DVCEnabled: true, DVCVersion: "abc.dir"}, nil
}

// CorpusDays reports 149 days.
func (f *fakeBackend) CorpusDays() (int, error) {
	return 149, nil
}

// setup returns a test API over a fake backend and a real runner.
func setup(t *testing.T, b *fakeBackend) (humatest.TestAPI, *jobs.Runner) {
	t.Helper()
	_, api := humatest.New(t, Config())
	runner := jobs.NewRunner(context.Background(), slog.New(slog.NewTextHandler(io.Discard, nil)), time.Now)
	Register(api, NewServer(b, runner))
	return api, runner
}

// TestHealthIsOpenAndCountsDays: no token is needed and the corpus size is reported.
func TestHealthIsOpenAndCountsDays(t *testing.T) {
	api, _ := setup(t, &fakeBackend{})
	resp := api.Get("/simulator/healthz")
	if resp.Code != 200 || !strings.Contains(resp.Body.String(), `"corpus_days":149`) {
		t.Fatalf("%d %s", resp.Code, resp.Body)
	}
}

// TestPublishAllStartsAJobWithTheCallersToken: 202 with a running or finished job, then the current
// job shows the counts, and the backend got the caller's token.
func TestPublishAllStartsAJobWithTheCallersToken(t *testing.T) {
	b := &fakeBackend{}
	api, runner := setup(t, b)
	if resp := api.Get("/simulator/jobs/current"); resp.Code != 404 {
		t.Fatalf("before: %d", resp.Code)
	}
	resp := api.Post("/simulator/publish-all", "Authorization: Bearer good")
	if resp.Code != http.StatusAccepted || !strings.Contains(resp.Body.String(), `"kind":"publish"`) {
		t.Fatalf("%d %s", resp.Code, resp.Body)
	}
	runner.Wait()
	current := api.Get("/simulator/jobs/current")
	if !strings.Contains(current.Body.String(), `"state":"succeeded"`) || !strings.Contains(current.Body.String(), `"published":2`) {
		t.Fatalf("%s", current.Body)
	}
	if strings.Join(b.tokens, ",") != "good" {
		t.Fatalf("tokens %v", b.tokens)
	}
}

// TestPublishAllRefusals: no or non-bearer token 401; tokens article-service rejects 401 or 403; an
// unreachable article-service 502; a second press while running 409.
func TestPublishAllRefusals(t *testing.T) {
	cases := []struct {
		header  string
		authErr error
		want    int
	}{
		{"", nil, 401},
		{"Authorization: Basic abc", nil, 401},
		{"Authorization: Bearer expired", &articleapi.Error{Status: 401, Detail: "expired"}, 401},
		{"Authorization: Bearer writer", &articleapi.Error{Status: 403, Detail: "forbidden"}, 403},
		{"Authorization: Bearer x", errors.New("article-service unreachable"), 502},
	}
	for _, c := range cases {
		api, _ := setup(t, &fakeBackend{authErr: c.authErr})
		var resp interface{ Result() *http.Response }
		if c.header == "" {
			resp = api.Post("/simulator/publish-all")
		} else {
			resp = api.Post("/simulator/publish-all", c.header)
		}
		if got := resp.Result().StatusCode; got != c.want {
			t.Errorf("%q: %d, want %d", c.header, got, c.want)
		}
	}
	b := &fakeBackend{release: make(chan struct{})}
	api, runner := setup(t, b)
	api.Post("/simulator/publish-all", "Authorization: Bearer good")
	if resp := api.Post("/simulator/publish-all", "Authorization: Bearer good"); resp.Code != 409 {
		t.Fatalf("second press: %d", resp.Code)
	}
	close(b.release)
	runner.Wait()
}

// TestStatusIsOpenAndShowsThePeriod: no token needed; the period and the DVC version are in the answer.
func TestStatusIsOpenAndShowsThePeriod(t *testing.T) {
	api, _ := setup(t, &fakeBackend{})
	resp := api.Get("/simulator/status")
	for _, want := range []string{`"last_day":"2026-07-02"`, `"dvc_version":"abc.dir"`, `"guardian_key_set":false`} {
		if resp.Code != 200 || !strings.Contains(resp.Body.String(), want) {
			t.Fatalf("%d %s: want %s", resp.Code, resp.Body, want)
		}
	}
}

// TestCorpusUpdateNeedsATokenAndRunsAsAJob: without a token 401; with one 202, then the job shows the
// written day; it shares the one-job-at-a-time rule with publish.
func TestCorpusUpdateNeedsATokenAndRunsAsAJob(t *testing.T) {
	b := &fakeBackend{release: make(chan struct{})}
	api, runner := setup(t, b)
	if resp := api.Post("/simulator/corpus/update"); resp.Code != 401 {
		t.Fatalf("no token: %d", resp.Code)
	}
	api.Post("/simulator/publish-all", "Authorization: Bearer good")
	if resp := api.Post("/simulator/corpus/update", "Authorization: Bearer good"); resp.Code != 409 {
		t.Fatalf("while publishing: %d", resp.Code)
	}
	close(b.release)
	runner.Wait()
	if resp := api.Post("/simulator/corpus/update", "Authorization: Bearer good"); resp.Code != 202 || !strings.Contains(resp.Body.String(), `"kind":"update-corpus"`) {
		t.Fatalf("%d %s", resp.Code, resp.Body)
	}
	runner.Wait()
	if current := api.Get("/simulator/jobs/current"); !strings.Contains(current.Body.String(), `"days_written":1`) {
		t.Fatal(current.Body)
	}
}

// TestSyncPassesTheCallersToken: 401 without a token; with one the job runs with that token.
func TestSyncPassesTheCallersToken(t *testing.T) {
	b := &fakeBackend{}
	api, runner := setup(t, b)
	if resp := api.Post("/simulator/oltp/sync"); resp.Code != 401 {
		t.Fatalf("no token: %d", resp.Code)
	}
	if resp := api.Post("/simulator/oltp/sync", "Authorization: Bearer good"); resp.Code != 202 || !strings.Contains(resp.Body.String(), `"kind":"sync-oltp"`) {
		t.Fatalf("%d %s", resp.Code, resp.Body)
	}
	runner.Wait()
	if b.syncToken != "good" || !strings.Contains(api.Get("/simulator/jobs/current").Body.String(), `"created":1`) {
		t.Fatalf("token %q", b.syncToken)
	}
}

// TestBothInitsNeedATokenAndRunAsJobs: 401 without a token, 202 and a job of kind init-oltp or
// init-lakehouse with one.
func TestBothInitsNeedATokenAndRunAsJobs(t *testing.T) {
	api, runner := setup(t, &fakeBackend{})
	for path, kind := range map[string]string{"/simulator/oltp/init": "init-oltp", "/simulator/lakehouse/init": "init-lakehouse"} {
		if resp := api.Post(path); resp.Code != 401 {
			t.Fatalf("%s no token: %d", path, resp.Code)
		}
		if resp := api.Post(path, "Authorization: Bearer good"); resp.Code != 202 || !strings.Contains(resp.Body.String(), `"kind":"`+kind+`"`) {
			t.Fatalf("%s %d %s", path, resp.Code, resp.Body)
		}
		runner.Wait()
	}
}

// TestLakehouseStatusIsOpenAndMapsAirflowErrorsTo502: no token needed; an Airflow error is 502.
func TestLakehouseStatusIsOpenAndMapsAirflowErrorsTo502(t *testing.T) {
	api, _ := setup(t, &fakeBackend{})
	if resp := api.Get("/simulator/lakehouse/status"); resp.Code != 200 || !strings.Contains(resp.Body.String(), `"runs":37`) {
		t.Fatalf("%d %s", resp.Code, resp.Body)
	}
	down, _ := setup(t, &fakeBackend{authErr: errors.New("airflow down")})
	if resp := down.Get("/simulator/lakehouse/status"); resp.Code != 502 {
		t.Fatalf("%d", resp.Code)
	}
}

// TestCommittedSpecIsCurrent fails when api/openapi.yaml differs from the code: run make openapi.
func TestCommittedSpecIsCurrent(t *testing.T) {
	committed, err := os.ReadFile(filepath.Join("..", "..", "api", "openapi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	spec, err := Spec()
	if err != nil {
		t.Fatal(err)
	}
	if string(committed) != string(spec) {
		t.Fatal("api/openapi.yaml is stale: run make openapi")
	}
}
