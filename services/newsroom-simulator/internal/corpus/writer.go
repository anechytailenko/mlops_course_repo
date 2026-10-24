package corpus

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/guardian"
)

// WriterVersion is the manifest format version; the Go writer keeps format 1 of the first (Python)
// writer byte for byte, so DVC sees no change in existing partitions.
const WriterVersion = 1

// Writer writes partition date=D once and atomically (repository pattern): pages and the manifest go
// to a hidden temporary folder, renamed to date=D only when everything is on disk. A reader sees no
// partition or a full one.
type Writer struct {
	root string
	now  func() time.Time
}

// NewWriter returns a writer under root that takes fetched_at from now.
func NewWriter(root string, now func() time.Time) *Writer {
	return &Writer{root: root, now: now}
}

// Path returns the folder of the day's partition, whether or not it exists.
func (w *Writer) Path(day time.Time) string {
	return filepath.Join(w.root, "date="+day.Format(time.DateOnly))
}

// Exists reports whether the day's partition is complete (its manifest is in place).
func (w *Writer) Exists(day time.Time) bool {
	_, err := os.Stat(filepath.Join(w.Path(day), Manifest))
	return err == nil
}

// Write stores the day's pages as page-N.json (bytes as received) and the manifest. It returns false
// when the partition already exists (raw is written once); on failure nothing is left behind.
func (w *Writer) Write(day time.Time, pages []guardian.Page, query url.Values) (bool, error) {
	if w.Exists(day) {
		return false, nil
	}
	w.removeStale(day)
	tmp := filepath.Join(w.root, "."+filepath.Base(w.Path(day))+".tmp-"+suffix())
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return false, err
	}
	err := w.fill(tmp, day, pages, query)
	if err == nil {
		err = os.Rename(tmp, w.Path(day))
	}
	if err != nil {
		os.RemoveAll(tmp)
		if w.Exists(day) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// fill writes the page files and the manifest into folder.
func (w *Writer) fill(folder string, day time.Time, pages []guardian.Page, query url.Values) error {
	for _, p := range pages {
		if err := os.WriteFile(filepath.Join(folder, PageName(p.CurrentPage)), p.Raw, 0o644); err != nil {
			return err
		}
	}
	manifest, err := ManifestBytes(day, pages, query, w.now())
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(folder, Manifest), manifest, 0o644)
}

// removeStale deletes temporary folders of the day left by a run that was killed mid-write.
func (w *Writer) removeStale(day time.Time) {
	stale, _ := filepath.Glob(filepath.Join(w.root, "."+filepath.Base(w.Path(day))+".tmp-*"))
	for _, s := range stale {
		os.RemoveAll(s)
	}
}

// suffix returns 8 random hex characters for a temporary folder name.
func suffix() string {
	b := make([]byte, 4)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// PageName returns the file name of page number (from 1) inside a partition.
func PageName(number int) string {
	return "page-" + strconv.Itoa(number) + ".json"
}

// fileEntry describes one page file in the manifest.
type fileEntry struct {
	Articles int    `json:"articles"`
	SHA256   string `json:"sha256"`
}

// manifest is format 1; fields are in alphabetical order, as the first writer sorted its keys.
type manifest struct {
	Articles       int                  `json:"articles"`
	Day            string               `json:"day"`
	FetchedAt      string               `json:"fetched_at"`
	Files          map[string]fileEntry `json:"files"`
	Pages          int                  `json:"pages"`
	PublishedOnDay int                  `json:"published_on_day"`
	Query          map[string]string    `json:"query"`
	Total          int                  `json:"total"`
	WriterVersion  int                  `json:"writer_version"`
}

// ManifestBytes returns the manifest of a partition: what was asked and when, the articles per page
// with the sha256 of each file, and how many articles were first published on the day itself. The
// bytes are JSON with sorted keys and a two-space indent, without a final newline.
func ManifestBytes(day time.Time, pages []guardian.Page, query url.Values, fetchedAt time.Time) ([]byte, error) {
	m := manifest{
		Day:           day.Format(time.DateOnly),
		FetchedAt:     fetchedAt.UTC().Format("2006-01-02T15:04:05-07:00"),
		Files:         map[string]fileEntry{},
		Pages:         len(pages),
		Query:         map[string]string{},
		WriterVersion: WriterVersion,
	}
	if len(pages) > 0 {
		m.Total = pages[0].Total
	}
	for name, values := range query {
		if len(values) != 1 {
			return nil, fmt.Errorf("query parameter %s has %d values", name, len(values))
		}
		m.Query[name] = values[0]
	}
	for _, p := range pages {
		sum := sha256.Sum256(p.Raw)
		m.Files[PageName(p.CurrentPage)] = fileEntry{Articles: len(p.Results), SHA256: hex.EncodeToString(sum[:])}
		m.Articles += len(p.Results)
		for _, r := range p.Results {
			if strings.HasPrefix(r.FirstPublished(), m.Day) {
				m.PublishedOnDay++
			}
		}
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	if !isASCII(data) {
		return nil, errors.New("manifest holds non-ASCII text, which format 1 escapes")
	}
	return data, nil
}

// isASCII reports whether data has only ASCII bytes.
func isASCII(data []byte) bool {
	for _, b := range data {
		if b >= 0x80 {
			return false
		}
	}
	return true
}
