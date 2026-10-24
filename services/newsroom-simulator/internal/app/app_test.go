package app

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/corpus"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/guardian"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/replay"
)

// oneDayAPI answers every day with one page of one article, or with err from call number errOn on.
type oneDayAPI struct {
	calls int
	err   error
	errOn int
}

// Search returns one page or the prepared error.
func (f *oneDayAPI) Search(_ context.Context, params url.Values) (guardian.Page, error) {
	f.calls++
	if f.err != nil && f.calls >= f.errOn {
		return guardian.Page{}, f.err
	}
	n, _ := strconv.Atoi(params.Get("page"))
	day := params.Get("from-date")
	return guardian.Page{Raw: []byte(`{"response":{"status":"ok"}}`), Total: 1, Pages: 1, CurrentPage: n, Results: []guardian.Result{{WebPublicationDate: day + "T08:00:00Z"}}}, nil
}

// fakeDVC records commits and pulls; pull writes days into the corpus through fill.
type fakeDVC struct {
	commits, pulls int
	err            error
	fill           func()
}

// Pull runs fill, as dvc pull would restore the files.
func (f *fakeDVC) Pull(context.Context) error {
	f.pulls++
	if f.fill != nil {
		f.fill()
	}
	return f.err
}

// Commit counts the call.
func (f *fakeDVC) Commit(context.Context) (string, error) {
	f.commits++
	return "new.dir", f.err
}

// Version returns a fixed md5.
func (f *fakeDVC) Version() (string, error) {
	return "new.dir", nil
}

// today is 4 July 2026: the update asks for 1 to 3 July.
var today = time.Date(2026, 7, 4, 9, 0, 0, 0, time.UTC)

// backend returns a backend over an empty corpus with the given Guardian and DVC fakes.
func backend(t *testing.T, g corpus.Searcher, d VersionControl) (*Backend, string) {
	t.Helper()
	root := t.TempDir()
	return NewBackend(Options{Corpus: corpus.NewReader(root), Guardian: g, DVC: d, MaxCalls: 10, Now: func() time.Time { return today }}), root
}

// run executes a task and returns its counts and error.
func run(task func(context.Context, *replay.Report) error) (replay.Summary, error) {
	report := &replay.Report{}
	err := task(context.Background(), report)
	return report.Snapshot(), err
}

// TestUpdateDownloadsMissingDaysThenPushesOnce: three days, three calls, one DVC commit; a second
// press asks nothing and commits nothing.
func TestUpdateDownloadsMissingDaysThenPushesOnce(t *testing.T) {
	api, d := &oneDayAPI{}, &fakeDVC{}
	b, _ := backend(t, api, d)
	s, err := run(b.UpdateCorpus())
	if err != nil || s.String() != "api_calls 3, days_written 3, dvc_pushed 1" || d.commits != 1 {
		t.Fatalf("%s %v commits %d", s, err, d.commits)
	}
	s, err = run(b.UpdateCorpus())
	if err != nil || s.String() != "api_calls 0, days_present 3" || d.commits != 1 {
		t.Fatalf("again: %s %v commits %d", s, err, d.commits)
	}
	status, _ := b.Status()
	if status.Corpus.LastDay != "2026-07-03" || status.DVCVersion != "new.dir" || !status.GuardianKeySet || !status.DVCEnabled {
		t.Fatalf("%+v", status)
	}
}

// TestUpdateWithoutKeyOrDVCSaysWhatIsMissing: no key fails at once; without DVC the days are written
// and the job says how to version them.
func TestUpdateWithoutKeyOrDVCSaysWhatIsMissing(t *testing.T) {
	b, _ := backend(t, nil, nil)
	if _, err := run(b.UpdateCorpus()); !errors.Is(err, ErrNoGuardianKey) {
		t.Fatalf("err %v", err)
	}
	b, _ = backend(t, &oneDayAPI{}, nil)
	s, err := run(b.UpdateCorpus())
	if err != nil || s.Counts[DVCSkipped] != 1 || len(s.Errors) != 1 {
		t.Fatalf("%+v %v", s, err)
	}
}

// TestQuotaFailsTheJobButKeepsAndPushesTheDaysBefore: day 1 is written and pushed, then the quota
// ends the job with an error a person can act on.
func TestQuotaFailsTheJobButKeepsAndPushesTheDaysBefore(t *testing.T) {
	d := &fakeDVC{}
	b, _ := backend(t, &oneDayAPI{err: guardian.ErrQuota, errOn: 2}, d)
	s, err := run(b.UpdateCorpus())
	if err == nil || s.Counts[corpus.DayWritten] != 1 || s.Counts[Stopped] != 1 || d.commits != 1 {
		t.Fatalf("%+v %v commits %d", s, err, d.commits)
	}
}

// TestPullOnlyWhenTheCorpusIsEmptyAndDVCIsOn: an empty corpus with DVC gets a pull task; without DVC
// or with days present there is none.
func TestPullOnlyWhenTheCorpusIsEmptyAndDVCIsOn(t *testing.T) {
	if _, ok := NewBackend(Options{Corpus: corpus.NewReader(t.TempDir())}).PullIfEmpty(); ok {
		t.Fatal("pull without DVC")
	}
	d := &fakeDVC{}
	b, root := backend(t, &oneDayAPI{}, d)
	d.fill = func() {
		corpus.NewUpdater(&oneDayAPI{}, root, 10, func() time.Time { return today }).Run(context.Background(), nil, func(string) {})
	}
	task, ok := b.PullIfEmpty()
	if !ok {
		t.Fatal("no pull for an empty corpus")
	}
	if s, err := run(task); err != nil || s.Counts[DVCPulled] != 3 {
		t.Fatalf("%+v %v", s, err)
	}
	if _, ok := b.PullIfEmpty(); ok {
		t.Fatal("pull for a full corpus")
	}
}
