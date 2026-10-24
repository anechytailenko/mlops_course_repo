// Command worker runs suggestion-worker (design F3, 6.2): it polls database newsroom for drafts
// without a suggestion, asks classifier-service for each and stores the answer if the draft is
// unchanged. Settings: POSTGRES_*, CLASSIFIER_URL, CLASSIFIER_TOKEN, WORKER_INTERVAL, WORKER_BATCH.
// Without CLASSIFIER_URL it waits idle until stopped, because there is nothing to ask.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/classifier"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/config"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/service"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/store"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/worker"
)

// main sets the JSON logger, runs the worker until SIGINT or SIGTERM and exits 1 on error.
func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(log)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, log); err != nil {
		log.Error("suggestion-worker stopped", "err", err)
		os.Exit(1)
	}
}

// run reads the settings, connects to newsroom and runs rounds until ctx ends.
func run(ctx context.Context, log *slog.Logger) error {
	db, err := config.FromEnv(os.Getenv)
	if err != nil {
		return err
	}
	settings, err := config.WorkerFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	if settings.Classifier.URL == "" {
		log.Info("suggestion-worker idle: CLASSIFIER_URL is not set")
		<-ctx.Done()
		return nil
	}
	pool, err := pgxpool.New(ctx, db.DSN(config.NewsroomDatabase))
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		return fmt.Errorf("database %s on %s: %w", config.NewsroomDatabase, db, err)
	}
	c := classifier.NewHTTP(settings.Classifier.URL, settings.Classifier.Token(), classifier.DefaultTimeout)
	log.Info("suggestion-worker starting", "classifier", settings.Classifier.String(), "interval", settings.Interval.String(), "batch", settings.Batch)
	return worker.New(service.NewSuggester(store.New(pool), c), settings.Interval, settings.Batch, log).Run(ctx)
}
