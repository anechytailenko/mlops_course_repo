package corpus

import (
	"strings"
	"testing"
	"time"

	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/corpus/corpustest"
)

// reader returns a reader over a temporary corpus holding the fixture day.
func reader(t *testing.T) *Reader {
	t.Helper()
	root := t.TempDir()
	corpustest.Write(t, root, corpustest.Day, true, corpustest.Results(t))
	return NewReader(root)
}

// TestArticleKeepsFirstContributorAndPlainStandfirst reads the technology article: the first of two
// contributors becomes the author and the standfirst has no HTML.
func TestArticleKeepsFirstContributorAndPlainStandfirst(t *testing.T) {
	articles, err := reader(t).Articles(corpustest.Day)
	if err != nil {
		t.Fatal(err)
	}
	if len(articles) != 3 {
		t.Fatalf("%d articles, want 3", len(articles))
	}
	tech := articles[2]
	d := tech.Draft()
	if d.ID != "technology/2026/oct/22/what-is-php-computer-language-flaw-causing-global-website-shutdowns" ||
		d.Author.ID != "profile/josh-taylor" || d.Author.Name == "" || tech.SectionID != "technology" {
		t.Fatalf("draft = %+v", d)
	}
	if strings.ContainsAny(d.Standfirst, "<>") || d.Standfirst == "" || d.Body == "" {
		t.Fatalf("standfirst %q, body %d bytes", d.Standfirst, len(d.Body))
	}
	if tech.FirstPublished != "2026-10-22T04:21:19Z" {
		t.Fatalf("first published %q", tech.FirstPublished)
	}
	if want := time.Date(2026, 10, 22, 3, 21, 19, 0, time.UTC); d.CreatedAt == nil || !d.CreatedAt.Equal(want) {
		t.Fatalf("draft created at %v, want %v (one hour before the Guardian publication)", d.CreatedAt, want)
	}
}

// TestIndexKnowsThePublicationTimes: the answer key also gives each Guardian id its first
// publication time; a hand-made id has none.
func TestIndexKnowsThePublicationTimes(t *testing.T) {
	index, err := BuildIndex(reader(t))
	if err != nil {
		t.Fatal(err)
	}
	at, ok := index.PublishedAt("technology/2026/oct/22/what-is-php-computer-language-flaw-causing-global-website-shutdowns")
	if !ok || !at.Equal(time.Date(2026, 10, 22, 4, 21, 19, 0, time.UTC)) {
		t.Fatalf("published at %v %v", at, ok)
	}
	if _, ok := index.PublishedAt("newsroom/2026/nov/28/demo-1a2b"); ok {
		t.Fatal("a hand-made draft has a Guardian time")
	}
}

// TestArticleWithoutContributorGoesToStaffAndLongStandfirstIsCut: no contributor tag means staff, a
// missing firstPublicationDate falls back to webPublicationDate, and the standfirst stops at 2 000
// characters counted as runes.
func TestArticleWithoutContributorGoesToStaffAndLongStandfirstIsCut(t *testing.T) {
	r := corpustest.Results(t)[0]
	r["tags"] = []any{}
	fields := r["fields"].(map[string]any)
	fields["standfirst"] = "<p>" + strings.Repeat("é", MaxStandfirst+5) + "</p>"
	fields["headline"] = ""
	delete(fields, "firstPublicationDate")
	root := t.TempDir()
	corpustest.Write(t, root, corpustest.Day, true, []map[string]any{r})
	articles, err := NewReader(root).Articles(corpustest.Day)
	if err != nil {
		t.Fatal(err)
	}
	a := articles[0]
	if a.Draft().Author.ID != StaffID || a.Draft().Author.Name != "" {
		t.Fatalf("author = %+v", a.Draft().Author)
	}
	if n := len([]rune(a.Standfirst)); n != MaxStandfirst {
		t.Fatalf("standfirst has %d characters", n)
	}
	if a.Headline != r["webTitle"] || a.FirstPublished != r["webPublicationDate"] {
		t.Fatalf("headline %q, first published %q", a.Headline, a.FirstPublished)
	}
}

// TestPlainTextRemovesTagsAndEntities checks tags, entities and runs of spaces, including a no-break space.
func TestPlainTextRemovesTagsAndEntities(t *testing.T) {
	if got := PlainText("<p>Rock &amp; roll</p>\n<b>is</b>  back&nbsp;now"); got != "Rock & roll is back now" {
		t.Fatalf("got %q", got)
	}
}

// TestReaderListsOnlyCompleteDaysAndOrdersPages: a day without a manifest is skipped, and page-10
// comes after page-2.
func TestReaderListsOnlyCompleteDaysAndOrdersPages(t *testing.T) {
	root := t.TempDir()
	results := corpustest.Results(t)
	pages := make([][]map[string]any, 10)
	for i := range pages {
		pages[i] = []map[string]any{{"id": "science/x/" + string(rune('a'+i)), "sectionId": "science"}}
	}
	corpustest.Write(t, root, corpustest.Day, true, pages...)
	corpustest.Write(t, root, corpustest.Day.AddDate(0, 0, 1), false, results)
	r := NewReader(root)
	days, err := r.Days()
	if err != nil || len(days) != 1 || !days[0].Equal(corpustest.Day) {
		t.Fatalf("days = %v, %v", days, err)
	}
	articles, err := r.Articles(corpustest.Day)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, a := range articles {
		ids = append(ids, a.ID[len("science/x/"):])
	}
	if strings.Join(ids, "") != "abcdefghij" {
		t.Fatalf("page order %v", ids)
	}
	if _, err := r.Articles(corpustest.Day.AddDate(0, 0, 1)); err == nil {
		t.Fatal("an incomplete day was read")
	}
}

// TestIndexMapsIdsToGuardianSections builds the answer key: every article with its sectionId, and
// nothing for a hand-made id.
func TestIndexMapsIdsToGuardianSections(t *testing.T) {
	index, err := BuildIndex(reader(t))
	if err != nil {
		t.Fatal(err)
	}
	if index.Len() != 3 {
		t.Fatalf("len = %d", index.Len())
	}
	if s, ok := index.SectionOf("australia-news/2026/oct/23/australian-astronaut-katherine-bennell-pegg-2028-space-mission"); !ok || s != "science" {
		t.Fatalf("section %q %v: the id prefix is not the section", s, ok)
	}
	if _, ok := index.SectionOf("newsroom/2026/nov/28/demo-1a2b"); ok {
		t.Fatal("a hand-made id has a section")
	}
	empty, err := BuildIndex(NewReader(t.TempDir()))
	if err != nil || empty.Len() != 0 {
		t.Fatalf("empty corpus: %v %v", empty, err)
	}
}
