package replay

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/articleapi"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/corpus"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/corpus/corpustest"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/sections"
)

// fakeAPI keeps drafts in creation order and published sections, and answers like article-service.
// publishErr, when set, decides the error of a publication.
type fakeAPI struct {
	order      []string
	drafts     map[string]articleapi.Draft
	published  map[string]string
	at         map[string]*time.Time
	suggest    string
	publishErr func(id string) error
	createErr  error
}

// newFake returns an empty fake whose drafts all carry the suggestion suggest.
func newFake(suggest string) *fakeAPI {
	return &fakeAPI{drafts: map[string]articleapi.Draft{}, published: map[string]string{}, at: map[string]*time.Time{}, suggest: suggest}
}

// Create stores a new draft; an existing id answers created false.
func (f *fakeAPI) Create(_ context.Context, d articleapi.Draft) (bool, error) {
	if f.createErr != nil {
		return false, f.createErr
	}
	if _, ok := f.drafts[d.ID]; ok {
		return false, nil
	}
	f.order = append(f.order, d.ID)
	f.drafts[d.ID] = d
	return true, nil
}

// List returns up to limit drafts that are not published, in creation order.
func (f *fakeAPI) List(_ context.Context, _ string, limit int) ([]articleapi.Article, error) {
	var out []articleapi.Article
	for _, id := range f.order {
		if _, done := f.published[id]; !done && len(out) < limit {
			out = append(out, articleapi.Article{ID: id, Status: "draft", SuggestedSection: f.suggest})
		}
	}
	return out, nil
}

// Publish publishes a stored draft once; 409 for a second publication.
func (f *fakeAPI) Publish(_ context.Context, id, section string, at *time.Time) error {
	if f.publishErr != nil {
		if err := f.publishErr(id); err != nil {
			return err
		}
	}
	if _, done := f.published[id]; done {
		return &articleapi.Error{Status: 409, Detail: "invalid transition"}
	}
	f.published[id], f.at[id] = section, at
	return nil
}

// fixture returns a simulator over the fixture day, the fake API and the answer key.
func fixture(t *testing.T, api *fakeAPI) (*Simulator, *corpus.Index) {
	t.Helper()
	root := t.TempDir()
	corpustest.Write(t, root, corpustest.Day, true, corpustest.Results(t))
	reader := corpus.NewReader(root)
	m, err := sections.Load(corpustest.SectionMap())
	if err != nil {
		t.Fatal(err)
	}
	index, err := corpus.BuildIndex(reader)
	if err != nil {
		t.Fatal(err)
	}
	return New(api, reader, m), index
}

// counts runs f on a fresh report and returns its counts as "name n, …".
func counts(t *testing.T, f func(*Report) error) string {
	t.Helper()
	report := &Report{}
	if err := f(report); err != nil {
		t.Fatal(err)
	}
	return report.Snapshot().String()
}

var day = []time.Time{corpustest.Day}

// TestLoadCreatesInScopeDraftsAndRerunsCleanly: the two mapped articles become drafts of their
// Guardian authors, the regional desk news is out of scope, and a rerun creates nothing.
func TestLoadCreatesInScopeDraftsAndRerunsCleanly(t *testing.T) {
	api := newFake("")
	sim, _ := fixture(t, api)
	ctx := context.Background()
	if got := counts(t, func(r *Report) error { return sim.Load(ctx, day, 0, r) }); got != "created 2, out_of_scope 1" {
		t.Fatalf("first load: %s", got)
	}
	if got := counts(t, func(r *Report) error { return sim.Load(ctx, day, 0, r) }); got != "existing 2, out_of_scope 1" {
		t.Fatalf("rerun: %s", got)
	}
	tech := api.drafts[api.order[1]]
	if tech.Author.ID != "profile/josh-taylor" {
		t.Fatalf("author %+v", tech.Author)
	}
}

// TestLoadRespectsLimitAndGoesOnWithTheNext: limit 1 creates one draft; the next run creates the other.
func TestLoadRespectsLimitAndGoesOnWithTheNext(t *testing.T) {
	api := newFake("")
	sim, _ := fixture(t, api)
	ctx := context.Background()
	if got := counts(t, func(r *Report) error { return sim.Load(ctx, day, 1, r) }); got != "created 1" {
		t.Fatalf("limited: %s", got)
	}
	if got := counts(t, func(r *Report) error { return sim.Load(ctx, day, 1, r) }); got != "created 1, existing 1, out_of_scope 1" {
		t.Fatalf("next: %s", got)
	}
}

// TestArticlesBeforeTheWindowAreSkipped: an article first published in June is not loaded.
func TestArticlesBeforeTheWindowAreSkipped(t *testing.T) {
	results := corpustest.Results(t)
	results[2]["fields"].(map[string]any)["firstPublicationDate"] = "2026-06-30T23:59:59Z"
	root := t.TempDir()
	corpustest.Write(t, root, corpustest.Day, true, results)
	m, _ := sections.Load(corpustest.SectionMap())
	sim := New(newFake(""), corpus.NewReader(root), m)
	if got := counts(t, func(r *Report) error { return sim.Load(context.Background(), day, 0, r) }); got != "before_window 1, created 1, out_of_scope 1" {
		t.Fatalf("got %s", got)
	}
}

// TestLoadCountsRefusalsAndStopsOnFatalErrors: a 409 of another author is a failure with the id in
// the examples; 401 and an unreachable service stop the run.
func TestLoadCountsRefusalsAndStopsOnFatalErrors(t *testing.T) {
	api := newFake("")
	sim, _ := fixture(t, api)
	api.createErr = &articleapi.Error{Status: 409, Detail: "id in use"}
	report := &Report{}
	if err := sim.Load(context.Background(), day, 0, report); err != nil {
		t.Fatal(err)
	}
	s := report.Snapshot()
	if s.Counts[Failed] != 2 || !strings.HasPrefix(s.Errors[0], "australia-news/") {
		t.Fatalf("%+v", s)
	}
	for _, fatal := range []error{&articleapi.Error{Status: 401, Detail: "expired"}, errors.New("unreachable")} {
		api.createErr = fatal
		if err := sim.Load(context.Background(), day, 0, &Report{}); err == nil {
			t.Fatalf("%v did not stop the run", fatal)
		}
	}
}

// TestPublishUsesTheTrueClassAndSkipsUnknownIds: drafts go out under their Guardian class even with
// a wrong suggestion; the australia-news id is science; a hand-made draft stays; a rerun does nothing.
func TestPublishUsesTheTrueClassAndSkipsUnknownIds(t *testing.T) {
	api := newFake("sport")
	sim, index := fixture(t, api)
	ctx := context.Background()
	counts(t, func(r *Report) error { return sim.Load(ctx, day, 0, r) })
	api.Create(ctx, articleapi.Draft{ID: "newsroom/2026/nov/28/demo-1a2b"})
	if got := counts(t, func(r *Report) error { return sim.Publish(ctx, index, 0, r) }); got != "no_guardian_label 1, published 2" {
		t.Fatalf("publish: %s", got)
	}
	labels := []string{}
	for _, s := range api.published {
		labels = append(labels, s)
	}
	if slices.Sort(labels); strings.Join(labels, ",") != "science-tech,science-tech" {
		t.Fatalf("labels %v", labels)
	}
	for id, at := range api.at {
		want, _ := index.PublishedAt(id)
		if at == nil || !at.Equal(want) || !api.drafts[id].CreatedAt.Equal(want.Add(-time.Hour)) {
			t.Fatalf("%s: published at %v, want the Guardian time %v", id, at, want)
		}
	}
	if got := counts(t, func(r *Report) error { return sim.Publish(ctx, index, 0, r) }); got != "no_guardian_label 1" {
		t.Fatalf("rerun: %s", got)
	}
}

// TestPublishPagesUntilDoneAndRespectsLimit: with more drafts than one page, every draft is reached;
// limit stops early and the next run publishes the rest.
func TestPublishPagesUntilDoneAndRespectsLimit(t *testing.T) {
	api := newFake("")
	sim, _ := fixture(t, api)
	keys := map[string]string{}
	for n := range Page + 5 {
		id := fmt.Sprintf("science/x/%d", n)
		keys[id] = "science"
		api.Create(context.Background(), articleapi.Draft{ID: id})
	}
	index := corpus.NewIndex(keys)
	if got := counts(t, func(r *Report) error { return sim.Publish(context.Background(), index, 3, r) }); got != "published 3" {
		t.Fatalf("limited: %s", got)
	}
	if got := counts(t, func(r *Report) error { return sim.Publish(context.Background(), index, 0, r) }); got != fmt.Sprintf("published %d", Page+2) {
		t.Fatalf("rest: %s", got)
	}
}

// TestPublishCountsConflictsAndFailures: 409 is already published, 422 a failure with the id; both
// leave the loop instead of retrying forever; 401 stops the run.
func TestPublishCountsConflictsAndFailures(t *testing.T) {
	api := newFake("")
	sim, index := fixture(t, api)
	ctx := context.Background()
	counts(t, func(r *Report) error { return sim.Load(ctx, day, 0, r) })
	first, second := api.order[0], api.order[1]
	api.publishErr = func(id string) error {
		if id == first {
			return &articleapi.Error{Status: 409, Detail: "race"}
		}
		return &articleapi.Error{Status: 422, Detail: "nope"}
	}
	report := &Report{}
	if err := sim.Publish(ctx, index, 0, report); err != nil {
		t.Fatal(err)
	}
	if s := report.Snapshot(); s.String() != "already_published 1, failed 1" || !strings.HasPrefix(s.Errors[0], second) {
		t.Fatalf("%+v", s)
	}
	api.publishErr = func(string) error { return &articleapi.Error{Status: 401, Detail: "expired"} }
	if err := sim.Publish(ctx, index, 0, &Report{}); articleapi.StatusOf(err) != 401 {
		t.Fatalf("err = %v", err)
	}
}

// TestReportKeepsTenErrors: only the first ten examples are kept, all failures are counted.
func TestReportKeepsTenErrors(t *testing.T) {
	r := &Report{}
	for n := range 12 {
		r.Add(Failed, fmt.Sprint(n))
	}
	if s := r.Snapshot(); s.Counts[Failed] != 12 || len(s.Errors) != 10 || (&Report{}).Snapshot().String() != "nothing to do" {
		t.Fatalf("%+v", s)
	}
}
