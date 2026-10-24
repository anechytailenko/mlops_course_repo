package worker

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/service"
)

// scripted returns the next round of a script and cancels the context when the script ends.
type scripted struct {
	rounds []service.Round
	errs   []error
	cancel context.CancelFunc
	calls  int
}

// RunRound returns the next scripted answer.
func (s *scripted) RunRound(context.Context, int) (service.Round, error) {
	i := s.calls
	s.calls++
	if i >= len(s.rounds) {
		s.cancel()
		return service.Round{}, nil
	}
	return s.rounds[i], s.errs[i]
}

// TestRunDrainsBacklogAndSurvivesErrors checks that full batches run back to back, a failed round
// does not stop the worker, and Run returns nil when the context ends.
func TestRunDrainsBacklogAndSurvivesErrors(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s := &scripted{
		rounds: []service.Round{{Suggested: 2}, {Suggested: 1, Discarded: 1}, {}, {Failed: 1}},
		errs:   []error{nil, nil, errors.New("database down"), nil},
		cancel: cancel,
	}
	start := time.Now()
	if err := New(s, 10*time.Millisecond, 2, slog.New(slog.NewTextHandler(io.Discard, nil))).Run(ctx); err != nil {
		t.Fatal(err)
	}
	if s.calls != 5 || time.Since(start) > 2*time.Second {
		t.Fatalf("%d rounds in %s", s.calls, time.Since(start))
	}
}
