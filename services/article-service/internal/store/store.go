// Package store is the repository of article-service and suggestion-worker: all SQL against
// database newsroom (design 5.2), written by hand with pgx v5. Callers get newsroom row types and
// domain errors, never pgx types. Repository pattern: the service layer does not know where
// articles live.
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/newsroom"
)

// ErrIDInUse means an article with this id already exists for another author (HTTP 409).
var ErrIDInUse = errors.New("article id already used by another author")

// ErrUnknownAuthor means the author of a new draft is not in users (HTTP 422).
var ErrUnknownAuthor = errors.New("unknown author")

// ErrStaleVersion means the article changed after the client read it: If-Match is not the
// current lock_version (HTTP 409). The client reads the article again and retries.
var ErrStaleVersion = errors.New("stale version")

// foreignKeyViolation is the SQLSTATE of a missing referenced row.
const foreignKeyViolation = "23503"

// articleColumns is the column list every article query returns, in the order scanArticle reads it.
const articleColumns = `id, author_id, status, headline, standfirst, body,
	suggested_section, suggestion_model_version, suggestion_shown, suggested_at,
	section_id, published_by, published_at, lock_version, created_at, updated_at, replayed`

// userColumns is the column list every user query returns, in the order scanUser reads it.
const userColumns = `id, name, role, password_hash, created_at`

// Store reads and writes articles and users through a pgx connection pool.
type Store struct {
	pool *pgxpool.Pool
}

// New takes an open pool; the caller owns it and closes it.
func New(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// NewArticle is a draft to insert under its final id (a Guardian id or a generated newsroom/… id).
// CreatedAt is the Guardian time of a replayed draft (design F11, 5.2 "Two clocks"): the row gets
// it as created_at and updated_at and is marked replayed; nil means now.
type NewArticle struct {
	ID         string
	AuthorID   string
	Headline   string
	Standfirst string
	Body       string
	CreatedAt  *time.Time
}

// NewUser is a user to insert: a writer created with the first draft of an unknown author, or a
// user of the seed job. PasswordHash is a bcrypt hash.
type NewUser struct {
	ID           string
	Name         string
	Role         newsroom.Role
	PasswordHash string
}

// CreateArticle inserts a draft and returns it with created = true, in one transaction with
// writer, the author to create first (nil when the author exists). If an article with this id
// already exists for the same author, it returns that article unchanged with created = false, so
// a rerun of the simulator creates nothing; for another author, ErrIDInUse. An author missing
// from users is ErrUnknownAuthor.
func (s *Store) CreateArticle(ctx context.Context, a NewArticle, writer *NewUser) (newsroom.Article, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return newsroom.Article{}, false, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if writer != nil {
		if _, err := tx.Exec(ctx, `
			INSERT INTO users (id, name, role, password_hash) VALUES ($1, $2, $3, $4)
			ON CONFLICT (id) DO NOTHING`,
			writer.ID, writer.Name, writer.Role, writer.PasswordHash); err != nil {
			return newsroom.Article{}, false, fmt.Errorf("create writer: %w", err)
		}
	}
	article, err := scanArticle(tx.QueryRow(ctx, `
		INSERT INTO articles (id, author_id, headline, standfirst, body, created_at, updated_at, replayed)
		VALUES ($1, $2, $3, $4, $5, COALESCE($6::timestamptz, now()), COALESCE($6::timestamptz, now()), $6::timestamptz IS NOT NULL)
		ON CONFLICT (id) DO NOTHING
		RETURNING `+articleColumns,
		a.ID, a.AuthorID, a.Headline, a.Standfirst, a.Body, a.CreatedAt))
	created := err == nil
	switch {
	case isForeignKeyViolation(err):
		return newsroom.Article{}, false, fmt.Errorf("%w: %s", ErrUnknownAuthor, a.AuthorID)
	case errors.Is(err, newsroom.ErrNotFound):
		article, err = scanArticle(tx.QueryRow(ctx, `SELECT `+articleColumns+` FROM articles WHERE id = $1`, a.ID))
		if err == nil && article.AuthorID != a.AuthorID {
			return newsroom.Article{}, false, fmt.Errorf("%w: %s", ErrIDInUse, a.ID)
		}
	}
	if err != nil {
		return newsroom.Article{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return newsroom.Article{}, false, fmt.Errorf("commit: %w", err)
	}
	return article, created, nil
}

// Draft is the text of an article as it is replaced.
type Draft struct {
	Headline   string
	Standfirst string
	Body       string
}

// UpdateDraft replaces the text of a draft if its lock_version is still version (optimistic
// locking), clears the suggestion of the old text (design F3) and returns the article with
// lock_version + 1. Errors: newsroom.ErrNotFound; newsroom.ErrInvalidTransition if the article is
// no longer a draft; ErrStaleVersion if someone changed it after the client read it.
func (s *Store) UpdateDraft(ctx context.Context, id string, version int32, d Draft) (newsroom.Article, error) {
	row := s.pool.QueryRow(ctx, `
		UPDATE articles
		SET headline = $3, standfirst = $4, body = $5,
		    suggested_section = NULL, suggestion_model_version = NULL, suggestion_shown = NULL, suggested_at = NULL,
		    lock_version = lock_version + 1, updated_at = now()
		WHERE id = $1 AND lock_version = $2 AND status = $6
		RETURNING `+articleColumns,
		id, version, d.Headline, d.Standfirst, d.Body, newsroom.StatusDraft)
	return s.updated(ctx, row, id, &version, newsroom.ActionEdit)
}

// Suggestion is what the classifier returned for the text of a draft at lock_version.
// Shown is false for holdout articles (F5, Lab 4).
type Suggestion struct {
	Section      string
	ModelVersion string
	Shown        bool
}

// SetSuggestion stores sg on a draft only if its lock_version is still version, i.e. its text is
// the one that was classified; lock_version stays the same, because the text did not change.
// suggested_at is now, or for a replayed draft the time of its current text (updated_at), so the
// suggestion happens at Guardian time (design F3, F11).
// Errors: newsroom.ErrNotFound; newsroom.ErrInvalidTransition if it was published meanwhile;
// ErrStaleVersion if it was edited meanwhile (the suggestion is then discarded).
func (s *Store) SetSuggestion(ctx context.Context, id string, version int32, sg Suggestion) (newsroom.Article, error) {
	row := s.pool.QueryRow(ctx, `
		UPDATE articles
		SET suggested_section = $3, suggestion_model_version = $4, suggestion_shown = $5,
		    suggested_at = CASE WHEN replayed THEN updated_at ELSE now() END,
		    updated_at = CASE WHEN replayed THEN updated_at ELSE now() END
		WHERE id = $1 AND lock_version = $2 AND status = $6
		RETURNING `+articleColumns,
		id, version, sg.Section, sg.ModelVersion, sg.Shown, newsroom.StatusDraft)
	return s.updated(ctx, row, id, &version, newsroom.ActionSuggest)
}

// Publish moves a draft to published under section, chosen by user by: it stores section_id (the
// label), published_by and published_at (at, or now when at is nil; also updated_at), and bumps
// lock_version. Of two publishers at once, the second gets newsroom.ErrInvalidTransition.
// Errors: newsroom.ErrNotFound, newsroom.ErrInvalidTransition.
func (s *Store) Publish(ctx context.Context, id, by, section string, at *time.Time) (newsroom.Article, error) {
	to, _ := newsroom.Next(newsroom.StatusDraft, newsroom.ActionPublish)
	row := s.pool.QueryRow(ctx, `
		UPDATE articles
		SET status = $2, section_id = $3, published_by = $4, published_at = COALESCE($6::timestamptz, now()),
		    lock_version = lock_version + 1, updated_at = COALESCE($6::timestamptz, now())
		WHERE id = $1 AND status = $5
		RETURNING `+articleColumns,
		id, to, section, by, newsroom.StatusDraft, at)
	return s.updated(ctx, row, id, nil, newsroom.ActionPublish)
}

// Edit is a change to a published article; nil fields stay as they are.
type Edit struct {
	Headline   *string
	Standfirst *string
	Body       *string
	Section    *string
}

// EditPublished applies e to a published article if its lock_version is still version, and returns
// the article with lock_version + 1. A new section is a correction; published_by and published_at
// keep the first publication, which is the label (design 5.2). Errors: newsroom.ErrNotFound,
// newsroom.ErrInvalidTransition if the article is not published, ErrStaleVersion.
func (s *Store) EditPublished(ctx context.Context, id string, version int32, e Edit) (newsroom.Article, error) {
	row := s.pool.QueryRow(ctx, `
		UPDATE articles
		SET headline = COALESCE($3, headline), standfirst = COALESCE($4, standfirst),
		    body = COALESCE($5, body), section_id = COALESCE($6, section_id),
		    lock_version = lock_version + 1, updated_at = now()
		WHERE id = $1 AND lock_version = $2 AND status = $7
		RETURNING `+articleColumns,
		id, version, e.Headline, e.Standfirst, e.Body, e.Section, newsroom.StatusPublished)
	return s.updated(ctx, row, id, &version, newsroom.ActionEditPublished)
}

// updated returns the article of a conditional UPDATE, or, when it changed no row, the reason.
func (s *Store) updated(ctx context.Context, row pgx.Row, id string, version *int32, action newsroom.Action) (newsroom.Article, error) {
	article, err := scanArticle(row)
	if !errors.Is(err, newsroom.ErrNotFound) {
		return article, err
	}
	return newsroom.Article{}, s.whyNotUpdated(ctx, id, version, action)
}

// whyNotUpdated is called after a conditional UPDATE changed no row; it reads the article again and
// returns the reason: ErrNotFound, the ErrInvalidTransition of the action, or ErrStaleVersion.
// version is nil for actions that do not check lock_version.
func (s *Store) whyNotUpdated(ctx context.Context, id string, version *int32, action newsroom.Action) error {
	current, err := s.GetArticle(ctx, id)
	if err != nil {
		return err
	}
	if _, err := newsroom.Next(current.Status, action); err != nil {
		return err
	}
	if version != nil && current.LockVersion != *version {
		return fmt.Errorf("%w: article %s is at version %d, not %d", ErrStaleVersion, id, current.LockVersion, *version)
	}
	return fmt.Errorf("article %s was not updated for an unknown reason", id)
}

// List returns up to limit articles of status, the most recently changed first; author "" means
// every author.
func (s *Store) List(ctx context.Context, status newsroom.Status, author string, limit int) ([]newsroom.Article, error) {
	return s.articles(ctx, `
		SELECT `+articleColumns+` FROM articles
		WHERE status = $1 AND ($2 = '' OR author_id = $2)
		ORDER BY updated_at DESC, id LIMIT $3`,
		status, author, limit)
}

// Summary is what the newsroom database holds: articles by status and the period of their days.
// The day of an article is the date in its id (section/yyyy/mon/dd/slug: the Guardian first
// publication day, or the creation day of a generated id); FirstDay and LastDay are nil when no
// article has a dated id.
type Summary struct {
	Drafts    int
	Published int
	Undated   int
	Days      int
	FirstDay  *time.Time
	LastDay   *time.Time
}

// articleDay is the SQL expression of the date in an article id, NULL when the id has none.
const articleDay = `to_date(substring(id from '/(\d{4}/(?:jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)/\d{2})/'), 'YYYY/mon/DD')`

// Summary counts the articles by status and finds the first and last day of their ids, in one scan.
func (s *Store) Summary(ctx context.Context) (Summary, error) {
	var out Summary
	err := s.pool.QueryRow(ctx, `
		WITH dated AS (SELECT status, `+articleDay+` AS day FROM articles)
		SELECT count(*) FILTER (WHERE status = $1), count(*) FILTER (WHERE status = $2),
		       count(*) FILTER (WHERE day IS NULL), count(DISTINCT day), min(day), max(day)
		FROM dated`, newsroom.StatusDraft, newsroom.StatusPublished,
	).Scan(&out.Drafts, &out.Published, &out.Undated, &out.Days, &out.FirstDay, &out.LastDay)
	return out, err
}

// Removed counts what Reset deleted.
type Removed struct {
	Articles int
	Writers  int
}

// Reset empties the newsroom in one transaction: every article (their assets go with them) and every
// user except the seeded admin and staff, so the database is as after make seed. The sections stay.
// Each deleted row is a DELETE in the WAL, so CDC sees the reset like any other change.
func (s *Store) Reset(ctx context.Context) (Removed, error) {
	var out Removed
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		articles, err := tx.Exec(ctx, `DELETE FROM articles`)
		if err != nil {
			return err
		}
		writers, err := tx.Exec(ctx, `DELETE FROM users WHERE id <> ALL($1)`, []string{newsroom.AdminID, newsroom.StaffID})
		if err != nil {
			return err
		}
		out = Removed{Articles: int(articles.RowsAffected()), Writers: int(writers.RowsAffected())}
		return nil
	})
	return out, err
}

// Unsuggested returns up to limit drafts without a suggestion, the oldest first: the queue of
// suggestion-worker, read through the partial index ix_articles_unsuggested_drafts.
func (s *Store) Unsuggested(ctx context.Context, limit int) ([]newsroom.Article, error) {
	return s.articles(ctx, `
		SELECT `+articleColumns+` FROM articles
		WHERE status = $1 AND suggested_section IS NULL
		ORDER BY created_at, id LIMIT $2`,
		newsroom.StatusDraft, limit)
}

// GetArticle returns the article with this id, or newsroom.ErrNotFound.
func (s *Store) GetArticle(ctx context.Context, id string) (newsroom.Article, error) {
	return scanArticle(s.pool.QueryRow(ctx, `SELECT `+articleColumns+` FROM articles WHERE id = $1`, id))
}

// EnsureUser inserts u if no user has its id and returns the stored user with created = true;
// an existing user is returned unchanged with created = false.
func (s *Store) EnsureUser(ctx context.Context, u NewUser) (newsroom.User, bool, error) {
	user, err := scanUser(s.pool.QueryRow(ctx, `
		INSERT INTO users (id, name, role, password_hash) VALUES ($1, $2, $3, $4)
		ON CONFLICT (id) DO NOTHING
		RETURNING `+userColumns, u.ID, u.Name, u.Role, u.PasswordHash))
	if err == nil {
		return user, true, nil
	}
	if !errors.Is(err, newsroom.ErrNotFound) {
		return newsroom.User{}, false, err
	}
	user, err = s.GetUser(ctx, u.ID)
	return user, false, err
}

// SetPasswordHash replaces the password hash of user id (the seed job, when ADMIN_PASSWORD or
// WRITER_PASSWORD changed). Error: newsroom.ErrNotFound.
func (s *Store) SetPasswordHash(ctx context.Context, id, hash string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE users SET password_hash = $2 WHERE id = $1`, id, hash)
	if err != nil {
		return fmt.Errorf("set password hash: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return newsroom.ErrNotFound
	}
	return nil
}

// GetUser returns the user with this id, or newsroom.ErrNotFound.
func (s *Store) GetUser(ctx context.Context, id string) (newsroom.User, error) {
	return scanUser(s.pool.QueryRow(ctx, `SELECT `+userColumns+` FROM users WHERE id = $1`, id))
}

// articles runs a query that returns articleColumns and collects every row; no rows is an empty slice.
func (s *Store) articles(ctx context.Context, query string, args ...any) ([]newsroom.Article, error) {
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query articles: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (newsroom.Article, error) {
		return scanArticle(row)
	})
}

// scanArticle reads one row in articleColumns order; no row becomes newsroom.ErrNotFound.
func scanArticle(row pgx.Row) (newsroom.Article, error) {
	var a newsroom.Article
	err := row.Scan(
		&a.ID, &a.AuthorID, &a.Status, &a.Headline, &a.Standfirst, &a.Body,
		&a.SuggestedSection, &a.SuggestionModelVersion, &a.SuggestionShown, &a.SuggestedAt,
		&a.SectionID, &a.PublishedBy, &a.PublishedAt, &a.LockVersion, &a.CreatedAt, &a.UpdatedAt, &a.Replayed,
	)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return newsroom.Article{}, newsroom.ErrNotFound
	case isForeignKeyViolation(err):
		return newsroom.Article{}, err
	case err != nil:
		return newsroom.Article{}, fmt.Errorf("scan article: %w", err)
	}
	return a, nil
}

// scanUser reads one row in userColumns order; no row becomes newsroom.ErrNotFound.
func scanUser(row pgx.Row) (newsroom.User, error) {
	var u newsroom.User
	err := row.Scan(&u.ID, &u.Name, &u.Role, &u.PasswordHash, &u.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return newsroom.User{}, newsroom.ErrNotFound
	}
	if err != nil {
		return newsroom.User{}, fmt.Errorf("scan user: %w", err)
	}
	return u, nil
}

// isForeignKeyViolation reports whether err is a PostgreSQL foreign key violation.
func isForeignKeyViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == foreignKeyViolation
}
