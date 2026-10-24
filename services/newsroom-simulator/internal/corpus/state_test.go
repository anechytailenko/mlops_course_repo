package corpus

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/corpus/corpustest"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/guardian"
)

// TestStateHasThePeriodTheGapsAndTheArticles: three days with 2 July missing; the article count
// comes from the manifests.
func TestStateHasThePeriodTheGapsAndTheArticles(t *testing.T) {
	root := t.TempDir()
	w := NewWriter(root, func() time.Time { return fetchedAt })
	for _, d := range []string{"2026-07-01", "2026-07-03", "2026-07-04"} {
		w.Write(date(d), []guardian.Page{fixturePage(t, 1, 1)}, DayQuery(date(d)))
	}
	corpustest.Write(t, root, date("2026-07-02"), false, corpustest.Results(t))
	s, err := ComputeState(NewReader(root))
	if err != nil {
		t.Fatal(err)
	}
	if s.FirstDay != "2026-07-01" || s.LastDay != "2026-07-04" || s.Days != 3 || s.Articles != 9 || !slices.Equal(s.MissingDays, []string{"2026-07-02"}) {
		t.Fatalf("%+v", s)
	}
	empty, _ := ComputeState(NewReader(t.TempDir()))
	if empty.Days != 0 || empty.FirstDay != "" || empty.MissingDays == nil {
		t.Fatalf("%+v", empty)
	}
}

// TestStateFileIsWrittenOnlyWhenTheDataChanges: the first update writes _corpus.json with the run;
// a run that wrote nothing leaves the file as it was; a new day rewrites it.
func TestStateFileIsWrittenOnlyWhenTheDataChanges(t *testing.T) {
	root := t.TempDir()
	r := NewReader(root)
	w := NewWriter(root, func() time.Time { return fetchedAt })
	w.Write(date("2026-07-01"), []guardian.Page{fixturePage(t, 1, 1)}, DayQuery(date("2026-07-01")))
	run := RunReport{Written: []string{"2026-07-01"}, Calls: 1}
	s, written, err := UpdateState(r, run, fetchedAt)
	if err != nil || !written || s.LastRun.Calls != 1 || s.UpdatedAt != "2026-11-28T12:00:00Z" {
		t.Fatalf("%+v %v %v", s, written, err)
	}
	before, _ := os.ReadFile(filepath.Join(root, StateFile))
	if _, written, _ := UpdateState(r, RunReport{Existed: 1}, fetchedAt.Add(time.Hour)); written {
		t.Fatal("a run without new days rewrote the state")
	}
	after, _ := os.ReadFile(filepath.Join(root, StateFile))
	if string(before) != string(after) {
		t.Fatal("the file changed")
	}
	w.Write(date("2026-07-02"), []guardian.Page{fixturePage(t, 1, 1)}, DayQuery(date("2026-07-02")))
	s, written, _ = UpdateState(r, RunReport{Written: []string{"2026-07-02"}}, fetchedAt.Add(time.Hour))
	if !written || s.LastDay != "2026-07-02" {
		t.Fatalf("%+v %v", s, written)
	}
	loaded, ok, err := LoadState(root)
	if !ok || err != nil || loaded.LastDay != "2026-07-02" {
		t.Fatalf("%+v %v %v", loaded, ok, err)
	}
	days, _ := r.Days()
	if len(days) != 2 {
		t.Fatalf("the state file was taken for a partition: %v", days)
	}
}

// TestUpdaterFillsOnlyMissingDaysAndReportsProgress: with 1 July present and today 4 July, only 2
// and 3 July are asked for; each day is reported as it ends, and the state covers all three.
func TestUpdaterFillsOnlyMissingDaysAndReportsProgress(t *testing.T) {
	root := t.TempDir()
	NewWriter(root, func() time.Time { return fetchedAt }).Write(Start, []guardian.Page{fixturePage(t, 1, 1)}, DayQuery(Start))
	f := &fakeSearcher{pages: map[string]int{"2026-07-02": 1, "2026-07-03": 1}}
	today := time.Date(2026, 7, 4, 9, 0, 0, 0, time.UTC)
	var seen []string
	report, state, err := NewUpdater(f, root, 10, func() time.Time { return today }).Run(context.Background(), nil, func(o string) { seen = append(seen, o) })
	if err != nil || report.Calls != 2 || state.Days != 3 || state.LastDay != "2026-07-03" {
		t.Fatalf("%+v %+v %v", report, state, err)
	}
	if strings.Join(seen, ",") != "days_present,days_written,days_written" {
		t.Fatal(seen)
	}
}

// TestUpdateDaysRunFromTheStartToYesterday: an empty corpus starts at Start; the last day is the day
// before today in UTC, even late in the evening in another zone.
func TestUpdateDaysRunFromTheStartToYesterday(t *testing.T) {
	kyiv := time.FixedZone("EET", 2*3600)
	today := time.Date(2026, 7, 4, 1, 0, 0, 0, kyiv)
	days := UpdateDays(State{}, today)
	if len(days) != 2 || days[0] != Start || days[1].Format(time.DateOnly) != "2026-07-02" {
		t.Fatalf("%v", days)
	}
	if len(Range(date("2026-07-03"), date("2026-07-01"))) != 0 {
		t.Fatal("a reversed range has days")
	}
}
