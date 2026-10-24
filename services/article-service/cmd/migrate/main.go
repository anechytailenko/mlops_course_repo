// Command migrate applies or reverts the newsroom schema (design 5.2).
//
// Usage: migrate [-db newsroom] up|down|version
// Connection settings come from POSTGRES_* in the environment (make migrate loads .env).
package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"os"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/config"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/migrate"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/migrations"
)

// main runs the command and exits with status 1 on any error.
func main() {
	if err := run(context.Background(), os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "migrate:", err)
		os.Exit(1)
	}
}

// run parses the flags, connects to the database and executes one action.
func run(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("migrate", flag.ContinueOnError)
	database := flags.String("db", config.NewsroomDatabase, "target database")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 1 {
		return fmt.Errorf("usage: migrate [-db name] up|down|version")
	}
	settings, err := config.FromEnv(os.Getenv)
	if err != nil {
		return err
	}
	db, err := sql.Open("pgx", settings.DSN(*database))
	if err != nil {
		return err
	}
	defer db.Close()
	migrator, err := migrate.New(db, migrations.FS)
	if err != nil {
		return err
	}
	return execute(ctx, migrator, flags.Arg(0), fmt.Sprintf("%s/%s", settings, *database))
}

// execute performs up, down or version on the migrator and prints the outcome.
func execute(ctx context.Context, m *migrate.Migrator, action, target string) error {
	switch action {
	case "up":
		applied, err := m.Up(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("%s: applied %d migration(s)\n", target, applied)
	case "down":
		if err := m.Reset(ctx); err != nil {
			return err
		}
		fmt.Printf("%s: reverted all migrations\n", target)
	case "version":
		version, err := m.Version(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("%s: version %d\n", target, version)
	default:
		return fmt.Errorf("unknown action %q: want up, down or version", action)
	}
	return nil
}
