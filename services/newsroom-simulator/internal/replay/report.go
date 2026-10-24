package replay

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
)

// maxErrors is how many example errors a report keeps.
const maxErrors = 10

// Report counts the articles of one run by outcome and keeps the first example errors. It is safe for
// concurrent use: a running job writes it while the API reads snapshots for the progress line.
type Report struct {
	mu     sync.Mutex
	counts map[string]int
	errors []string
}

// Summary is a copy of a report at one moment, as the API returns it.
type Summary struct {
	Counts map[string]int `json:"counts"`
	Errors []string       `json:"errors"`
}

// Add counts one article under outcome; a non-empty errText is kept among the first ten examples.
func (r *Report) Add(outcome, errText string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.counts == nil {
		r.counts = map[string]int{}
	}
	r.counts[outcome]++
	if errText != "" && len(r.errors) < maxErrors {
		r.errors = append(r.errors, errText)
	}
}

// AddN counts n articles or units under outcome at once, such as the API calls of a download.
func (r *Report) AddN(outcome string, n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.counts == nil {
		r.counts = map[string]int{}
	}
	r.counts[outcome] += n
}

// Total returns the sum of the given outcomes.
func (r *Report) Total(outcomes ...string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, o := range outcomes {
		n += r.counts[o]
	}
	return n
}

// Snapshot returns a copy of the counts and the example errors.
func (r *Report) Snapshot() Summary {
	r.mu.Lock()
	defer r.mu.Unlock()
	counts := maps.Clone(r.counts)
	if counts == nil {
		counts = map[string]int{}
	}
	return Summary{Counts: counts, Errors: append([]string{}, r.errors...)}
}

// String returns the counts as "created 2, out_of_scope 1" in name order, or "nothing to do".
func (s Summary) String() string {
	if len(s.Counts) == 0 {
		return "nothing to do"
	}
	parts := make([]string, 0, len(s.Counts))
	for _, name := range slices.Sorted(maps.Keys(s.Counts)) {
		parts = append(parts, fmt.Sprintf("%s %d", name, s.Counts[name]))
	}
	return strings.Join(parts, ", ")
}
