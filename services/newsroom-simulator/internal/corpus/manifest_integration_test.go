//go:build integration

package corpus

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/corpus/corpustest"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/guardian"
)

// TestManifestsOfTheRealCorpusAreReproduced rebuilds the manifest of every partition of the local
// corpus from its page files, its query and its fetched_at, and expects the same bytes: the Go writer
// keeps the format of the partitions already versioned in DVC. Skips without a local corpus.
func TestManifestsOfTheRealCorpusAreReproduced(t *testing.T) {
	root := filepath.Join(corpustest.Repo(), "data", "external", "guardian")
	days, err := NewReader(root).Days()
	if err != nil || len(days) == 0 {
		t.Skip("no local corpus under data/external/guardian (make dvc-pull)")
	}
	for _, day := range days {
		folder := filepath.Join(root, "date="+day.Format(time.DateOnly))
		stored, err := os.ReadFile(filepath.Join(folder, Manifest))
		if err != nil {
			t.Fatal(err)
		}
		var m struct {
			FetchedAt string            `json:"fetched_at"`
			Pages     int               `json:"pages"`
			Query     map[string]string `json:"query"`
		}
		if err := json.Unmarshal(stored, &m); err != nil {
			t.Fatal(err)
		}
		fetched, err := time.Parse(time.RFC3339, m.FetchedAt)
		if err != nil {
			t.Fatal(err)
		}
		query := url.Values{}
		for k, v := range m.Query {
			query.Set(k, v)
		}
		var pages []guardian.Page
		for n := 1; n <= m.Pages; n++ {
			raw, err := os.ReadFile(filepath.Join(folder, PageName(n)))
			if err != nil {
				t.Fatal(err)
			}
			page, err := guardian.ParsePage(raw)
			if err != nil {
				t.Fatalf("%s page %d: %v", day.Format(time.DateOnly), n, err)
			}
			pages = append(pages, page)
		}
		rebuilt, err := ManifestBytes(day, pages, query, fetched)
		if err != nil {
			t.Fatal(err)
		}
		if string(rebuilt) != string(stored) {
			t.Fatalf("%s: rebuilt manifest differs\n--- stored\n%s\n--- rebuilt\n%s", day.Format(time.DateOnly), stored, rebuilt)
		}
		if query.Encode() != DayQuery(day).Encode() {
			t.Fatalf("%s: stored query %v is not DayQuery", day.Format(time.DateOnly), m.Query)
		}
	}
	t.Logf("%d manifests reproduced byte for byte", len(days))
}
