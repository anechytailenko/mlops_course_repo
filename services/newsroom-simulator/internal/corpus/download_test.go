package corpus

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/guardian"
)

// fakeSearcher answers per day with a number of pages, records the calls, and can fail or change the
// total of page 2.
type fakeSearcher struct {
	pages   map[string]int
	calls   []string
	err     error
	errOn   int
	shifted string
}

// Search returns page n of the day, or the prepared error on call errOn (from 1).
func (f *fakeSearcher) Search(_ context.Context, params url.Values) (guardian.Page, error) {
	day, n := params.Get("from-date"), params.Get("page")
	f.calls = append(f.calls, day+"#"+n)
	if f.err != nil && len(f.calls) >= f.errOn {
		return guardian.Page{}, f.err
	}
	number, _ := strconv.Atoi(n)
	total := 200 * f.pages[day]
	if day == f.shifted && number == 2 {
		total--
	}
	results := []guardian.Result{{WebPublicationDate: day + "T10:00:00Z"}}
	return guardian.Page{Raw: []byte(`{"response":{"status":"ok"}}`), Total: total, Pages: f.pages[day], CurrentPage: number, Results: results}, nil
}

// date parses a day.
func date(s string) time.Time {
	d, _ := time.Parse(time.DateOnly, s)
	return d
}

// downloader returns a downloader over the fake with a budget of limit calls in a temporary corpus.
func downloader(t *testing.T, f *fakeSearcher, limit int) (*Downloader, *Writer) {
	t.Helper()
	w := NewWriter(t.TempDir(), func() time.Time { return fetchedAt })
	return NewDownloader(f, w, &Budget{Limit: limit}), w
}

// TestDayQuery is the query of design 5.2: one day, last-modified, oldest first, 200 per page.
func TestDayQuery(t *testing.T) {
	q := DayQuery(date("2026-07-01"))
	if q.Get("from-date") != "2026-07-01" || q.Get("to-date") != "2026-07-01" || q.Get("use-date") != "last-modified" ||
		q.Get("order-by") != "oldest" || q.Get("page-size") != "200" || q.Get("show-tags") != "contributor" || q.Has("page") {
		t.Fatal(q)
	}
}

// TestTwoPageDayIsOnePartitionAndARerunCostsNothing: a two-page day costs two calls and becomes one
// partition; the next run asks the API nothing.
func TestTwoPageDayIsOnePartitionAndARerunCostsNothing(t *testing.T) {
	f := &fakeSearcher{pages: map[string]int{"2026-07-01": 2}}
	d, w := downloader(t, f, 10)
	report, err := d.Download(context.Background(), []time.Time{date("2026-07-01")})
	if err != nil || !slices.Equal(report.Written, []string{"2026-07-01"}) || report.Calls != 2 {
		t.Fatalf("%+v %v", report, err)
	}
	again, _ := NewDownloader(f, w, &Budget{Limit: 10}).Download(context.Background(), []time.Time{date("2026-07-01")})
	if again.Existed != 1 || again.Calls != 0 || len(f.calls) != 2 {
		t.Fatalf("%+v, calls %v", again, f.calls)
	}
}

// TestDayThatChangedBetweenPagesIsSkipped: the shifted day is not written, the next day is.
func TestDayThatChangedBetweenPagesIsSkipped(t *testing.T) {
	f := &fakeSearcher{pages: map[string]int{"2026-07-01": 2, "2026-07-02": 1}, shifted: "2026-07-01"}
	d, w := downloader(t, f, 10)
	report, err := d.Download(context.Background(), []time.Time{date("2026-07-02"), date("2026-07-01")})
	if err != nil || !slices.Equal(report.Incomplete, []string{"2026-07-01"}) || !slices.Equal(report.Written, []string{"2026-07-02"}) || w.Exists(date("2026-07-01")) {
		t.Fatalf("%+v %v", report, err)
	}
}

// TestBudgetStopsTheRunCleanly: budget 3: day 1 (2 pages) is written, day 2 stops after its first
// page and is not written; the report says why.
func TestBudgetStopsTheRunCleanly(t *testing.T) {
	f := &fakeSearcher{pages: map[string]int{"2026-07-01": 2, "2026-07-02": 2}}
	d, w := downloader(t, f, 3)
	report, err := d.Download(context.Background(), []time.Time{date("2026-07-01"), date("2026-07-02")})
	if err != nil || !slices.Equal(report.Written, []string{"2026-07-01"}) || report.Calls != 3 || report.Stopped == "" || report.QuotaExhausted || w.Exists(date("2026-07-02")) {
		t.Fatalf("%+v %v", report, err)
	}
}

// TestQuotaEndsTheRunForAPersonAndAuthErrorsReachTheCaller: the daily quota stops cleanly and is
// flagged; a wrong key is an error.
func TestQuotaEndsTheRunForAPersonAndAuthErrorsReachTheCaller(t *testing.T) {
	f := &fakeSearcher{pages: map[string]int{"2026-07-01": 1, "2026-07-02": 1}, err: guardian.ErrQuota, errOn: 2}
	d, _ := downloader(t, f, 10)
	report, err := d.Download(context.Background(), []time.Time{date("2026-07-01"), date("2026-07-02")})
	if err != nil || !report.QuotaExhausted || len(report.Written) != 1 {
		t.Fatalf("%+v %v", report, err)
	}
	f = &fakeSearcher{pages: map[string]int{"2026-07-01": 1}, err: guardian.ErrAuth, errOn: 1}
	d, _ = downloader(t, f, 10)
	if _, err := d.Download(context.Background(), []time.Time{date("2026-07-01")}); !errors.Is(err, guardian.ErrAuth) {
		t.Fatalf("err %v", err)
	}
}

// TestEmptyDayCostsOneCallAndIsRecorded: a day with no articles (pages 0) is written, so it is not
// asked again.
func TestEmptyDayCostsOneCallAndIsRecorded(t *testing.T) {
	f := &fakeSearcher{pages: map[string]int{}}
	d, w := downloader(t, f, 10)
	report, _ := d.Download(context.Background(), []time.Time{date("2026-07-01")})
	if report.Calls != 1 || !w.Exists(date("2026-07-01")) {
		t.Fatalf("%+v", report)
	}
}
