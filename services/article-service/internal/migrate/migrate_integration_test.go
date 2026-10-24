//go:build integration

package migrate_test

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/migrate"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/newsroom"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/testdb"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/migrations"
)

// fixture is one throwaway database migrated to the newest version.
type fixture struct {
	db       *sql.DB
	migrator *migrate.Migrator
}

// newFixture takes an empty throwaway database (testdb.Empty) and migrates it up.
func newFixture(t *testing.T) fixture {
	t.Helper()
	db, err := sql.Open("pgx", testdb.Empty(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	migrator, err := migrate.New(db, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.Up(context.Background()); err != nil {
		t.Fatal(err)
	}
	return fixture{db: db, migrator: migrator}
}

// mustExec runs one statement and fails the test on error.
func mustExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// column returns the first column of every row of a query.
func column(t *testing.T, db *sql.DB, query string, args ...any) []string {
	t.Helper()
	rows, err := db.Query(query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var values []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatal(err)
		}
		values = append(values, value)
	}
	slices.Sort(values)
	return values
}

// writerID is the user every schema test inserts.
const writerID = "profile/jane-doe"

// addWriter inserts a writer with a bcrypt-shaped hash and returns its id.
func addWriter(t *testing.T, db *sql.DB) string {
	t.Helper()
	mustExec(t, db, `INSERT INTO users (id, name, role, password_hash) VALUES ($1, 'Jane Doe', 'writer', '$2a$10$x')`, writerID)
	return writerID
}

// violated returns the name of the constraint an insert broke, or "" if it succeeded.
func violated(db *sql.DB, query string, args ...any) string {
	_, err := db.Exec(query, args...)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.ConstraintName
	}
	return ""
}

// TestCreatesOnlyCurrentStateTables checks that no history, event or outbox table exists.
func TestCreatesOnlyCurrentStateTables(t *testing.T) {
	f := newFixture(t)
	got := column(t, f.db, `SELECT table_name FROM information_schema.tables WHERE table_schema = 'public'`)
	want := []string{"article_assets", "articles", "goose_db_version", "sections", "users"}
	if !slices.Equal(got, want) {
		t.Fatalf("tables %v, want %v", got, want)
	}
}

// TestSectionsMatchGo checks that the seeded rows equal newsroom.Sections.
func TestSectionsMatchGo(t *testing.T) {
	f := newFixture(t)
	got := column(t, f.db, `SELECT id || '=' || name FROM sections`)
	var want []string
	for _, s := range newsroom.Sections {
		want = append(want, s.ID+"="+s.Name)
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("sections %v, want %v", got, want)
	}
}

// TestChecksMatchGoEnums checks that the SQL CHECKs allow exactly the Go statuses and roles.
func TestChecksMatchGoEnums(t *testing.T) {
	f := newFixture(t)
	definition := func(name string) string {
		var def string
		err := f.db.QueryRow(`SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = $1`, name).Scan(&def)
		if err != nil {
			t.Fatal(err)
		}
		return def
	}
	allowed := func(def string) []string {
		var values []string
		for _, m := range regexp.MustCompile(`'([a-z_]+)'`).FindAllStringSubmatch(def, -1) {
			values = append(values, m[1])
		}
		slices.Sort(values)
		return values
	}
	var statuses, roles []string
	for _, s := range newsroom.Statuses {
		statuses = append(statuses, string(s))
	}
	for _, r := range newsroom.Roles {
		roles = append(roles, string(r))
	}
	slices.Sort(statuses)
	slices.Sort(roles)
	if got := allowed(definition("ck_articles_status")); !slices.Equal(got, statuses) {
		t.Errorf("ck_articles_status allows %v, want %v", got, statuses)
	}
	if got := allowed(definition("ck_users_role")); !slices.Equal(got, roles) {
		t.Errorf("ck_users_role allows %v, want %v", got, roles)
	}
}

// TestArticlesSendFullRowsToCDC checks REPLICA IDENTITY FULL, the publication's tables, and that
// users.password_hash is left out of the CDC stream by the column list.
func TestArticlesSendFullRowsToCDC(t *testing.T) {
	f := newFixture(t)
	var identity string
	if err := f.db.QueryRow(`SELECT relreplident::text FROM pg_class WHERE relname = 'articles'`).Scan(&identity); err != nil {
		t.Fatal(err)
	}
	if identity != "f" {
		t.Fatalf("replica identity %q, want f (full)", identity)
	}
	got := column(t, f.db, `SELECT tablename FROM pg_publication_tables WHERE pubname = $1`, newsroom.CDCPublication)
	want := slices.Sorted(slices.Values(newsroom.CDCTables))
	if !slices.Equal(got, want) {
		t.Fatalf("published %v, want %v", got, want)
	}
	userColumns := column(t, f.db, `SELECT unnest(attnames) FROM pg_publication_tables WHERE pubname = $1 AND tablename = 'users'`, newsroom.CDCPublication)
	if !slices.Equal(userColumns, slices.Sorted(slices.Values(newsroom.CDCUserColumns))) {
		t.Fatalf("users columns in CDC %v, want %v", userColumns, newsroom.CDCUserColumns)
	}
}

// TestNewArticleDefaults checks status draft, lock_version 1, an empty body and no suggestion.
func TestNewArticleDefaults(t *testing.T) {
	f := newFixture(t)
	var status, body string
	var lock int
	var suggested sql.NullString
	err := f.db.QueryRow(
		`INSERT INTO articles (id, author_id, headline) VALUES ('environment/2026/oct/02/heatwave', $1, 'Heatwave closes schools')
		 RETURNING status, lock_version, body, suggested_section`,
		addWriter(t, f.db),
	).Scan(&status, &lock, &body, &suggested)
	if err != nil {
		t.Fatal(err)
	}
	if status != "draft" || lock != 1 || body != "" || suggested.Valid {
		t.Fatalf("got (%s, %d, %q, %v)", status, lock, body, suggested)
	}
}

// TestUnsuggestedDraftsHaveAPartialIndex checks the queue index of suggestion-worker.
func TestUnsuggestedDraftsHaveAPartialIndex(t *testing.T) {
	f := newFixture(t)
	var def string
	if err := f.db.QueryRow(`SELECT indexdef FROM pg_indexes WHERE indexname = 'ix_articles_unsuggested_drafts'`).Scan(&def); err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`WHERE .*status = 'draft'.*suggested_section IS NULL`).MatchString(def) {
		t.Fatalf("index %s", def)
	}
}

// TestConstraintsRejectBadRows checks each rule of design 5.2 by the constraint it raises.
func TestConstraintsRejectBadRows(t *testing.T) {
	f := newFixture(t)
	author := addWriter(t, f.db)
	now := time.Now().Add(time.Hour)
	mustExec(t, f.db, `INSERT INTO articles (id, author_id, headline) VALUES ('science/2026/oct/23/a', $1, 'a')`, author)
	cases := []struct {
		name, want, query string
		args              []any
	}{
		{"unknown status", "ck_articles_status",
			`INSERT INTO articles (id, author_id, headline, status) VALUES ('science/x/1', $1, 'x', 'in_review')`,
			[]any{author}},
		{"published without section", "ck_articles_published_has_section",
			`INSERT INTO articles (id, author_id, headline, status, published_at, published_by) VALUES ('science/x/2', $1, 'x', 'published', $2, $1)`,
			[]any{author, now}},
		{"draft with a section", "ck_articles_published_has_section",
			`INSERT INTO articles (id, author_id, headline, section_id) VALUES ('science/x/3', $1, 'x', 'sport')`,
			[]any{author}},
		{"half a suggestion", "ck_articles_suggestion_complete",
			`INSERT INTO articles (id, author_id, headline, suggested_section) VALUES ('science/x/4', $1, 'x', 'sport')`,
			[]any{author}},
		{"unknown section", "fk_articles_section_id_sections",
			`INSERT INTO articles (id, author_id, headline, status, section_id, published_by, published_at)
			 VALUES ('science/x/5', $1, 'x', 'published', 'weather', $1, $2)`,
			[]any{author, now}},
		{"published before created", "ck_articles_published_at_after_created_at",
			`INSERT INTO articles (id, author_id, headline, status, section_id, published_by, published_at, created_at)
			 VALUES ('science/x/7', $1, 'x', 'published', 'sport', $1, $2, $3)`,
			[]any{author, now.Add(-2 * time.Hour), now}},
		{"unknown author", "fk_articles_author_id_users",
			`INSERT INTO articles (id, author_id, headline) VALUES ('science/x/6', 'profile/nobody', 'x')`, nil},
		{"duplicate Guardian id", "pk_articles",
			`INSERT INTO articles (id, author_id, headline) VALUES ('science/2026/oct/23/a', $1, 'b')`,
			[]any{author}},
		{"article id without slash", "ck_articles_id_format",
			`INSERT INTO articles (id, author_id, headline) VALUES ('brick-wall', $1, 'x')`,
			[]any{author}},
		{"unknown role", "ck_users_role",
			`INSERT INTO users (id, name, role, password_hash) VALUES ('bob', 'Bob', 'editor', '$2a$10$x')`, nil},
		{"plain-text password", "ck_users_password_hash_bcrypt",
			`INSERT INTO users (id, name, role, password_hash) VALUES ('bob', 'Bob', 'writer', 'secret')`, nil},
		{"user id with a space", "ck_users_id_format",
			`INSERT INTO users (id, name, role, password_hash) VALUES ('profile/bob smith', 'Bob', 'writer', '$2a$10$x')`, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := violated(f.db, c.query, c.args...); got != c.want {
				t.Fatalf("violated %q, want %q", got, c.want)
			}
		})
	}
}

// TestDeletingArticleDeletesAssets checks ON DELETE CASCADE, used by takedowns.
func TestDeletingArticleDeletesAssets(t *testing.T) {
	f := newFixture(t)
	var article string
	if err := f.db.QueryRow(`INSERT INTO articles (id, author_id, headline) VALUES ('science/x/1', $1, 'x') RETURNING id`, addWriter(t, f.db)).Scan(&article); err != nil {
		t.Fatal(err)
	}
	mustExec(t, f.db, `INSERT INTO article_assets (article_id, s3_key, content_type) VALUES ($1, 'media/x.jpg', 'image/jpeg')`, article)
	mustExec(t, f.db, `DELETE FROM articles WHERE id = $1`, article)
	if left := column(t, f.db, `SELECT s3_key FROM article_assets`); len(left) != 0 {
		t.Fatalf("assets left: %v", left)
	}
}

// TestUpIsIdempotentAndResetRemovesEverything checks a second Up and a full Reset.
func TestUpIsIdempotentAndResetRemovesEverything(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if applied, err := f.migrator.Up(ctx); err != nil || applied != 0 {
		t.Fatalf("second Up applied %d (%v), want 0", applied, err)
	}
	if err := f.migrator.Reset(ctx); err != nil {
		t.Fatal(err)
	}
	if got := column(t, f.db, `SELECT table_name FROM information_schema.tables WHERE table_schema = 'public'`); !slices.Equal(got, []string{"goose_db_version"}) {
		t.Fatalf("tables after reset: %v", got)
	}
	if got := column(t, f.db, `SELECT pubname FROM pg_publication`); len(got) != 0 {
		t.Fatalf("publications after reset: %v", got)
	}
}
