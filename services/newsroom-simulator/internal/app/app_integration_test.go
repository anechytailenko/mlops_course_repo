//go:build integration

package app

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/articleapi"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/config"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/corpus"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/corpus/corpustest"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/replay"
	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/sections"
)

// live returns the settings and the admin password; skips when ADMIN_PASSWORD is unset or
// article-service is down (make up).
func live(t *testing.T) (config.Settings, string) {
	t.Helper()
	s := config.FromEnv(os.Getenv)
	password, err := s.AdminPassword()
	if err != nil {
		t.Skip("ADMIN_PASSWORD is not set")
	}
	resp, err := http.Get(s.NewsroomURL + "/healthz")
	if err != nil {
		t.Skipf("article-service is not available at %s: run make up", s.NewsroomURL)
	}
	resp.Body.Close()
	return s, password
}

// newsroom connects to the newsroom database for the cleanup; skips when POSTGRES_* is unset. The
// simulator itself never touches the database: only this test does, to leave the demo as it was.
func newsroom(t *testing.T) *pgx.Conn {
	t.Helper()
	user, password := os.Getenv("POSTGRES_USER"), os.Getenv("POSTGRES_PASSWORD")
	if user == "" || password == "" {
		t.Skip("POSTGRES_USER or POSTGRES_PASSWORD is not set")
	}
	host, port := os.Getenv("POSTGRES_HOST"), os.Getenv("POSTGRES_PORT")
	if host == "" {
		host = "localhost"
	}
	if port == "" {
		port = "5432"
	}
	dsn := fmt.Sprintf("postgres://%s:%s@%s:%s/newsroom", url.PathEscape(user), url.PathEscape(password), host, port)
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Skipf("PostgreSQL is not available: %v", err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}

// TestLoadThenPublishAllOverHTTP: the fixture day goes through load as the admin (two drafts of their
// Guardian authors, one out of scope, a rerun creates nothing), then through the "Publish all" task
// with the admin's token: a deleted draft comes back through "Sync OLTP" and the other counts as
// existing; then "Publish all" gives both drafts their Guardian class. The rows are removed afterwards.
func TestLoadThenPublishAllOverHTTP(t *testing.T) {
	s, password := live(t)
	db := newsroom(t)
	ctx := context.Background()
	root := t.TempDir()
	corpustest.Write(t, root, corpustest.Day, true, corpustest.Results(t))
	reader := corpus.NewReader(root)
	articles, _ := reader.Articles(corpustest.Day)
	ids, authors := []string{}, []string{}
	for _, a := range articles {
		ids, authors = append(ids, a.ID), append(authors, a.AuthorID)
	}
	var existing int
	db.QueryRow(ctx, "SELECT count(*) FROM articles WHERE id = ANY($1)", ids).Scan(&existing)
	if existing > 0 {
		t.Skip("fixture articles already exist in newsroom; not touching them")
	}
	var before []string
	rows, _ := db.Query(ctx, "SELECT id FROM users WHERE id = ANY($1)", authors)
	before, _ = pgx.CollectRows(rows, pgx.RowTo[string])
	t.Cleanup(func() {
		db.Exec(ctx, "DELETE FROM articles WHERE id = ANY($1)", ids)
		db.Exec(ctx, "DELETE FROM users WHERE id = ANY($1) AND NOT id = ANY($2)", authors, before)
	})

	m, err := sections.Load(corpustest.SectionMap())
	if err != nil {
		t.Fatal(err)
	}
	hc := &http.Client{Timeout: 10 * time.Second}
	admin := articleapi.NewWithPassword(s.NewsroomURL, s.AdminUser, password, hc)
	sim := replay.New(admin, reader, m)
	for _, want := range []string{"created 2, out_of_scope 1", "existing 2, out_of_scope 1"} {
		report := &replay.Report{}
		if err := sim.Load(ctx, []time.Time{corpustest.Day}, 0, report); err != nil {
			t.Fatal(err)
		}
		if got := report.Snapshot().String(); got != want {
			t.Fatalf("load: %s, want %s", got, want)
		}
	}
	tech := articles[2].ID
	if a, _, _ := admin.Get(ctx, tech); a.AuthorID != "profile/josh-taylor" {
		t.Fatalf("author %q", a.AuthorID)
	}

	token := login(t, s.NewsroomURL, s.AdminUser, password)
	backend := NewBackend(Options{NewsroomURL: s.NewsroomURL, Corpus: reader, Sections: m, Now: time.Now})
	if err := backend.Authorize(ctx, token); err != nil {
		t.Fatal(err)
	}
	if err := backend.Authorize(ctx, "not-a-token"); articleapi.StatusOf(err) != 401 {
		t.Fatalf("bad token: %v", err)
	}
	db.Exec(ctx, "DELETE FROM articles WHERE id = $1", tech)
	synced := &replay.Report{}
	if err := backend.SyncOLTP(token)(ctx, synced); err != nil {
		t.Fatal(err)
	}
	if got := synced.Snapshot().String(); got != "created 1, existing 1, out_of_scope 1" {
		t.Fatalf("sync: %s", got)
	}
	report := &replay.Report{}
	if err := backend.PublishAll(token)(ctx, report); err != nil {
		t.Fatal(err)
	}
	if n := report.Total(replay.Published); n != 2 {
		t.Fatalf("published %d: %s", n, report.Snapshot())
	}
	stored, _, _ := admin.Get(ctx, tech)
	if stored.Status != "published" || stored.Section != "science-tech" || stored.PublishedBy != "admin" {
		t.Fatalf("%+v", stored)
	}
	var role string
	db.QueryRow(ctx, "SELECT role FROM users WHERE id = 'profile/josh-taylor'").Scan(&role)
	if role != "writer" {
		t.Fatalf("role %q", role)
	}
}

// login returns a token of user, as newsroom-web gets it.
func login(t *testing.T, base, user, password string) string {
	t.Helper()
	token, err := articleapi.NewWithPassword(base, user, password, http.DefaultClient).Token(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return token
}
