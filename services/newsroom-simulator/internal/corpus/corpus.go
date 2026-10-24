// Package corpus owns the raw Guardian corpus data/external/guardian (design 5.2, F10): complete
// partitions date=D, each with page-N.json search pages as received and a _manifest.json written
// last, plus _corpus.json with the period at the root. It downloads missing days from the Guardian
// API, writes partitions once and atomically, turns search results into the drafts the newsroom
// needs and builds the answer key id -> sectionId. Python reads the same partitions for training.
package corpus

import (
	"encoding/json"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/articleapi"
)

// Manifest is the file a partition gets last; a folder without it is incomplete and ignored.
const Manifest = "_manifest.json"

// StaffID is the author of a draft whose Guardian article lists no contributor.
const StaffID = "staff"

// MaxStandfirst is the API limit of the standfirst in characters (8 of 33 865 articles are longer).
const MaxStandfirst = 2000

// DraftLead is how long before its first publication a replayed draft is created (Assumption of
// design F11: the Guardian API gives no draft time).
const DraftLead = time.Hour

// tag matches one HTML tag of a Guardian standfirst.
var tag = regexp.MustCompile(`<[^>]+>`)

// Article is one corpus article, as much as the newsroom needs. AuthorID is the first contributor
// tag, or "" when the Guardian lists none.
type Article struct {
	ID             string
	SectionID      string
	Headline       string
	Standfirst     string
	Body           string
	FirstPublished string
	AuthorID       string
	AuthorName     string
}

// Draft returns the body of POST /articles: the Guardian id, the author (staff if none) and the text.
func (a Article) Draft() articleapi.Draft {
	author := articleapi.Author{ID: StaffID}
	if a.AuthorID != "" {
		author = articleapi.Author{ID: a.AuthorID, Name: a.AuthorName}
	}
	d := articleapi.Draft{ID: a.ID, Author: author, Headline: a.Headline, Standfirst: a.Standfirst, Body: a.Body}
	if published, ok := a.PublishedAt(); ok {
		created := published.Add(-DraftLead)
		d.CreatedAt = &created
	}
	return d
}

// PublishedAt returns the Guardian first publication time and true, or false when it is missing or
// not RFC 3339 (the draft and the publication then happen now).
func (a Article) PublishedAt() (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, a.FirstPublished)
	return t.UTC(), err == nil
}

// result is the part of one Guardian search result the corpus reads.
type result struct {
	ID                 string `json:"id"`
	SectionID          string `json:"sectionId"`
	WebTitle           string `json:"webTitle"`
	WebPublicationDate string `json:"webPublicationDate"`
	Fields             struct {
		Headline             string `json:"headline"`
		Standfirst           string `json:"standfirst"`
		BodyText             string `json:"bodyText"`
		FirstPublicationDate string `json:"firstPublicationDate"`
	} `json:"fields"`
	Tags []struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		WebTitle string `json:"webTitle"`
	} `json:"tags"`
}

// page is a saved search page.
type page struct {
	Response struct {
		Results []result `json:"results"`
	} `json:"response"`
}

// fromResult keeps the first contributor, the headline (webTitle if the field is empty), the
// standfirst without HTML cut to MaxStandfirst characters, bodyText as is, and firstPublicationDate
// (webPublicationDate when missing, 1-3 articles a day).
func fromResult(r result) Article {
	a := Article{
		ID:             r.ID,
		SectionID:      r.SectionID,
		Headline:       r.Fields.Headline,
		Standfirst:     cut(PlainText(r.Fields.Standfirst), MaxStandfirst),
		Body:           r.Fields.BodyText,
		FirstPublished: r.Fields.FirstPublicationDate,
	}
	if a.Headline == "" {
		a.Headline = r.WebTitle
	}
	if a.FirstPublished == "" {
		a.FirstPublished = r.WebPublicationDate
	}
	for _, t := range r.Tags {
		if t.Type == "contributor" {
			a.AuthorID, a.AuthorName = t.ID, t.WebTitle
			break
		}
	}
	return a
}

// PlainText takes Guardian HTML such as the standfirst and returns its text without tags and
// entities, with runs of white space collapsed to one space.
func PlainText(markup string) string {
	return strings.Join(strings.Fields(html.UnescapeString(tag.ReplaceAllString(markup, " "))), " ")
}

// cut returns s shortened to at most n characters (runes, not bytes).
func cut(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}

// Reader reads complete partitions under one corpus root (repository pattern).
type Reader struct {
	root string
}

// NewReader returns a reader over root, such as data/external/guardian.
func NewReader(root string) *Reader {
	return &Reader{root: root}
}

// Root returns the corpus root folder.
func (r *Reader) Root() string {
	return r.root
}

// Days returns every day with a complete partition (one that has its manifest), in order.
func (r *Reader) Days() ([]time.Time, error) {
	manifests, err := filepath.Glob(filepath.Join(r.root, "date=*", Manifest))
	if err != nil {
		return nil, err
	}
	days := make([]time.Time, 0, len(manifests))
	for _, m := range manifests {
		name := strings.TrimPrefix(filepath.Base(filepath.Dir(m)), "date=")
		day, err := time.Parse(time.DateOnly, name)
		if err != nil {
			return nil, fmt.Errorf("partition %s: %w", filepath.Dir(m), err)
		}
		days = append(days, day)
	}
	slices.SortFunc(days, func(a, b time.Time) int { return a.Compare(b) })
	return days, nil
}

// Articles returns the articles of day in page order (page-2 before page-10); fails when the day has
// no complete partition.
func (r *Reader) Articles(day time.Time) ([]Article, error) {
	folder := filepath.Join(r.root, "date="+day.Format(time.DateOnly))
	if _, err := os.Stat(filepath.Join(folder, Manifest)); err != nil {
		return nil, fmt.Errorf("no complete partition %s: %w", folder, err)
	}
	pages, err := filepath.Glob(filepath.Join(folder, "page-*.json"))
	if err != nil {
		return nil, err
	}
	slices.SortFunc(pages, func(a, b string) int { return pageNumber(a) - pageNumber(b) })
	var articles []Article
	for _, path := range pages {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var p page
		if err := json.Unmarshal(data, &p); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		for _, res := range p.Response.Results {
			articles = append(articles, fromResult(res))
		}
	}
	return articles, nil
}

// pageNumber returns N of a page-N.json path, or 0 when the name has no number.
func pageNumber(path string) int {
	n, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "page-"), ".json"))
	return n
}

// Index is the answer key of the whole corpus: Guardian article id -> Guardian sectionId, and the
// Guardian first publication time of each id. Only the simulator holds it; article-service never
// receives the section.
type Index struct {
	sections  map[string]string
	published map[string]time.Time
}

// NewIndex returns an index over an id -> sectionId mapping, without publication times.
func NewIndex(sections map[string]string) *Index {
	return &Index{sections: sections, published: map[string]time.Time{}}
}

// BuildIndex reads every complete day of the corpus (about a second for 33 865 articles).
func BuildIndex(r *Reader) (*Index, error) {
	days, err := r.Days()
	if err != nil {
		return nil, err
	}
	index := NewIndex(map[string]string{})
	for _, day := range days {
		articles, err := r.Articles(day)
		if err != nil {
			return nil, err
		}
		for _, a := range articles {
			index.sections[a.ID] = a.SectionID
			if t, ok := a.PublishedAt(); ok {
				index.published[a.ID] = t
			}
		}
	}
	return index, nil
}

// Len returns the number of articles in the index.
func (i *Index) Len() int {
	return len(i.sections)
}

// SectionOf returns the Guardian sectionId of an article and true, or false for an id the corpus
// does not have (a hand-made draft).
func (i *Index) SectionOf(id string) (string, bool) {
	s, ok := i.sections[id]
	return s, ok
}

// PublishedAt returns the Guardian first publication time of an article and true, or false for an
// id without one (a hand-made draft): its publication happens now.
func (i *Index) PublishedAt(id string) (time.Time, bool) {
	t, ok := i.published[id]
	return t, ok
}
