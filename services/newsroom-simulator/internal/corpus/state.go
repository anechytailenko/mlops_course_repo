package corpus

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// StateFile sits at the corpus root, inside the folder DVC tracks, so every data version carries its
// own period. It is derived from the partitions, which stay the truth.
const StateFile = "_corpus.json"

// Start is the first corpus day: the newsroom window and the cold-start data begin here.
var Start = time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)

// State describes the corpus as it is on disk, plus the last run that changed it.
type State struct {
	FirstDay    string     `json:"first_day"`
	LastDay     string     `json:"last_day"`
	Days        int        `json:"days"`
	MissingDays []string   `json:"missing_days" doc:"Days between first_day and last_day without a complete partition"`
	Articles    int        `json:"articles"`
	UpdatedAt   string     `json:"updated_at,omitempty"`
	LastRun     *RunReport `json:"last_run,omitempty"`
}

// sameData reports whether two states describe the same partitions, ignoring when and by which run.
func (s State) sameData(o State) bool {
	return s.FirstDay == o.FirstDay && s.LastDay == o.LastDay && s.Days == o.Days &&
		s.Articles == o.Articles && slices.Equal(s.MissingDays, o.MissingDays)
}

// ComputeState reads the manifests of every complete day: period, missing days inside it and the
// number of articles. An empty corpus has an empty period.
func ComputeState(r *Reader) (State, error) {
	days, err := r.Days()
	if err != nil {
		return State{}, err
	}
	s := State{MissingDays: []string{}}
	if len(days) == 0 {
		return s, nil
	}
	s.FirstDay, s.LastDay, s.Days = days[0].Format(time.DateOnly), days[len(days)-1].Format(time.DateOnly), len(days)
	present := map[string]bool{}
	for _, day := range days {
		present[day.Format(time.DateOnly)] = true
		n, err := r.manifestArticles(day)
		if err != nil {
			return State{}, err
		}
		s.Articles += n
	}
	for day := days[0]; !day.After(days[len(days)-1]); day = day.AddDate(0, 0, 1) {
		if !present[day.Format(time.DateOnly)] {
			s.MissingDays = append(s.MissingDays, day.Format(time.DateOnly))
		}
	}
	return s, nil
}

// manifestArticles returns the article count the day's manifest records.
func (r *Reader) manifestArticles(day time.Time) (int, error) {
	data, err := os.ReadFile(filepath.Join(r.root, "date="+day.Format(time.DateOnly), Manifest))
	if err != nil {
		return 0, err
	}
	var m struct {
		Articles int `json:"articles"`
	}
	return m.Articles, json.Unmarshal(data, &m)
}

// LoadState returns the state file of the corpus root and true, or false when there is none.
func LoadState(root string) (State, bool, error) {
	data, err := os.ReadFile(filepath.Join(root, StateFile))
	if errors.Is(err, os.ErrNotExist) {
		return State{}, false, nil
	}
	if err != nil {
		return State{}, false, err
	}
	var s State
	return s, true, json.Unmarshal(data, &s)
}

// UpdateState recomputes the state after run and writes it atomically, but only when the data
// changed or the file is missing or stale: a run that wrote nothing leaves the file, and so the DVC
// version, untouched. Returns the state as it is now and whether the file was written.
func UpdateState(r *Reader, run RunReport, now time.Time) (State, bool, error) {
	fresh, err := ComputeState(r)
	if err != nil {
		return State{}, false, err
	}
	stored, ok, err := LoadState(r.root)
	if err != nil {
		return State{}, false, err
	}
	if ok && stored.sameData(fresh) && len(run.Written) == 0 {
		return stored, false, nil
	}
	fresh.UpdatedAt = now.UTC().Format(time.RFC3339)
	fresh.LastRun = &run
	data, err := json.MarshalIndent(fresh, "", "  ")
	if err != nil {
		return State{}, false, err
	}
	tmp := filepath.Join(r.root, "."+StateFile+".tmp-"+suffix())
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return State{}, false, err
	}
	if err := os.Rename(tmp, filepath.Join(r.root, StateFile)); err != nil {
		os.Remove(tmp)
		return State{}, false, err
	}
	return fresh, true, nil
}

// UpdateDays returns the days an update run asks for: from the first corpus day (Start for an empty
// corpus) to yesterday in UTC, the last finished day. Days already present cost no call, so this
// covers the gaps and the new days alike.
func UpdateDays(s State, today time.Time) []time.Time {
	first := Start
	if s.FirstDay != "" {
		if day, err := time.Parse(time.DateOnly, s.FirstDay); err == nil && day.Before(first) {
			first = day
		}
	}
	return Range(first, Yesterday(today))
}

// Yesterday returns the day before today's UTC date.
func Yesterday(today time.Time) time.Time {
	t := today.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
}

// Range returns every day from first to last, both included; none when last is before first.
func Range(first, last time.Time) []time.Time {
	var days []time.Time
	for day := first; !day.After(last); day = day.AddDate(0, 0, 1) {
		days = append(days, day)
	}
	return days
}
