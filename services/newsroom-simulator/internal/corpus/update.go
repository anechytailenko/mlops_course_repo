package corpus

import (
	"context"
	"os"
	"time"
)

// DefaultMaxCalls is the share of the 500 daily API calls one update may use.
const DefaultMaxCalls = 300

// Updater brings the corpus up to date: it downloads the chosen days (by default every missing day up
// to yesterday) and refreshes _corpus.json. It is make corpus and the "Update Guardian data" button.
type Updater struct {
	client   Searcher
	root     string
	maxCalls int
	now      func() time.Time
}

// NewUpdater returns an updater of the corpus under root through client, with a budget of maxCalls.
func NewUpdater(client Searcher, root string, maxCalls int, now func() time.Time) *Updater {
	return &Updater{client: client, root: root, maxCalls: maxCalls, now: now}
}

// Run downloads days, or every missing day when days is nil, reporting each day to progress; then it
// rewrites the state file if the data changed. It returns the run, the corpus state after it, and
// the error that ended the download early, if any (the state is updated either way).
func (u *Updater) Run(ctx context.Context, days []time.Time, progress func(outcome string)) (RunReport, State, error) {
	if err := os.MkdirAll(u.root, 0o755); err != nil {
		return RunReport{}, State{}, err
	}
	reader := NewReader(u.root)
	if days == nil {
		current, err := ComputeState(reader)
		if err != nil {
			return RunReport{}, State{}, err
		}
		days = UpdateDays(current, u.now())
	}
	downloader := NewDownloader(u.client, NewWriter(u.root, u.now), &Budget{Limit: u.maxCalls}).WithProgress(progress)
	report, runErr := downloader.Download(ctx, days)
	state, _, err := UpdateState(reader, report, u.now())
	if err != nil {
		return report, State{}, err
	}
	return report, state, runErr
}
