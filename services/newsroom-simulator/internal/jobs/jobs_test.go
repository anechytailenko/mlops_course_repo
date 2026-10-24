package jobs

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/replay"
)

// runner returns a runner with a discarded log and a clock that moves one second per call.
func runner() *Runner {
	t0 := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	n := 0
	return NewRunner(context.Background(), slog.New(slog.NewTextHandler(io.Discard, nil)), func() time.Time {
		n++
		return t0.Add(time.Duration(n) * time.Second)
	})
}

// TestJobRunsInTheBackgroundAndReportsProgress: Start returns a running view at once; once the task
// ends, the current job has succeeded with its counts and an end time.
func TestJobRunsInTheBackgroundAndReportsProgress(t *testing.T) {
	r := runner()
	if _, ok := r.Current(); ok {
		t.Fatal("a job before any start")
	}
	release := make(chan struct{})
	view, err := r.Start("publish", func(ctx context.Context, rep *replay.Report) error {
		rep.Add(replay.Published, "")
		<-release
		return nil
	})
	if err != nil || view.State != Running || view.ID != 1 || view.Kind != "publish" {
		t.Fatalf("%+v %v", view, err)
	}
	if _, err := r.Start("publish", nil); !errors.Is(err, ErrBusy) {
		t.Fatalf("second start: %v", err)
	}
	close(release)
	r.Wait()
	done, _ := r.Current()
	if done.State != Succeeded || done.Counts[replay.Published] != 1 || done.FinishedAt == nil || !done.FinishedAt.After(done.StartedAt) {
		t.Fatalf("%+v", done)
	}
}

// TestFailedJobKeepsItsErrorAndANewOneCanStart: the error of a task is in the view, and the runner
// accepts the next job with the next id.
func TestFailedJobKeepsItsErrorAndANewOneCanStart(t *testing.T) {
	r := runner()
	r.Start("publish", func(context.Context, *replay.Report) error { return errors.New("article-service unreachable") })
	r.Wait()
	failed, _ := r.Current()
	if failed.State != Failed || failed.Error != "article-service unreachable" {
		t.Fatalf("%+v", failed)
	}
	next, err := r.Start("publish", func(context.Context, *replay.Report) error { return nil })
	if err != nil || next.ID != 2 {
		t.Fatalf("%+v %v", next, err)
	}
	r.Wait()
}
