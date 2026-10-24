package corpus

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/corpus/corpustest"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/guardian"
)

// fetchedAt is the fixed clock of the writer tests.
var fetchedAt = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

// fixturePage returns the saved search page as the client would, renumbered as page n of pages.
func fixturePage(t *testing.T, n, pages int) guardian.Page {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(corpustest.Repo(), "tests", "fixtures", "guardian", "search.json"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := guardian.ParsePage(raw)
	if err != nil {
		t.Fatal(err)
	}
	p.CurrentPage, p.Pages = n, pages
	return p
}

// TestWriteStoresRawPagesAndTheManifest: each page file holds the bytes as received; the manifest
// has the query, the counts, the checksums and the articles first published on the day.
func TestWriteStoresRawPagesAndTheManifest(t *testing.T) {
	root := t.TempDir()
	w := NewWriter(root, func() time.Time { return fetchedAt })
	pages := []guardian.Page{fixturePage(t, 1, 2), fixturePage(t, 2, 2)}
	written, err := w.Write(corpustest.Day, pages, DayQuery(corpustest.Day))
	if err != nil || !written {
		t.Fatalf("written %v, err %v", written, err)
	}
	raw, _ := os.ReadFile(filepath.Join(w.Path(corpustest.Day), "page-2.json"))
	if string(raw) != string(pages[1].Raw) {
		t.Fatal("page-2.json is not the raw body")
	}
	var m manifest
	data, _ := os.ReadFile(filepath.Join(w.Path(corpustest.Day), Manifest))
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if m.Day != "2026-10-23" || m.FetchedAt != "2026-11-28T12:00:00+00:00" || m.Pages != 2 || m.Articles != 6 || m.Total != 270 ||
		m.Files["page-2.json"].SHA256 != hex.EncodeToString(sum[:]) || m.Query["use-date"] != "last-modified" || m.WriterVersion != 1 {
		t.Fatalf("%+v", m)
	}
	if m.PublishedOnDay != 0 {
		t.Fatalf("published on day %d: the fixture articles were first published on 22 October", m.PublishedOnDay)
	}
	if strings.HasSuffix(string(data), "\n") || !strings.HasPrefix(string(data), "{\n  \"articles\": 6,\n  \"day\"") {
		t.Fatalf("format:\n%s", data)
	}
}

// TestSecondWriteChangesNothing: raw is written once; a second write returns false and keeps the files.
func TestSecondWriteChangesNothing(t *testing.T) {
	root := t.TempDir()
	w := NewWriter(root, func() time.Time { return fetchedAt })
	w.Write(corpustest.Day, []guardian.Page{fixturePage(t, 1, 1)}, DayQuery(corpustest.Day))
	before, _ := os.ReadFile(filepath.Join(w.Path(corpustest.Day), Manifest))
	w2 := NewWriter(root, func() time.Time { return fetchedAt.Add(time.Hour) })
	if written, err := w2.Write(corpustest.Day, nil, DayQuery(corpustest.Day)); written || err != nil {
		t.Fatalf("written %v err %v", written, err)
	}
	after, _ := os.ReadFile(filepath.Join(w.Path(corpustest.Day), Manifest))
	if string(before) != string(after) {
		t.Fatal("the manifest changed")
	}
}

// TestFailedRenameLeavesNoPartitionAndNoTemporaryFolder: when date=D cannot be created (a leftover
// folder without a manifest is in the way), the day stays incomplete and no hidden folder remains.
func TestFailedRenameLeavesNoPartitionAndNoTemporaryFolder(t *testing.T) {
	root := t.TempDir()
	w := NewWriter(root, func() time.Time { return fetchedAt })
	os.MkdirAll(filepath.Join(w.Path(corpustest.Day), "junk"), 0o755)
	if _, err := w.Write(corpustest.Day, []guardian.Page{fixturePage(t, 1, 1)}, DayQuery(corpustest.Day)); err == nil {
		t.Fatal("no error")
	}
	if w.Exists(corpustest.Day) {
		t.Fatal("the day counts as complete")
	}
	if hidden, _ := filepath.Glob(filepath.Join(root, ".date=*")); len(hidden) > 0 {
		t.Fatalf("left behind: %v", hidden)
	}
}

// TestStaleTemporaryFolderIsRemoved: a hidden folder of a killed run is deleted before the day is
// written; only the manifest marks a day as complete.
func TestStaleTemporaryFolderIsRemoved(t *testing.T) {
	root := t.TempDir()
	stale := filepath.Join(root, ".date=2026-10-23.tmp-deadbeef")
	os.MkdirAll(stale, 0o755)
	w := NewWriter(root, func() time.Time { return fetchedAt })
	if w.Exists(corpustest.Day) {
		t.Fatal("a day without a manifest exists")
	}
	if written, err := w.Write(corpustest.Day, []guardian.Page{fixturePage(t, 1, 1)}, DayQuery(corpustest.Day)); !written || err != nil {
		t.Fatalf("written %v err %v", written, err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatal("the stale folder is still there")
	}
}

// TestGoldenPartitionIsWhatTheWriterProduces: tests/fixtures/guardian/partition holds a partition
// written by this writer from the saved page; Python tests read it as the format contract between
// the two languages. Regenerate with UPDATE_GOLDEN=1 go test ./internal/corpus.
func TestGoldenPartitionIsWhatTheWriterProduces(t *testing.T) {
	golden := filepath.Join(corpustest.Repo(), "tests", "fixtures", "guardian", "partition")
	root := t.TempDir()
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		os.RemoveAll(golden)
		root = golden
	}
	w := NewWriter(root, func() time.Time { return fetchedAt })
	if _, err := w.Write(corpustest.Day, []guardian.Page{fixturePage(t, 1, 1)}, DayQuery(corpustest.Day)); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"page-1.json", Manifest} {
		want, err := os.ReadFile(filepath.Join(golden, "date=2026-10-23", name))
		if err != nil {
			t.Fatalf("%v: run UPDATE_GOLDEN=1 go test ./internal/corpus", err)
		}
		got, _ := os.ReadFile(filepath.Join(w.Path(corpustest.Day), name))
		if string(got) != string(want) {
			t.Fatalf("%s differs from the golden partition: run UPDATE_GOLDEN=1 go test ./internal/corpus", name)
		}
	}
}
