// Package testdb gives integration tests a throwaway PostgreSQL database on the compose server
// (make up). Each call creates a database newsroom_test_<random> and drops it when the test ends.
// Tests skip when POSTGRES_* is unset or the server is not running.
package testdb

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"os"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/config"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/migrate"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/migrations"
)

// Empty creates an empty database and returns its connection string.
func Empty(t testing.TB) string {
	t.Helper()
	settings, err := config.FromEnv(os.Getenv)
	if err != nil {
		t.Skipf("PostgreSQL is not configured: %v", err)
	}
	server, err := sql.Open("pgx", settings.DSN("postgres"))
	if err != nil {
		t.Fatal(err)
	}
	if err := server.PingContext(context.Background()); err != nil {
		server.Close()
		t.Skip("PostgreSQL is not running; run make up")
	}
	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	name := "newsroom_test_" + hex.EncodeToString(suffix)
	if _, err := server.Exec(`CREATE DATABASE "` + name + `"`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := server.Exec(`DROP DATABASE "` + name + `" WITH (FORCE)`); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
		server.Close()
	})
	return settings.DSN(name)
}

// Migrated creates a database with every migration applied and returns its connection string.
func Migrated(t testing.TB) string {
	t.Helper()
	dsn := Empty(t)
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	migrator, err := migrate.New(db, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.Up(context.Background()); err != nil {
		t.Fatal(err)
	}
	return dsn
}
