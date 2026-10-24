// Package jobs runs the long operations behind the buttons of newsroom-web (design F11) in the
// background, one at a time: a POST starts a job and returns at once (202), and the page polls the
// current job for its progress. Lost on restart by design: a job is a demo action, not a record.
package jobs

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/replay"
)

// ErrBusy means another job is still running.
var ErrBusy = errors.New("another job is still running")

// Task is the work of one job; it reports progress into the report it is given.
type Task func(ctx context.Context, report *replay.Report) error

// State is where a job is.
type State string

// The states of a job.
const (
	Running   State = "running"
	Succeeded State = "succeeded"
	Failed    State = "failed"
)

// View is a job as the API returns it: its counts so far, and the error that stopped it, if any.
type View struct {
	ID         int            `json:"id" doc:"Sequence number since the service started"`
	Kind       string         `json:"kind" doc:"What the job does, such as publish"`
	State      State          `json:"state" enum:"running,succeeded,failed"`
	StartedAt  time.Time      `json:"started_at"`
	FinishedAt *time.Time     `json:"finished_at,omitempty"`
	Counts     map[string]int `json:"counts" doc:"Articles by outcome so far"`
	Errors     []string       `json:"errors" doc:"Up to ten example errors of single articles"`
	Error      string         `json:"error,omitempty" doc:"Why the job stopped, when it failed"`
}

// job is the state of one run.
type job struct {
	id       int
	kind     string
	started  time.Time
	finished time.Time
	report   *replay.Report
	err      error
	done     chan struct{}
}

// Runner starts jobs on a base context (cancelled when the service stops) and keeps the latest one.
type Runner struct {
	ctx     context.Context
	log     *slog.Logger
	now     func() time.Time
	mu      sync.Mutex
	seq     int
	current *job
}

// NewRunner returns a runner whose jobs run under ctx, log their end to log and take times from now.
func NewRunner(ctx context.Context, log *slog.Logger, now func() time.Time) *Runner {
	return &Runner{ctx: ctx, log: log, now: now}
}

// Start runs task as a new job of kind in the background and returns its first view, or ErrBusy
// while the current job is running.
func (r *Runner) Start(kind string, task Task) (View, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.current != nil && r.current.finished.IsZero() {
		return View{}, ErrBusy
	}
	r.seq++
	j := &job{id: r.seq, kind: kind, started: r.now(), report: &replay.Report{}, done: make(chan struct{})}
	r.current = j
	go r.run(j, task)
	return r.view(j), nil
}

// Current returns the view of the latest job and true, or false when none ran since the start.
func (r *Runner) Current() (View, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.current == nil {
		return View{}, false
	}
	return r.view(r.current), true
}

// Wait blocks until the latest job has finished; it returns at once when there is none.
func (r *Runner) Wait() {
	r.mu.Lock()
	j := r.current
	r.mu.Unlock()
	if j != nil {
		<-j.done
	}
}

// run executes task, then records the end time and the error and logs the outcome.
func (r *Runner) run(j *job, task Task) {
	err := task(r.ctx, j.report)
	r.mu.Lock()
	j.err, j.finished = err, r.now()
	r.mu.Unlock()
	close(j.done)
	summary := j.report.Snapshot()
	if err != nil {
		r.log.Error("job failed", "id", j.id, "kind", j.kind, "counts", summary.String(), "err", err)
		return
	}
	r.log.Info("job finished", "id", j.id, "kind", j.kind, "counts", summary.String())
}

// view builds the API view of j; the caller holds r.mu.
func (r *Runner) view(j *job) View {
	summary := j.report.Snapshot()
	v := View{ID: j.id, Kind: j.kind, State: Running, StartedAt: j.started, Counts: summary.Counts, Errors: summary.Errors}
	if !j.finished.IsZero() {
		finished := j.finished
		v.FinishedAt = &finished
		v.State = Succeeded
		if j.err != nil {
			v.State, v.Error = Failed, j.err.Error()
		}
	}
	return v
}
