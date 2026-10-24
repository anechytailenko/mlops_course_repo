//go:build integration

package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/newsroom"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/testdb"
)

// hash is a bcrypt-shaped value accepted by ck_users_password_hash_bcrypt.
const hash = "$2a$10$abcdefghijklmnopqrstuv"

// The users of the store tests.
const (
	donna = "profile/donna-lu"
	nick  = "profile/nick-evershed"
)

// newStore returns a Store on a migrated throwaway database with admin and donna.
func newStore(t *testing.T) (*Store, *pgxpool.Pool) {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), testdb.Migrated(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	s := New(pool)
	for _, u := range []NewUser{
		{ID: newsroom.AdminID, Name: "Admin", Role: newsroom.RoleAdmin, PasswordHash: hash},
		{ID: donna, Name: "Donna Lu", Role: newsroom.RoleWriter, PasswordHash: hash},
	} {
		if _, _, err := s.EnsureUser(context.Background(), u); err != nil {
			t.Fatal(err)
		}
	}
	return s, pool
}

// ptr returns a pointer to v.
func ptr[T any](v T) *T {
	return &v
}

// addDraft creates a draft of donna with a Guardian id derived from n.
func addDraft(t *testing.T, s *Store, n int) newsroom.Article {
	t.Helper()
	a, created, err := s.CreateArticle(context.Background(), NewArticle{
		ID: fmt.Sprintf("science/2026/nov/20/story-%d", n), AuthorID: donna, Headline: fmt.Sprint("Story ", n), Body: "Text",
	}, nil)
	if err != nil || !created {
		t.Fatalf("%v, created %v", err, created)
	}
	return a
}

// TestCreateDraftWithNewWriter checks one transaction for a new author and the draft, read back by id.
func TestCreateDraftWithNewWriter(t *testing.T) {
	s, _ := newStore(t)
	a, created, err := s.CreateArticle(context.Background(),
		NewArticle{ID: "environment/2026/oct/02/heatwave", AuthorID: nick, Headline: "Heatwave"},
		&NewUser{ID: nick, Name: "Nick Evershed", Role: newsroom.RoleWriter, PasswordHash: hash})
	if err != nil || !created || a.Status != newsroom.StatusDraft || a.LockVersion != 1 || a.SuggestedSection != nil {
		t.Fatalf("%+v, %v", a, err)
	}
	u, err := s.GetUser(context.Background(), nick)
	if err != nil || u.Role != newsroom.RoleWriter || u.Name != "Nick Evershed" || u.PasswordHash != hash {
		t.Fatalf("%+v, %v", u, err)
	}
	if got, err := s.GetArticle(context.Background(), a.ID); err != nil || got.Headline != "Heatwave" {
		t.Fatalf("%+v, %v", got, err)
	}
}

// TestCreateSameIDTwice checks the simulator's rerun: the same author gets the stored article with
// created = false and the first text; another author gets ErrIDInUse.
func TestCreateSameIDTwice(t *testing.T) {
	s, _ := newStore(t)
	first := addDraft(t, s, 1)
	again, created, err := s.CreateArticle(context.Background(), NewArticle{ID: first.ID, AuthorID: donna, Headline: "Other text"}, nil)
	if err != nil || created || again.Headline != first.Headline {
		t.Fatalf("%+v, created %v, %v", again, created, err)
	}
	if _, _, err := s.CreateArticle(context.Background(), NewArticle{ID: first.ID, AuthorID: newsroom.AdminID, Headline: "x"}, nil); !errors.Is(err, ErrIDInUse) {
		t.Fatalf("other author: %v", err)
	}
}

// TestCreateForUnknownAuthorFails checks that an author missing from users is ErrUnknownAuthor and
// nothing is written.
func TestCreateForUnknownAuthorFails(t *testing.T) {
	s, _ := newStore(t)
	_, _, err := s.CreateArticle(context.Background(), NewArticle{ID: "sport/x/1", AuthorID: nick, Headline: "x"}, nil)
	if !errors.Is(err, ErrUnknownAuthor) {
		t.Fatalf("error %v", err)
	}
	if _, err := s.GetArticle(context.Background(), "sport/x/1"); !errors.Is(err, newsroom.ErrNotFound) {
		t.Fatalf("article written: %v", err)
	}
}

// TestSuggestionKeepsVersionAndEditClearsIt checks F3 in SQL: the worker's suggestion keeps
// lock_version, an edit clears it and bumps the version, and a suggestion for the old version is
// then refused as stale.
func TestSuggestionKeepsVersionAndEditClearsIt(t *testing.T) {
	s, _ := newStore(t)
	a := addDraft(t, s, 1)
	sg := Suggestion{Section: "science-tech", ModelVersion: "7", Shown: true}
	suggested, err := s.SetSuggestion(context.Background(), a.ID, a.LockVersion, sg)
	if err != nil || *suggested.SuggestedSection != "science-tech" || suggested.SuggestedAt == nil || suggested.LockVersion != 1 {
		t.Fatalf("%+v, %v", suggested, err)
	}
	edited, err := s.UpdateDraft(context.Background(), a.ID, 1, Draft{Headline: "New text"})
	if err != nil || edited.SuggestedSection != nil || edited.SuggestionModelVersion != nil || edited.SuggestedAt != nil || edited.LockVersion != 2 {
		t.Fatalf("%+v, %v", edited, err)
	}
	if _, err := s.SetSuggestion(context.Background(), a.ID, 1, sg); !errors.Is(err, ErrStaleVersion) {
		t.Fatalf("stale suggestion: %v", err)
	}
}

// TestUnsuggestedIsTheWorkerQueue checks the queue: only drafts without a suggestion, oldest first.
func TestUnsuggestedIsTheWorkerQueue(t *testing.T) {
	s, _ := newStore(t)
	first, second, third := addDraft(t, s, 1), addDraft(t, s, 2), addDraft(t, s, 3)
	if _, err := s.SetSuggestion(context.Background(), second.ID, 1, Suggestion{Section: "sport", ModelVersion: "7", Shown: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Publish(context.Background(), third.ID, newsroom.AdminID, "arts", nil); err != nil {
		t.Fatal(err)
	}
	queue, err := s.Unsuggested(context.Background(), 20)
	if err != nil || len(queue) != 1 || queue[0].ID != first.ID {
		t.Fatalf("queue %v, %v", ids(queue), err)
	}
}

// TestConcurrentEditsOnlyOneWins runs 10 edits with the same version at once: exactly one succeeds.
func TestConcurrentEditsOnlyOneWins(t *testing.T) {
	s, _ := newStore(t)
	draft := addDraft(t, s, 1)
	results := make(chan error, 10)
	for i := range 10 {
		go func() {
			_, err := s.UpdateDraft(context.Background(), draft.ID, draft.LockVersion, Draft{Headline: fmt.Sprint("edit ", i)})
			results <- err
		}()
	}
	won, stale := 0, 0
	for range 10 {
		switch err := <-results; {
		case err == nil:
			won++
		case errors.Is(err, ErrStaleVersion):
			stale++
		default:
			t.Errorf("unexpected error: %v", err)
		}
	}
	if won != 1 || stale != 9 {
		t.Fatalf("won %d, stale %d; want 1 and 9", won, stale)
	}
}

// TestPublishStoresLabel checks status published, the section (the label), who and when, and that a
// published article can no longer be edited as a draft or get a suggestion.
func TestPublishStoresLabel(t *testing.T) {
	s, _ := newStore(t)
	a := addDraft(t, s, 1)
	got, err := s.Publish(context.Background(), a.ID, newsroom.AdminID, "society", nil)
	if err != nil || got.Status != newsroom.StatusPublished || *got.SectionID != "society" || *got.PublishedBy != newsroom.AdminID ||
		got.PublishedAt == nil || time.Since(*got.PublishedAt) > time.Minute || got.LockVersion != 2 {
		t.Fatalf("%+v, %v", got, err)
	}
	if _, err := s.UpdateDraft(context.Background(), a.ID, 2, Draft{Headline: "x"}); !errors.Is(err, newsroom.ErrInvalidTransition) {
		t.Fatalf("edit as draft: %v", err)
	}
	if _, err := s.SetSuggestion(context.Background(), a.ID, 2, Suggestion{Section: "sport", ModelVersion: "7"}); !errors.Is(err, newsroom.ErrInvalidTransition) {
		t.Fatalf("suggest: %v", err)
	}
	if _, err := s.Publish(context.Background(), "sport/x/missing", newsroom.AdminID, "sport", nil); !errors.Is(err, newsroom.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}

// TestTwoPublishersAtOnce checks the race: one publication wins, the other gets
// ErrInvalidTransition, and the stored section is the winner's.
func TestTwoPublishersAtOnce(t *testing.T) {
	s, _ := newStore(t)
	a := addDraft(t, s, 1)
	choices := map[string]string{newsroom.AdminID: "society", donna: "politics"}
	type result struct {
		section string
		err     error
	}
	results := make(chan result, len(choices))
	for by, section := range choices {
		go func() {
			_, err := s.Publish(context.Background(), a.ID, by, section, nil)
			results <- result{section, err}
		}()
	}
	winner, lost := "", 0
	for range choices {
		r := <-results
		switch {
		case r.err == nil:
			winner = r.section
		case errors.Is(r.err, newsroom.ErrInvalidTransition):
			lost++
		default:
			t.Fatalf("unexpected error: %v", r.err)
		}
	}
	got, _ := s.GetArticle(context.Background(), a.ID)
	if lost != 1 || winner == "" || *got.SectionID != winner {
		t.Fatalf("winner %q, lost %d, stored %v", winner, lost, *got.SectionID)
	}
}

// addPublished creates a draft n and publishes it under section.
func addPublished(t *testing.T, s *Store, n int, section string) newsroom.Article {
	t.Helper()
	a, err := s.Publish(context.Background(), addDraft(t, s, n).ID, newsroom.AdminID, section, nil)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// ids returns the ids of a list of articles, in order.
func ids(list []newsroom.Article) []string {
	var out []string
	for _, a := range list {
		out = append(out, a.ID)
	}
	return out
}

// TestEditPublishedIsACorrection checks a partial edit: new headline and section, the rest and the
// first publication unchanged; then If-Match with the old version is stale.
func TestEditPublishedIsACorrection(t *testing.T) {
	s, _ := newStore(t)
	a := addPublished(t, s, 1, "society")
	got, err := s.EditPublished(context.Background(), a.ID, a.LockVersion, Edit{Headline: ptr("Revised"), Section: ptr("politics")})
	if err != nil || got.Headline != "Revised" || got.Body != "Text" || *got.SectionID != "politics" ||
		*got.PublishedBy != newsroom.AdminID || !got.PublishedAt.Equal(*a.PublishedAt) || got.LockVersion != a.LockVersion+1 {
		t.Fatalf("%+v, %v", got, err)
	}
	if _, err := s.EditPublished(context.Background(), a.ID, a.LockVersion, Edit{Body: ptr("x")}); !errors.Is(err, ErrStaleVersion) {
		t.Fatalf("old version: %v", err)
	}
	draft := addDraft(t, s, 2)
	if _, err := s.EditPublished(context.Background(), draft.ID, 1, Edit{Body: ptr("x")}); !errors.Is(err, newsroom.ErrInvalidTransition) {
		t.Fatalf("draft: %v", err)
	}
}

// TestList checks the admin's draft and published lists, most recently changed first, and a writer's scope.
func TestList(t *testing.T) {
	s, _ := newStore(t)
	d1, d2 := addDraft(t, s, 1), addDraft(t, s, 2)
	p3, p4 := addPublished(t, s, 3, "sport"), addPublished(t, s, 4, "arts")
	drafts, _ := s.List(context.Background(), newsroom.StatusDraft, "", 50)
	if got := ids(drafts); !slices.Equal(slices.Sorted(slices.Values(got)), []string{d1.ID, d2.ID}) {
		t.Fatalf("drafts %v", got)
	}
	if mine, _ := s.List(context.Background(), newsroom.StatusDraft, nick, 50); len(mine) != 0 {
		t.Fatalf("nick's drafts %v", ids(mine))
	}
	if published, _ := s.List(context.Background(), newsroom.StatusPublished, "", 50); !slices.Equal(ids(published), []string{p4.ID, p3.ID}) {
		t.Fatalf("published %v", ids(published))
	}
}

// TestEnsureUserAndPassword checks seeding: the first call creates, the second returns the stored
// user unchanged, and SetPasswordHash replaces only the hash.
func TestEnsureUserAndPassword(t *testing.T) {
	s, _ := newStore(t)
	u := NewUser{ID: newsroom.StaffID, Name: "Guardian staff", Role: newsroom.RoleWriter, PasswordHash: hash}
	if _, created, err := s.EnsureUser(context.Background(), u); err != nil || !created {
		t.Fatalf("%v, %v", created, err)
	}
	u.Name, u.PasswordHash = "Other name", "$2a$10$other"
	got, created, err := s.EnsureUser(context.Background(), u)
	if err != nil || created || got.Name != "Guardian staff" || got.PasswordHash != hash {
		t.Fatalf("%+v, %v, %v", got, created, err)
	}
	if err := s.SetPasswordHash(context.Background(), newsroom.StaffID, "$2a$10$rotated"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetUser(context.Background(), newsroom.StaffID); got.PasswordHash != "$2a$10$rotated" {
		t.Fatalf("%+v", got)
	}
	if err := s.SetPasswordHash(context.Background(), "nobody", hash); !errors.Is(err, newsroom.ErrNotFound) {
		t.Fatalf("missing user: %v", err)
	}
}

// TestSummaryReadsTheDaysFromTheIDs: an empty table has no period; then two days among three
// dated drafts, one published, and an id without a date counted as undated.
func TestSummaryReadsTheDaysFromTheIDs(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	if sum, err := s.Summary(ctx); err != nil || sum.FirstDay != nil || sum.Drafts != 0 {
		t.Fatalf("empty: %+v %v", sum, err)
	}
	for _, id := range []string{"world/2026/jul/01/a", "sport/2026/nov/27/b", "sport/2026/nov/27/c", "world/live/no-date"} {
		if _, _, err := s.CreateArticle(ctx, NewArticle{ID: id, AuthorID: donna, Headline: id}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Publish(ctx, "sport/2026/nov/27/b", newsroom.AdminID, "sport", nil); err != nil {
		t.Fatal(err)
	}
	sum, err := s.Summary(ctx)
	if err != nil || sum.Drafts != 3 || sum.Published != 1 || sum.Undated != 1 || sum.Days != 2 {
		t.Fatalf("%+v %v", sum, err)
	}
	if sum.FirstDay.Format(time.DateOnly) != "2026-07-01" || sum.LastDay.Format(time.DateOnly) != "2026-11-27" {
		t.Fatalf("period %v..%v", sum.FirstDay, sum.LastDay)
	}
}

// TestResetKeepsOnlyTheSeededUsers: articles and writers go, admin and staff and the sections stay.
func TestResetKeepsOnlyTheSeededUsers(t *testing.T) {
	s, pool := newStore(t)
	ctx := context.Background()
	addPublished(t, s, 1, "sport")
	addDraft(t, s, 2)
	for _, id := range []string{newsroom.AdminID, newsroom.StaffID} {
		if _, _, err := s.EnsureUser(ctx, NewUser{ID: id, Name: id, Role: newsroom.RoleWriter, PasswordHash: "$2a$10$x"}); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := s.Reset(ctx)
	if err != nil || removed.Articles != 2 || removed.Writers < 1 {
		t.Fatalf("%+v %v", removed, err)
	}
	var users, sections, articles int
	pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM users), (SELECT count(*) FROM sections), (SELECT count(*) FROM articles)`).Scan(&users, &sections, &articles)
	if users != 2 || sections != 9 || articles != 0 {
		t.Fatalf("users %d sections %d articles %d", users, sections, articles)
	}
}

// TestReplayedArticleKeepsGuardianTimes checks design F11 in SQL: a replayed draft has its given
// created_at and updated_at, its suggestion happens at that time, not now, and the publication at
// the given published_at; a live draft gets now everywhere. published_at before created_at is refused.
func TestReplayedArticleKeepsGuardianTimes(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	created := time.Date(2026, 7, 14, 8, 0, 0, 0, time.UTC)
	a, _, err := s.CreateArticle(ctx, NewArticle{ID: "science/2026/jul/14/replay", AuthorID: donna, Headline: "H", CreatedAt: &created}, nil)
	if err != nil || !a.Replayed || !a.CreatedAt.Equal(created) || !a.UpdatedAt.Equal(created) {
		t.Fatalf("create %+v %v", a, err)
	}
	sg, err := s.SetSuggestion(ctx, a.ID, a.LockVersion, Suggestion{Section: "science-tech", ModelVersion: "1", Shown: true})
	if err != nil || !sg.SuggestedAt.Equal(created) || !sg.UpdatedAt.Equal(created) {
		t.Fatalf("suggestion %+v %v", sg, err)
	}
	if _, err := s.Publish(ctx, a.ID, newsroom.AdminID, "science-tech", ptr(created.Add(-time.Hour))); err == nil {
		t.Fatal("published before created was accepted")
	}
	published := created.Add(time.Hour)
	p, err := s.Publish(ctx, a.ID, newsroom.AdminID, "science-tech", &published)
	if err != nil || !p.PublishedAt.Equal(published) || !p.UpdatedAt.Equal(published) {
		t.Fatalf("publish %+v %v", p, err)
	}
	live := addDraft(t, s, 1)
	got, _ := s.SetSuggestion(ctx, live.ID, live.LockVersion, Suggestion{Section: "arts", ModelVersion: "1", Shown: true})
	if live.Replayed || time.Since(*got.SuggestedAt) > time.Minute {
		t.Fatalf("live %+v", got)
	}
}
