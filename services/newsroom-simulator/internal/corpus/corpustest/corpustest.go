// Package corpustest builds corpus partitions for tests from the saved Guardian search page
// tests/fixtures/guardian/search.json (three articles, no API key), so no test calls the Guardian API.
package corpustest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"
)

// Day is the day the fixture partition is written for.
var Day = time.Date(2026, 10, 23, 0, 0, 0, 0, time.UTC)

// Repo returns the repository root, found from this file's location.
func Repo() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "..", "..", "..")
}

// SectionMap returns the path of the committed configs/section_map.yaml.
func SectionMap() string {
	return filepath.Join(Repo(), "configs", "section_map.yaml")
}

// Results returns the three results of the fixture page as generic JSON objects, to edit in a test.
func Results(t testing.TB) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(Repo(), "tests", "fixtures", "guardian", "search.json"))
	if err != nil {
		t.Fatal(err)
	}
	var page struct {
		Response struct {
			Results []map[string]any `json:"results"`
		} `json:"response"`
	}
	if err := json.Unmarshal(data, &page); err != nil {
		t.Fatal(err)
	}
	return page.Response.Results
}

// Write creates partition date=day under root with one page per element of pages and a manifest,
// as the corpus downloader leaves it; with complete false the manifest is left out.
func Write(t testing.TB, root string, day time.Time, complete bool, pages ...[]map[string]any) {
	t.Helper()
	folder := filepath.Join(root, "date="+day.Format(time.DateOnly))
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	for i, results := range pages {
		body := map[string]any{"response": map[string]any{"status": "ok", "results": results}}
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Join(folder, "page-"+strconv.Itoa(i+1)+".json")
		if err := os.WriteFile(name, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if complete {
		if err := os.WriteFile(filepath.Join(folder, "_manifest.json"), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
