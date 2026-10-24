// Command article-service serves the Newsroom HTTP API (design 6.2, 7.2) on HTTP_ADDR (default :8080).
//
// It is the composition root: it reads settings from the environment (POSTGRES_*, JWT_SECRET,
// WRITER_PASSWORD, HTTP_ADDR, JWT_TTL, CLASSIFIER_URL, CLASSIFIER_TOKEN), connects to the newsroom
// database, wires store → service → api, adds the
// /healthz and /ready probes and stops gracefully on SIGINT or SIGTERM. Usage: make run.
//
// "article-service healthcheck" asks the running service for /ready and exits 0 or 1: the
// container image is distroless (no shell, no curl), so Docker's healthcheck calls the binary itself.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/api"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/auth"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/classifier"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/config"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/service"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/store"
)

// shutdownTimeout is how long requests in flight may run after a stop signal.
const shutdownTimeout = 10 * time.Second

// main sets the JSON logger, runs the service until a signal and exits with status 1 on error;
// with the argument healthcheck it runs the probe instead.
func main() {
	if len(os.Args) == 2 && os.Args[1] == "healthcheck" {
		if err := healthcheck(os.Getenv("HTTP_ADDR")); err != nil {
			fmt.Fprintln(os.Stderr, "healthcheck:", err)
			os.Exit(1)
		}
		return
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(log)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, log); err != nil {
		log.Error("article-service stopped", "err", err)
		os.Exit(1)
	}
}

// run reads the settings, connects to the database, builds the handler and serves until ctx ends.
func run(ctx context.Context, log *slog.Logger) error {
	db, err := config.FromEnv(os.Getenv)
	if err != nil {
		return err
	}
	settings, err := config.ServiceFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	tokens, err := auth.New(settings.Secret(), settings.TokenTTL, time.Now)
	if err != nil {
		return err
	}
	pool, err := connect(ctx, db)
	if err != nil {
		return err
	}
	defer pool.Close()
	server := &http.Server{
		Addr:              settings.Addr,
		Handler:           handler(log, pool, tokens, newClassifier(settings.Classifier), writerHasher(settings.WriterPassword()), settings.AllowReset),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	log.Info("article-service starting", "settings", settings.String(), "database", db.String())
	return serve(ctx, log, server)
}

// healthcheck calls GET /ready on the port of addr (default :8080) at 127.0.0.1 and returns an
// error unless it answers 200 within two seconds.
func healthcheck(addr string) error {
	if addr == "" {
		addr = config.DefaultAddr
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	client := http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://" + net.JoinHostPort("127.0.0.1", port) + "/ready")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("/ready answered %s", resp.Status)
	}
	return nil
}

// connect opens the pool on the newsroom database and pings it, so a wrong setting fails at start.
func connect(ctx context.Context, db config.Postgres) (*pgxpool.Pool, error) {
	pool, err := pgxpool.New(ctx, db.DSN(config.NewsroomDatabase))
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("database %s on %s: %w", config.NewsroomDatabase, db, err)
	}
	return pool, nil
}

// newClassifier returns the HTTP client of classifier-service (1 s timeout, F3), or
// classifier.Disabled when CLASSIFIER_URL is not set: on-demand suggestions then answer 503.
func newClassifier(c config.Classifier) classifier.Classifier {
	if c.URL == "" {
		return classifier.Disabled{}
	}
	return classifier.NewHTTP(c.URL, c.Token(), classifier.DefaultTimeout)
}

// writerHasher returns the hasher of new writers: a fresh bcrypt hash of the shared password each call.
func writerHasher(password string) service.Hasher {
	return func() (string, error) { return auth.HashPassword(password) }
}

// handler wires store → service → api on one mux (the reset only when allowReset), adds the probes
// and wraps it in request logging.
func handler(log *slog.Logger, pool *pgxpool.Pool, tokens *auth.Tokens, c classifier.Classifier, hash service.Hasher, allowReset bool) http.Handler {
	repo := store.New(pool)
	mux := http.NewServeMux()
	api.New(mux, api.NewServer(repo, tokens, service.New(repo, c, hash).WithReset(allowReset)), tokens)
	api.MountHealth(mux, pool)
	return api.LogRequests(log, mux)
}

// serve runs server until ctx is cancelled, then lets requests in flight finish within shutdownTimeout.
func serve(ctx context.Context, log *slog.Logger, server *http.Server) error {
	failed := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", server.Addr, "docs", "/docs")
		if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			failed <- err
		}
		close(failed)
	}()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	return server.Shutdown(shutdownCtx)
}
