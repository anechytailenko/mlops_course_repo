// Package replay plays the newsroom on the Guardian corpus through the public API of article-service
// (design F11, 6.2). Load turns the articles of chosen days into drafts of their Guardian authors;
// Publish plays the publisher and publishes every draft under the class of its Guardian section, the
// answer key (5.1), whatever the suggestion. Both keep the Guardian time (decided 2026-11-30): a
// draft is created at firstPublicationDate − 1 h and published at firstPublicationDate, so newsroom
// looks like the Guardian API on the event-time axis (design 5.2 "Two clocks"). The corpus holds one
// version per article, so edits are not replayed (Assumption in F11).
package replay

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/articleapi"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/corpus"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/sections"
)

// WindowStart is the first day of the simulated newsroom: older articles are not loaded.
const WindowStart = "2026-07-01"

// Page is how many drafts one GET /articles call asks for while publishing.
const Page = 200

// Outcomes of Load and Publish, as they appear in a report.
const (
	Created          = "created"
	Existing         = "existing"
	OutOfScope       = "out_of_scope"
	BeforeWindow     = "before_window"
	Published        = "published"
	NoGuardianLabel  = "no_guardian_label"
	AlreadyPublished = "already_published"
	Failed           = "failed"
)

// API is the part of the article-service client the simulator calls; a fake in tests.
type API interface {
	Create(ctx context.Context, d articleapi.Draft) (bool, error)
	List(ctx context.Context, status string, limit int) ([]articleapi.Article, error)
	Publish(ctx context.Context, id, section string, at *time.Time) error
}

// Simulator replays the corpus through one API client. Both commands are safe to rerun: an existing
// id is not created twice and a published article is left alone.
type Simulator struct {
	api      API
	corpus   *corpus.Reader
	sections sections.Map
}

// New returns a simulator over the API client, the corpus reader and the section map.
func New(api API, c *corpus.Reader, s sections.Map) *Simulator {
	return &Simulator{api: api, corpus: c, sections: s}
}

// Load creates a draft for every article of days first published from WindowStart on in a mapped
// section, up to limit new drafts (0 means no limit); a rerun goes on with the next ones. Outcomes:
// created, existing, out_of_scope, before_window, failed. It stops with an error when the service is
// unreachable, the login is refused or the token is rejected (401).
func (s *Simulator) Load(ctx context.Context, days []time.Time, limit int, report *Report) error {
	for _, day := range days {
		articles, err := s.corpus.Articles(day)
		if err != nil {
			return err
		}
		for _, a := range articles {
			if limit > 0 && report.Total(Created) >= limit {
				return nil
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if outcome, ok := s.scope(a); !ok {
				report.Add(outcome, "")
				continue
			}
			created, err := s.api.Create(ctx, a.Draft())
			switch {
			case err == nil && created:
				report.Add(Created, "")
			case err == nil:
				report.Add(Existing, "")
			case fatal(err):
				return err
			default:
				report.Add(Failed, fmt.Sprintf("%s: %v", a.ID, err))
			}
		}
	}
	return nil
}

// Publish publishes every current draft under the class of its Guardian section, up to limit
// publications (0 means no limit), paging through GET /articles?status=draft until a page publishes
// nothing. Outcomes: published, no_guardian_label (a hand-made draft or an unmapped section; it stays
// a draft), already_published (409, someone was faster), failed.
func (s *Simulator) Publish(ctx context.Context, index *corpus.Index, limit int, report *Report) error {
	skipped := map[string]bool{}
	for {
		drafts, err := s.api.List(ctx, "draft", Page)
		if err != nil {
			return err
		}
		progress := 0
		for _, d := range drafts {
			if limit > 0 && report.Total(Published) >= limit {
				return nil
			}
			if skipped[d.ID] {
				continue
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			section, _ := index.SectionOf(d.ID)
			label, ok := s.sections.Label(section)
			if !ok {
				skipped[d.ID] = true
				report.Add(NoGuardianLabel, "")
				continue
			}
			err := s.api.Publish(ctx, d.ID, label, publishedAt(index, d.ID))
			switch {
			case err == nil:
				report.Add(Published, "")
				progress++
			case fatal(err):
				return err
			case articleapi.StatusOf(err) == http.StatusConflict:
				skipped[d.ID] = true
				report.Add(AlreadyPublished, "")
			default:
				skipped[d.ID] = true
				report.Add(Failed, fmt.Sprintf("%s: %v", d.ID, err))
			}
		}
		if progress == 0 {
			return nil
		}
	}
}

// scope returns the outcome of an article that does not take part and false, or "" and true.
func (s *Simulator) scope(a corpus.Article) (string, bool) {
	if len(a.FirstPublished) < len(WindowStart) || a.FirstPublished[:len(WindowStart)] < WindowStart {
		return BeforeWindow, false
	}
	if _, ok := s.sections.Label(a.SectionID); !ok {
		return OutOfScope, false
	}
	return "", true
}

// publishedAt returns the Guardian publication time of id, or nil to publish it now.
func publishedAt(index *corpus.Index, id string) *time.Time {
	if t, ok := index.PublishedAt(id); ok {
		return &t
	}
	return nil
}

// fatal reports whether err stops the run: anything that is not an error status of article-service
// (unreachable service, refused login), or 401, which every further call would get too.
func fatal(err error) bool {
	status := articleapi.StatusOf(err)
	return status == 0 || status == http.StatusUnauthorized
}
