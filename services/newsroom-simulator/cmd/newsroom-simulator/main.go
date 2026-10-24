// Command newsroom-simulator replays the Guardian corpus through article-service (design F11, 6.2).
//
//	newsroom-simulator serve                                   # HTTP API behind newsroom-web (default)
//	newsroom-simulator load -from 2026-07-01 [-to …] [-limit 20] | -all
//	newsroom-simulator publish [-limit 10]                     # every draft: the "Publish all" button
//	newsroom-simulator corpus [-from D [-to D]] [-max-calls 300]  # Guardian days into the corpus
//	newsroom-simulator healthcheck                             # container probe (distroless, no curl)
//
// Settings come from the environment (package config). load and publish log in as ADMIN_USER with
// ADMIN_PASSWORD; serve acts with the token of the caller, runs DVC in DVC_REPO when it is set (dvc
// pull at start when the corpus is empty) and downloads with GUARDIAN_API_KEY; corpus needs the key. Without
// -from, corpus fills every missing day from the first corpus day to yesterday (UTC). Exit status 1
// when an article failed, the daily quota stopped the download, or the run could not start.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/airflow"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/api"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/app"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/articleapi"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/config"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/corpus"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/dvc"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/guardian"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/jobs"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/replay"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/sections"
)

// shutdownTimeout is how long requests in flight may run after a stop signal.
const shutdownTimeout = 10 * time.Second

// main runs the subcommand named by the first argument (serve when there is none) and exits with
// its status.
func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

// run dispatches args to a subcommand and returns the exit status; errors go to stderr.
func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	settings := config.FromEnv(getenv)
	command := "serve"
	if len(args) > 0 {
		command, args = args[0], args[1:]
	}
	var err error
	switch command {
	case "serve":
		err = serve(ctx, settings)
	case "load", "publish":
		var summary replay.Summary
		summary, err = cli(ctx, command, args, settings, stdout)
		if err == nil && summary.Counts[replay.Failed] > 0 {
			return 1
		}
	case "corpus":
		var report corpus.RunReport
		report, err = corpusRun(ctx, args, settings, time.Now(), stdout)
		if err == nil && report.QuotaExhausted {
			return 1
		}
	case "healthcheck":
		err = healthcheck(settings.Addr)
	default:
		err = fmt.Errorf("unknown command %q: use serve, load, publish, corpus or healthcheck", command)
	}
	if err != nil {
		fmt.Fprintln(stderr, "newsroom-simulator:", err)
		return 1
	}
	return 0
}

// options are the flags of load and publish.
type options struct {
	from, to string
	all      bool
	limit    int
}

// parseOptions reads the flags of command: load needs -from (with -to defaulting to it) or -all;
// publish takes no days.
func parseOptions(command string, args []string) (options, error) {
	var o options
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.IntVar(&o.limit, "limit", 0, "stop after this many created or published articles (0: no limit)")
	if command == "load" {
		fs.StringVar(&o.from, "from", "", "first corpus day, YYYY-MM-DD")
		fs.StringVar(&o.to, "to", "", "last corpus day (default: -from)")
		fs.BoolVar(&o.all, "all", false, "every day of the corpus")
	}
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	switch {
	case fs.NArg() > 0:
		return o, fmt.Errorf("%s: unexpected argument %q", command, fs.Arg(0))
	case o.limit < 0:
		return o, errors.New("-limit must not be negative")
	case command == "publish":
		return o, nil
	case o.all == (o.from != ""):
		return o, errors.New("load needs exactly one of -from and -all")
	case o.to != "" && o.from == "":
		return o, errors.New("-to needs -from")
	}
	if o.to == "" {
		o.to = o.from
	}
	from, err := time.Parse(time.DateOnly, o.from)
	if err != nil && !o.all {
		return o, fmt.Errorf("-from: %w", err)
	}
	to, err := time.Parse(time.DateOnly, o.to)
	if err != nil && !o.all {
		return o, fmt.Errorf("-to: %w", err)
	}
	if !o.all && to.Before(from) {
		return o, errors.New("-to is before -from")
	}
	return o, nil
}

// cli runs load or publish as the admin and prints the one-line summary and the example errors.
func cli(ctx context.Context, command string, args []string, s config.Settings, stdout io.Writer) (replay.Summary, error) {
	o, err := parseOptions(command, args)
	if err != nil {
		return replay.Summary{}, err
	}
	password, err := s.AdminPassword()
	if err != nil {
		return replay.Summary{}, err
	}
	sectionMap, err := sections.Load(s.SectionMap)
	if err != nil {
		return replay.Summary{}, err
	}
	reader := corpus.NewReader(s.CorpusRoot)
	client := articleapi.NewWithPassword(s.NewsroomURL, s.AdminUser, password, &http.Client{Timeout: app.HTTPTimeout})
	sim := replay.New(client, reader, sectionMap)
	report := &replay.Report{}
	scope := "all drafts"
	if command == "load" {
		days, err := chosenDays(reader, o)
		if err != nil {
			return replay.Summary{}, err
		}
		scope = fmt.Sprintf("%s..%s (%d days)", days[0].Format(time.DateOnly), days[len(days)-1].Format(time.DateOnly), len(days))
		err = sim.Load(ctx, days, o.limit, report)
		if err != nil {
			return replay.Summary{}, err
		}
	} else {
		index, err := corpus.BuildIndex(reader)
		if err != nil {
			return replay.Summary{}, err
		}
		if err := sim.Publish(ctx, index, o.limit, report); err != nil {
			return replay.Summary{}, err
		}
	}
	summary := report.Snapshot()
	fmt.Fprintf(stdout, "%s %s: %s\n", command, scope, summary)
	for _, e := range summary.Errors {
		fmt.Fprintln(stdout, e)
	}
	return summary, nil
}

// chosenDays returns the corpus days in the range of o, or all of them; an error when none is there.
func chosenDays(reader *corpus.Reader, o options) ([]time.Time, error) {
	days, err := reader.Days()
	if err != nil {
		return nil, err
	}
	var chosen []time.Time
	for _, d := range days {
		day := d.Format(time.DateOnly)
		if o.all || (o.from <= day && day <= o.to) {
			chosen = append(chosen, d)
		}
	}
	if len(chosen) == 0 {
		return nil, fmt.Errorf("no corpus days in the range under %s", reader.Root())
	}
	return chosen, nil
}

// corpusOptions are the flags of corpus.
type corpusOptions struct {
	from, to time.Time
	maxCalls int
}

// parseCorpus reads -from, -to (default yesterday) and -max-calls (default 300) against today: a day
// that is not finished in UTC would change after download, so it is refused.
func parseCorpus(args []string, today time.Time) (corpusOptions, error) {
	var from, to string
	o := corpusOptions{}
	fs := flag.NewFlagSet("corpus", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&from, "from", "", "first day, YYYY-MM-DD (default: every missing day)")
	fs.StringVar(&to, "to", "", "last day (default: yesterday, UTC)")
	fs.IntVar(&o.maxCalls, "max-calls", corpus.DefaultMaxCalls, "API calls this run may use (500 a day in total)")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	yesterday := corpus.Yesterday(today)
	o.to = yesterday
	if fs.NArg() > 0 {
		return o, fmt.Errorf("corpus: unexpected argument %q", fs.Arg(0))
	}
	if o.maxCalls < 1 {
		return o, errors.New("-max-calls must be at least 1")
	}
	if to != "" {
		if from == "" {
			return o, errors.New("-to needs -from")
		}
		d, err := time.Parse(time.DateOnly, to)
		if err != nil {
			return o, fmt.Errorf("-to: %w", err)
		}
		if d.After(yesterday) {
			return o, fmt.Errorf("-to must be before today (%s, UTC): an unfinished day would change after download", yesterday.AddDate(0, 0, 1).Format(time.DateOnly))
		}
		o.to = d
	}
	if from != "" {
		d, err := time.Parse(time.DateOnly, from)
		if err != nil {
			return o, fmt.Errorf("-from: %w", err)
		}
		if d.After(o.to) {
			return o, errors.New("-from is after -to")
		}
		o.from = d
	}
	return o, nil
}

// corpusRun downloads the chosen days (every missing day without -from), updates _corpus.json and
// prints the run summary and the corpus period.
func corpusRun(ctx context.Context, args []string, s config.Settings, now time.Time, stdout io.Writer) (corpus.RunReport, error) {
	o, err := parseCorpus(args, now)
	if err != nil {
		return corpus.RunReport{}, err
	}
	key, err := s.GuardianKey()
	if err != nil {
		return corpus.RunReport{}, err
	}
	client, err := guardian.NewClient(key, s.GuardianURL, &http.Client{Timeout: 30 * time.Second}, guardian.DefaultRateLimit(), guardian.DefaultRetry())
	if err != nil {
		return corpus.RunReport{}, err
	}
	var days []time.Time
	if !o.from.IsZero() {
		days = corpus.Range(o.from, o.to)
	}
	report, state, runErr := corpus.NewUpdater(client, s.CorpusRoot, o.maxCalls, time.Now).Run(ctx, days, func(string) {})
	fmt.Fprintln(stdout, report.Summary())
	if state.FirstDay != "" {
		fmt.Fprintf(stdout, "corpus %s..%s: %d days, %d missing, %d articles\n", state.FirstDay, state.LastDay, state.Days, len(state.MissingDays), state.Articles)
	}
	return report, runErr
}

// serve runs the HTTP API until ctx ends; jobs run under ctx too, so a stop cancels them.
func serve(ctx context.Context, s config.Settings) error {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	sectionMap, err := sections.Load(s.SectionMap)
	if err != nil {
		return err
	}
	backend, err := newBackend(s, sectionMap)
	if err != nil {
		return err
	}
	runner := jobs.NewRunner(ctx, log, time.Now)
	if task, ok := backend.PullIfEmpty(); ok {
		log.Info("corpus is empty: dvc pull")
		runner.Start("dvc-pull", task)
	}
	mux := http.NewServeMux()
	api.New(mux, api.NewServer(backend, runner))
	server := &http.Server{
		Addr:              s.Addr,
		Handler:           api.LogRequests(log, mux),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	log.Info("newsroom-simulator starting", "settings", s.String())
	failed := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", s.Addr, "docs", "/simulator/docs")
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

// newBackend builds the server backend: the Airflow client when AIRFLOW_ADMIN_PASSWORD is set, the
// Guardian client when GUARDIAN_API_KEY is set, DVC when DVC_REPO is set (the corpus must then lie inside that repository).
func newBackend(s config.Settings, sectionMap sections.Map) (*app.Backend, error) {
	opts := app.Options{
		NewsroomURL: s.NewsroomURL,
		Corpus:      corpus.NewReader(s.CorpusRoot),
		Sections:    sectionMap,
		MaxCalls:    corpus.DefaultMaxCalls,
		Now:         time.Now,
		AllowReset:  s.AllowReset,
	}
	if password, err := s.AirflowPassword(); err == nil {
		opts.Airflow = airflow.New(s.AirflowURL, s.AirflowUser, password, &http.Client{Timeout: 10 * time.Second})
	}
	if key, err := s.GuardianKey(); err == nil {
		client, err := guardian.NewClient(key, s.GuardianURL, &http.Client{Timeout: 30 * time.Second}, guardian.DefaultRateLimit(), guardian.DefaultRetry())
		if err != nil {
			return nil, err
		}
		opts.Guardian = client
	}
	if s.DVCRepo != "" {
		target, err := filepath.Rel(s.DVCRepo, s.CorpusRoot)
		if err != nil || strings.HasPrefix(target, "..") {
			return nil, fmt.Errorf("CORPUS_ROOT %s is not inside DVC_REPO %s", s.CorpusRoot, s.DVCRepo)
		}
		opts.DVC = dvc.NewCorpus(dvc.NewCLI(s.DVCRepo), s.DVCRepo, target)
	}
	return app.NewBackend(opts), nil
}

// healthcheck calls GET /simulator/healthz on the port of addr at 127.0.0.1 and returns an error
// unless it answers 200 within two seconds.
func healthcheck(addr string) error {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	client := http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://" + net.JoinHostPort("127.0.0.1", port) + "/simulator/healthz")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("/simulator/healthz answered %s", resp.Status)
	}
	return nil
}
