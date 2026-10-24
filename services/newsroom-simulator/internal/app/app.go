// Package app wires the real backend of the API (design F11, 5.2): the corpus on disk, the section
// map, the Guardian client, DVC, and an article-service client per caller token.
package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/airflow"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/api"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/articleapi"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/corpus"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/jobs"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/replay"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/sections"
)

// HTTPTimeout bounds one call to article-service.
const HTTPTimeout = 10 * time.Second

// Outcomes of the corpus jobs besides the day outcomes of corpus.
const (
	APICalls        = "api_calls"
	Stopped         = "stopped"
	DVCPushed       = "dvc_pushed"
	DVCSkipped      = "dvc_skipped"
	DVCPulled       = "dvc_pulled"
	DeletedArticles = "deleted_articles"
	DeletedWriters  = "deleted_writers"
	LakehouseRun    = "lakehouse_init_run"
)

// DAGs of the lakehouse (design 5.2, plan 5.9).
const (
	CDCDag       = "newsroom_cdc_hourly"
	LakehouseDag = "lakehouse_init"
)

// LakehousePoll is how often Init lakehouse reads the state of its run.
var LakehousePoll = 2 * time.Second

// ErrNoAirflow means the container has no AIRFLOW_ADMIN_PASSWORD.
var ErrNoAirflow = errors.New("AIRFLOW_ADMIN_PASSWORD is not set for newsroom-simulator: add it to .env and run make up")

// ErrResetOff means ALLOW_RESET is not true for newsroom-simulator.
var ErrResetOff = errors.New("reset is disabled: set ALLOW_RESET=true in .env and run make up")

// ErrNoGuardianKey means the container has no GUARDIAN_API_KEY.
var ErrNoGuardianKey = errors.New("GUARDIAN_API_KEY is not set for newsroom-simulator: add it to .env and run make up")

// VersionControl is the DVC side of the corpus; nil when DVC is off.
type VersionControl interface {
	Pull(ctx context.Context) error
	Commit(ctx context.Context) (string, error)
	Version() (string, error)
}

// Options are the parts of the backend. Guardian and DVC may be nil: then the corpus button reports
// what is missing instead of failing at start.
type Options struct {
	NewsroomURL string
	Corpus      *corpus.Reader
	Sections    sections.Map
	Guardian    corpus.Searcher
	DVC         VersionControl
	MaxCalls    int
	Now         func() time.Time
	Airflow     *airflow.Client
	AllowReset  bool
}

// Backend implements api.Backend.
type Backend struct {
	opts Options
	http *http.Client
}

// NewBackend returns the backend over opts.
func NewBackend(opts Options) *Backend {
	return &Backend{opts: opts, http: &http.Client{Timeout: HTTPTimeout}}
}

// Authorize asks article-service whether token is valid with a one-item draft list.
func (b *Backend) Authorize(ctx context.Context, token string) error {
	_, err := articleapi.NewWithToken(b.opts.NewsroomURL, token, b.http).List(ctx, "draft", 1)
	return err
}

// PublishAll returns the task of the "Publish all" button: build the answer key from the corpus as
// it is now, then publish every draft with the caller's token.
func (b *Backend) PublishAll(token string) jobs.Task {
	return func(ctx context.Context, report *replay.Report) error {
		index, err := corpus.BuildIndex(b.opts.Corpus)
		if err != nil {
			return err
		}
		client := articleapi.NewWithToken(b.opts.NewsroomURL, token, b.http)
		return replay.New(client, b.opts.Corpus, b.opts.Sections).Publish(ctx, index, 0, report)
	}
}

// InitOLTP returns the task of the "Init OLTP" button: empty the newsroom database through POST
// /admin/reset with the caller's token, then sync the corpus into it as drafts (SyncOLTP). The
// lakehouse sees the deletes and the new drafts as ordinary changes; Init lakehouse resets it.
func (b *Backend) InitOLTP(token string) jobs.Task {
	sync := b.SyncOLTP(token)
	return func(ctx context.Context, report *replay.Report) error {
		removed, err := articleapi.NewWithToken(b.opts.NewsroomURL, token, b.http).Reset(ctx)
		if err != nil {
			return err
		}
		report.AddN(DeletedArticles, removed.Articles)
		report.AddN(DeletedWriters, removed.Writers)
		return sync(ctx, report)
	}
}

// InitLakehouse returns the task of the "Init lakehouse" button: unpause and trigger the manual DAG
// lakehouse_init (pause newsroom_cdc_hourly, delete its runs, recreate the slot, empty the layers of
// the bucket lake, unpause), then follow the run until it ends. Needs ALLOW_RESET=true and the
// Airflow password; a failed run fails the job.
func (b *Backend) InitLakehouse() jobs.Task {
	return func(ctx context.Context, report *replay.Report) error {
		if !b.opts.AllowReset {
			return ErrResetOff
		}
		if b.opts.Airflow == nil {
			return ErrNoAirflow
		}
		session, err := b.opts.Airflow.Login(ctx)
		if err != nil {
			return err
		}
		if err := session.Unpause(ctx, LakehouseDag); err != nil {
			return err
		}
		run, err := session.Trigger(ctx, LakehouseDag)
		if err != nil {
			return err
		}
		report.Add(LakehouseRun, "")
		done, err := session.Wait(ctx, run, LakehousePoll, func(airflow.Run) {})
		if err != nil {
			return err
		}
		report.Add(done.State, "")
		if done.State != "success" {
			return fmt.Errorf("%s run %s %s: see the Airflow UI", LakehouseDag, done.RunID, done.State)
		}
		return nil
	}
}

// Lakehouse returns the lakehouse line of the admin panel from Airflow: whether newsroom_cdc_hourly
// is paused, its latest run and how many runs it has.
func (b *Backend) Lakehouse(ctx context.Context) (api.Lakehouse, error) {
	view := api.Lakehouse{AirflowSet: b.opts.Airflow != nil, AllowReset: b.opts.AllowReset}
	if b.opts.Airflow == nil {
		return view, nil
	}
	session, err := b.opts.Airflow.Login(ctx)
	if err != nil {
		return view, err
	}
	if view.CDCPaused, err = session.Paused(ctx, CDCDag); err != nil {
		return view, err
	}
	run, total, ok, err := session.Latest(ctx, CDCDag)
	if err != nil {
		return view, err
	}
	view.Runs = total
	if ok {
		view.LastRun = &api.LakehouseRun{RunID: run.RunID, State: run.State, IntervalEnd: run.DataIntervalEnd}
	}
	return view, nil
}

// SyncOLTP returns the task of the "Sync OLTP" button: a draft, through the API with the caller's
// token, for every corpus article in scope that the newsroom database does not hold yet, day by day
// in time order. Articles already there (draft or published) answer 200 and count as existing, so
// a rerun creates nothing; nothing is published. The corpus is read as it is when the job starts.
func (b *Backend) SyncOLTP(token string) jobs.Task {
	return func(ctx context.Context, report *replay.Report) error {
		days, err := b.opts.Corpus.Days()
		if err != nil {
			return err
		}
		client := articleapi.NewWithToken(b.opts.NewsroomURL, token, b.http)
		return replay.New(client, b.opts.Corpus, b.opts.Sections).Load(ctx, days, 0, report)
	}
}

// UpdateCorpus returns the task of the "Update Guardian data" button: download every missing day up to
// yesterday, refresh _corpus.json, and when days were added record and push the new DVC version. It
// never touches the newsroom database. The daily quota ends the job as failed (a person must wait for
// tomorrow); the run budget ends it as succeeded, and the next press goes on.
func (b *Backend) UpdateCorpus() jobs.Task {
	return func(ctx context.Context, report *replay.Report) error {
		if b.opts.Guardian == nil {
			return ErrNoGuardianKey
		}
		updater := corpus.NewUpdater(b.opts.Guardian, b.opts.Corpus.Root(), b.opts.MaxCalls, b.opts.Now)
		run, _, err := updater.Run(ctx, nil, func(outcome string) { report.Add(outcome, "") })
		report.AddN(APICalls, run.Calls)
		if run.Stopped != "" {
			report.Add(Stopped, run.Stopped)
		}
		if err != nil {
			return err
		}
		if len(run.Written) > 0 {
			if b.opts.DVC == nil {
				report.Add(DVCSkipped, "DVC is off (DVC_REPO unset): run make corpus-add dvc-push")
			} else if _, err := b.opts.DVC.Commit(ctx); err != nil {
				return err
			} else {
				report.Add(DVCPushed, "")
			}
		}
		if run.QuotaExhausted {
			return errors.New("the daily quota of the Guardian API is used up: press again tomorrow")
		}
		return nil
	}
}

// PullIfEmpty returns the task that restores the corpus with dvc pull, and true, when DVC is on and
// the corpus has no day yet (a fresh clone); otherwise false.
func (b *Backend) PullIfEmpty() (jobs.Task, bool) {
	days, err := b.opts.Corpus.Days()
	if b.opts.DVC == nil || err != nil || len(days) > 0 {
		return nil, false
	}
	return func(ctx context.Context, report *replay.Report) error {
		if err := b.opts.DVC.Pull(ctx); err != nil {
			return err
		}
		pulled, err := b.opts.Corpus.Days()
		report.AddN(DVCPulled, len(pulled))
		return err
	}, true
}

// Status returns the corpus state (the state file, or computed when there is none), the DVC version
// and which parts are configured.
func (b *Backend) Status() (api.Status, error) {
	state, ok, err := corpus.LoadState(b.opts.Corpus.Root())
	if err != nil {
		return api.Status{}, err
	}
	if !ok {
		if state, err = corpus.ComputeState(b.opts.Corpus); err != nil {
			return api.Status{}, err
		}
	}
	status := api.Status{Corpus: state, DVCEnabled: b.opts.DVC != nil, GuardianKeySet: b.opts.Guardian != nil}
	if b.opts.DVC != nil {
		status.DVCVersion, _ = b.opts.DVC.Version()
	}
	return status, nil
}

// CorpusDays returns the number of complete corpus days.
func (b *Backend) CorpusDays() (int, error) {
	days, err := b.opts.Corpus.Days()
	return len(days), err
}
