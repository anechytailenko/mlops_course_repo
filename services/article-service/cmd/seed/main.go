// Command seed creates the users admin and staff in database newsroom (design 6.4), with bcrypt
// hashes of ADMIN_PASSWORD and WRITER_PASSWORD. Usage: make seed, or the compose job article-seed.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/config"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/seed"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/store"
)

// main runs the seed and exits with status 1 on error.
func main() {
	if err := run(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, "seed:", err)
		os.Exit(1)
	}
}

// run reads the settings, connects to newsroom and prints one line per seeded user.
func run(ctx context.Context) error {
	db, err := config.FromEnv(os.Getenv)
	if err != nil {
		return err
	}
	passwords, err := config.SeedFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, db.DSN(config.NewsroomDatabase))
	if err != nil {
		return err
	}
	defer pool.Close()
	report, err := seed.Run(ctx, seed.Passwords{Admin: passwords.AdminPassword(), Writer: passwords.WriterPassword()}, store.New(pool))
	for _, line := range report {
		fmt.Println(line)
	}
	return err
}
