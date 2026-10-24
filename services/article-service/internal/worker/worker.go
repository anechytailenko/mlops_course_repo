// Package worker runs suggestion-worker (design F3): every interval it asks the Suggester to
// classify the oldest drafts without a suggestion, logs what the round did, and stops when its
// context ends. The queue is the articles table itself, so a restart loses nothing.
package worker

import (
	"context"
	"log/slog"
	"time"

	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/service"
)

// Rounder runs one round of suggestions; *service.Suggester implements it.
type Rounder interface {
	RunRound(ctx context.Context, limit int) (service.Round, error)
}

// Worker repeats rounds of one Rounder.
type Worker struct {
	rounds   Rounder
	interval time.Duration
	batch    int
	log      *slog.Logger
}

// New takes the rounder, the pause between rounds, the drafts per round and the logger.
func New(r Rounder, interval time.Duration, batch int, log *slog.Logger) *Worker {
	return &Worker{rounds: r, interval: interval, batch: batch, log: log}
}

// Run starts a round at once and then every interval until ctx ends; a full batch starts the next
// round without waiting, so a backlog drains at the classifier's speed. A failed round is logged
// and retried, never fatal. Returns nil when ctx ends.
func (w *Worker) Run(ctx context.Context) error {
	for {
		r, err := w.rounds.RunRound(ctx, w.batch)
		switch {
		case ctx.Err() != nil:
			return nil
		case err != nil:
			w.log.ErrorContext(ctx, "suggestion round failed", "err", err)
		case r != service.Round{}:
			w.log.InfoContext(ctx, "suggestion round", "suggested", r.Suggested, "discarded", r.Discarded, "failed", r.Failed)
		}
		if err == nil && r.Suggested+r.Discarded == w.batch {
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(w.interval):
		}
	}
}
