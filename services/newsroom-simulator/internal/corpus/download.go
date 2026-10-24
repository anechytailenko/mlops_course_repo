package corpus

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/guardian"
)

// ShowFields are the article fields the corpus asks for.
const ShowFields = "headline,standfirst,bodyText,firstPublicationDate,lastModified,productionOffice,lang"

// ErrBudget means the run used all the API calls it was allowed.
var ErrBudget = errors.New("call budget of the run used up")

// DayQuery returns the /search parameters of one UTC day, without page and key (design 5.2): articles
// last modified on the day, oldest first, 200 per page, with the fields and contributor tags.
func DayQuery(day time.Time) url.Values {
	d := day.Format(time.DateOnly)
	return url.Values{
		"from-date":   {d},
		"to-date":     {d},
		"use-date":    {"last-modified"},
		"type":        {"article"},
		"order-by":    {"oldest"},
		"page-size":   {"200"},
		"show-fields": {ShowFields},
		"show-tags":   {"contributor"},
	}
}

// Searcher is what the downloader needs from guardian.Client; a fake in tests.
type Searcher interface {
	Search(ctx context.Context, params url.Values) (guardian.Page, error)
}

// Budget counts the API calls of one run and refuses the call over the limit, so one run cannot use
// up the daily quota of 500 that other tasks share (design 7.3).
type Budget struct {
	Limit int
	Used  int
}

// Take counts one call, or returns ErrBudget when none is left.
func (b *Budget) Take() error {
	if b.Used >= b.Limit {
		return fmt.Errorf("%w (%d calls)", ErrBudget, b.Limit)
	}
	b.Used++
	return nil
}

// RunReport is the outcome of one run: days written, already present or skipped as incomplete, the
// calls used, why the run stopped early, and whether that was the daily quota (which needs a person).
type RunReport struct {
	Written        []string `json:"written"`
	Existed        int      `json:"existed"`
	Incomplete     []string `json:"incomplete"`
	Calls          int      `json:"calls"`
	Stopped        string   `json:"stopped,omitempty"`
	QuotaExhausted bool     `json:"quota_exhausted"`
}

// Summary returns the one-line human summary of the run.
func (r RunReport) Summary() string {
	line := fmt.Sprintf("written %d days, already present %d, incomplete %d, API calls %d", len(r.Written), r.Existed, len(r.Incomplete), r.Calls)
	if r.Stopped != "" {
		line += "; stopped: " + r.Stopped
	}
	return line
}

// errIncomplete means the day's result set changed between pages (an article was edited meanwhile).
var errIncomplete = errors.New("total changed between pages; rerun the day later")

// Downloader fetches days oldest first. A day whose partition exists costs no call; otherwise all its
// pages are fetched and written together. A day that changed between pages is skipped and retried by
// the next run. Running out of budget or daily quota ends the run cleanly: finished days stay, the
// interrupted day is not written, and the next run continues from it.
type Downloader struct {
	client   Searcher
	writer   *Writer
	budget   *Budget
	progress func(outcome string)
}

// NewDownloader returns a downloader over the API client, the writer and the run's budget.
func NewDownloader(client Searcher, writer *Writer, budget *Budget) *Downloader {
	return &Downloader{client: client, writer: writer, budget: budget, progress: func(string) {}}
}

// Day outcomes passed to the progress function.
const (
	DayWritten    = "days_written"
	DayPresent    = "days_present"
	DayIncomplete = "days_incomplete"
)

// WithProgress makes the downloader call fn with the outcome of each day as soon as it is known.
func (d *Downloader) WithProgress(fn func(outcome string)) *Downloader {
	d.progress = fn
	return d
}

// Download fetches days and returns the report; an auth error, a transient error after the retries
// or a cancelled context ends the run with that error (the report holds what was done before).
func (d *Downloader) Download(ctx context.Context, days []time.Time) (RunReport, error) {
	report := RunReport{Written: []string{}, Incomplete: []string{}}
	sorted := slices.Clone(days)
	slices.SortFunc(sorted, func(a, b time.Time) int { return a.Compare(b) })
	var err error
	for _, day := range sorted {
		if d.writer.Exists(day) {
			report.Existed++
			d.progress(DayPresent)
			continue
		}
		var pages []guardian.Page
		pages, err = d.fetch(ctx, day)
		if errors.Is(err, errIncomplete) {
			report.Incomplete = append(report.Incomplete, day.Format(time.DateOnly))
			d.progress(DayIncomplete)
			err = nil
			continue
		}
		if err != nil {
			break
		}
		var written bool
		if written, err = d.writer.Write(day, pages, DayQuery(day)); err != nil {
			break
		}
		if written {
			report.Written = append(report.Written, day.Format(time.DateOnly))
			d.progress(DayWritten)
		} else {
			report.Existed++
			d.progress(DayPresent)
		}
	}
	if errors.Is(err, ErrBudget) || errors.Is(err, guardian.ErrQuota) {
		report.Stopped, report.QuotaExhausted, err = err.Error(), errors.Is(err, guardian.ErrQuota), nil
	}
	report.Calls = d.budget.Used
	return report, err
}

// fetch returns every page of the day in order, or errIncomplete when the reported total changed
// between pages, because then a page may have skipped or repeated an article.
func (d *Downloader) fetch(ctx context.Context, day time.Time) ([]guardian.Page, error) {
	first, err := d.page(ctx, day, 1)
	if err != nil {
		return nil, err
	}
	pages := []guardian.Page{first}
	for n := 2; n <= first.Pages; n++ {
		p, err := d.page(ctx, day, n)
		if err != nil {
			return nil, err
		}
		if p.Total != first.Total {
			return nil, fmt.Errorf("%s: %w", day.Format(time.DateOnly), errIncomplete)
		}
		pages = append(pages, p)
	}
	return pages, nil
}

// page takes one call from the budget and fetches page number of the day.
func (d *Downloader) page(ctx context.Context, day time.Time, number int) (guardian.Page, error) {
	if err := d.budget.Take(); err != nil {
		return guardian.Page{}, err
	}
	params := DayQuery(day)
	params.Set("page", strconv.Itoa(number))
	return d.client.Search(ctx, params)
}
