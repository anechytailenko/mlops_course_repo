package service

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"testing"
	"time"

	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/classifier"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/newsroom"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/store"
)

// fakeRepo is an in-memory Repository and SuggestionRepository that behaves like the store's
// conditional UPDATEs; err, when set, is returned by every call.
type fakeRepo struct {
	articles map[string]newsroom.Article
	users    map[string]newsroom.User
	writers  []store.NewUser
	err      error
}

// newFakeRepo returns a fake with the admin, staff and one known writer.
func newFakeRepo() *fakeRepo {
	return &fakeRepo{articles: map[string]newsroom.Article{}, users: map[string]newsroom.User{
		newsroom.AdminID: {ID: newsroom.AdminID, Role: newsroom.RoleAdmin},
		newsroom.StaffID: {ID: newsroom.StaffID, Role: newsroom.RoleWriter},
		donna.UserID:     {ID: donna.UserID, Role: newsroom.RoleWriter},
	}}
}

// CreateArticle stores a draft and its new writer, returning an existing id unchanged.
func (f *fakeRepo) CreateArticle(_ context.Context, a store.NewArticle, w *store.NewUser) (newsroom.Article, bool, error) {
	if f.err != nil {
		return newsroom.Article{}, false, f.err
	}
	if w != nil {
		f.writers = append(f.writers, *w)
		f.users[w.ID] = newsroom.User{ID: w.ID, Name: w.Name, Role: w.Role, PasswordHash: w.PasswordHash}
	}
	if existing, ok := f.articles[a.ID]; ok {
		if existing.AuthorID != a.AuthorID {
			return newsroom.Article{}, false, store.ErrIDInUse
		}
		return existing, false, nil
	}
	article := newsroom.Article{ID: a.ID, AuthorID: a.AuthorID, Status: newsroom.InitialStatus, Headline: a.Headline, LockVersion: 1, Replayed: a.CreatedAt != nil}
	if a.CreatedAt != nil {
		article.CreatedAt, article.UpdatedAt = *a.CreatedAt, *a.CreatedAt
	}
	f.articles[a.ID] = article
	return article, true, nil
}

// GetArticle returns the stored article or newsroom.ErrNotFound.
func (f *fakeRepo) GetArticle(_ context.Context, id string) (newsroom.Article, error) {
	a, ok := f.articles[id]
	switch {
	case f.err != nil:
		return newsroom.Article{}, f.err
	case !ok:
		return newsroom.Article{}, newsroom.ErrNotFound
	}
	return a, nil
}

// GetUser returns the stored user or newsroom.ErrNotFound.
func (f *fakeRepo) GetUser(_ context.Context, id string) (newsroom.User, error) {
	if u, ok := f.users[id]; ok {
		return u, nil
	}
	return newsroom.User{}, newsroom.ErrNotFound
}

// change applies fn to article id if it has status and, when version is not nil, that lock_version.
func (f *fakeRepo) change(id string, status newsroom.Status, version *int32, fn func(*newsroom.Article)) (newsroom.Article, error) {
	a, ok := f.articles[id]
	switch {
	case f.err != nil:
		return newsroom.Article{}, f.err
	case !ok:
		return newsroom.Article{}, newsroom.ErrNotFound
	case a.Status != status:
		return newsroom.Article{}, newsroom.ErrInvalidTransition
	case version != nil && a.LockVersion != *version:
		return newsroom.Article{}, fmt.Errorf("%w: at %d", store.ErrStaleVersion, a.LockVersion)
	}
	fn(&a)
	f.articles[id] = a
	return a, nil
}

// UpdateDraft replaces the text, clears the suggestion and bumps lock_version.
func (f *fakeRepo) UpdateDraft(_ context.Context, id string, version int32, d store.Draft) (newsroom.Article, error) {
	return f.change(id, newsroom.StatusDraft, &version, func(a *newsroom.Article) {
		a.Headline, a.Standfirst, a.Body = d.Headline, d.Standfirst, d.Body
		a.SuggestedSection, a.SuggestionModelVersion, a.SuggestionShown, a.SuggestedAt = nil, nil, nil, nil
		a.LockVersion++
	})
}

// SetSuggestion stores the suggestion without bumping lock_version.
func (f *fakeRepo) SetSuggestion(_ context.Context, id string, version int32, sg store.Suggestion) (newsroom.Article, error) {
	return f.change(id, newsroom.StatusDraft, &version, func(a *newsroom.Article) {
		now := time.Now()
		a.SuggestedSection, a.SuggestionModelVersion, a.SuggestionShown, a.SuggestedAt = &sg.Section, &sg.ModelVersion, &sg.Shown, &now
	})
}

// Publish moves a draft to published.
func (f *fakeRepo) Publish(_ context.Context, id, by, section string, at *time.Time) (newsroom.Article, error) {
	return f.change(id, newsroom.StatusDraft, nil, func(a *newsroom.Article) {
		if at == nil {
			now := time.Now()
			at = &now
		}
		a.Status, a.SectionID, a.PublishedBy, a.PublishedAt = newsroom.StatusPublished, &section, &by, at
		a.LockVersion++
	})
}

// EditPublished applies the given fields.
func (f *fakeRepo) EditPublished(_ context.Context, id string, version int32, e store.Edit) (newsroom.Article, error) {
	return f.change(id, newsroom.StatusPublished, &version, func(a *newsroom.Article) {
		if e.Headline != nil {
			a.Headline = *e.Headline
		}
		if e.Section != nil {
			a.SectionID = e.Section
		}
		a.LockVersion++
	})
}

// Reset empties the fake and reports how many articles it held.
func (f *fakeRepo) Reset(context.Context) (store.Removed, error) {
	n := len(f.articles)
	f.articles = map[string]newsroom.Article{}
	return store.Removed{Articles: n}, f.err
}

// Summary counts the drafts and published articles of the fake.
func (f *fakeRepo) Summary(context.Context) (store.Summary, error) {
	out := store.Summary{}
	for _, a := range f.articles {
		if a.Status == newsroom.StatusDraft {
			out.Drafts++
		} else {
			out.Published++
		}
	}
	return out, f.err
}

// List returns the articles of status, of author when given.
func (f *fakeRepo) List(_ context.Context, status newsroom.Status, author string, _ int) ([]newsroom.Article, error) {
	var out []newsroom.Article
	for _, a := range f.articles {
		if a.Status == status && (author == "" || a.AuthorID == author) {
			out = append(out, a)
		}
	}
	return out, f.err
}

// Unsuggested returns the drafts without a suggestion.
func (f *fakeRepo) Unsuggested(_ context.Context, limit int) ([]newsroom.Article, error) {
	var out []newsroom.Article
	for _, a := range f.articles {
		if a.Status == newsroom.StatusDraft && a.SuggestedSection == nil && len(out) < limit {
			out = append(out, a)
		}
	}
	return out, f.err
}

// The principals of the service tests.
var (
	admin = newsroom.Principal{UserID: newsroom.AdminID, Role: newsroom.RoleAdmin}
	donna = newsroom.Principal{UserID: "profile/donna-lu", Role: newsroom.RoleWriter}
	nick  = newsroom.Principal{UserID: "profile/nick-evershed", Role: newsroom.RoleWriter}
)

// guardianID is the id of the Guardian article used by most tests.
const guardianID = "science/2026/nov/20/brick-wall"

// fixedHash is what the test hasher returns; hashes counts the calls.
type fixedHash struct{ calls int }

// hash returns a bcrypt-shaped constant.
func (h *fixedHash) hash() (string, error) {
	h.calls++
	return "$2a$10$test", nil
}

// newArticles returns the use cases over a fresh fake, the fake, the classifier and the hasher.
func newArticles() (*Articles, *fakeRepo, *classifier.Fake, *fixedHash) {
	repo, c, h := newFakeRepo(), &classifier.Fake{Result: classifier.Result{TopSection: "science-tech", ModelVersion: "7"}}, &fixedHash{}
	return New(repo, c, h.hash), repo, c, h
}

// TestAdminCreatesDraftAndNewWriter checks the simulator path: an unknown author becomes a writer
// with a hashed password in the same call, and the draft has no suggestion yet.
func TestAdminCreatesDraftAndNewWriter(t *testing.T) {
	s, repo, c, h := newArticles()
	a, created, err := s.Create(context.Background(), admin, NewDraft{ID: guardianID, Author: &Author{ID: nick.UserID, Name: "Nick Evershed"}, Headline: "Brick wall"})
	if err != nil || !created {
		t.Fatalf("%v, created %v", err, created)
	}
	if a.AuthorID != nick.UserID || a.Status != newsroom.StatusDraft || a.SuggestedSection != nil || len(c.Calls) != 0 {
		t.Fatalf("article %+v, classifier calls %d", a, len(c.Calls))
	}
	if len(repo.writers) != 1 || repo.writers[0].Role != newsroom.RoleWriter || repo.writers[0].Name != "Nick Evershed" || h.calls != 1 {
		t.Fatalf("writers %+v, hashes %d", repo.writers, h.calls)
	}
}

// TestCreateForKnownAuthorAndRerun checks that a known author is not created again and that a
// second create of the same id returns the stored article with created = false.
func TestCreateForKnownAuthorAndRerun(t *testing.T) {
	s, repo, _, h := newArticles()
	d := NewDraft{ID: guardianID, Author: &Author{ID: donna.UserID}, Headline: "Brick wall"}
	if _, created, err := s.Create(context.Background(), admin, d); err != nil || !created {
		t.Fatalf("%v", err)
	}
	if _, created, err := s.Create(context.Background(), admin, d); err != nil || created {
		t.Fatalf("rerun created %v, %v", created, err)
	}
	if len(repo.writers) != 0 || h.calls != 0 {
		t.Fatalf("known author created again")
	}
}

// TestCreateRefusals checks a writer creating for someone else, an unknown author without a name
// and a malformed id.
func TestCreateRefusals(t *testing.T) {
	s, _, _, _ := newArticles()
	cases := map[string]struct {
		p    newsroom.Principal
		d    NewDraft
		want error
	}{
		"writer for another author": {donna, NewDraft{Author: &Author{ID: nick.UserID}, Headline: "x"}, newsroom.ErrForbidden},
		"unknown author, no name":   {admin, NewDraft{ID: guardianID, Author: &Author{ID: "profile/new"}, Headline: "x"}, ErrAuthorNameRequired},
		"id without a slash":        {admin, NewDraft{ID: "brick-wall", Headline: "x"}, ErrBadArticleID},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if _, _, err := s.Create(context.Background(), c.p, c.d); !errors.Is(err, c.want) {
				t.Fatalf("got %v, want %v", err, c.want)
			}
		})
	}
}

// TestGeneratedIDHasNoSection checks the id of a hand-made draft: newsroom/yyyy/mon/dd/slug-xxxx.
func TestGeneratedIDHasNoSection(t *testing.T) {
	s, _, _, _ := newArticles()
	s.now = func() time.Time { return time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC) }
	a, _, err := s.Create(context.Background(), donna, NewDraft{Headline: "Heatwave closes 200 schools!"})
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^newsroom/2026/nov/28/heatwave-closes-200-schools-[0-9a-f]{4}$`).MatchString(a.ID) || a.AuthorID != donna.UserID {
		t.Fatalf("id %q, author %q", a.ID, a.AuthorID)
	}
}

// addDraft creates a draft of donna through the admin.
func addDraft(t *testing.T, s *Articles) newsroom.Article {
	t.Helper()
	a, _, err := s.Create(context.Background(), admin, NewDraft{ID: guardianID, Author: &Author{ID: donna.UserID}, Headline: "Brick wall"})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// TestEditClearsSuggestion checks that a new text loses the suggestion of the old one (design F3).
func TestEditClearsSuggestion(t *testing.T) {
	s, _, _, _ := newArticles()
	a := addDraft(t, s)
	if _, err := s.Suggest(context.Background(), admin, a.ID); err != nil {
		t.Fatal(err)
	}
	edited, err := s.Update(context.Background(), donna, a.ID, a.LockVersion, Draft{Headline: "Brick wall, revised"})
	if err != nil || edited.SuggestedSection != nil || edited.LockVersion != 2 {
		t.Fatalf("%+v, %v", edited, err)
	}
}

// TestSuggestOnDemand checks the admin's request: the classifier gets the text and the author but
// no section, and the answer is stored without bumping lock_version.
func TestSuggestOnDemand(t *testing.T) {
	s, _, c, _ := newArticles()
	a := addDraft(t, s)
	got, err := s.Suggest(context.Background(), admin, a.ID)
	if err != nil || got.SuggestedSection == nil || *got.SuggestedSection != "science-tech" || got.LockVersion != 1 {
		t.Fatalf("%+v, %v", got, err)
	}
	if in := c.Calls[0]; in.AuthorID != donna.UserID || in.Headline != "Brick wall" || in.ArticleID != guardianID {
		t.Fatalf("input %+v", in)
	}
}

// TestSuggestRefusals checks that a writer may not ask, a published article is 409 without calling
// the model, and a failed model call is ErrSuggestionUnavailable.
func TestSuggestRefusals(t *testing.T) {
	s, _, c, _ := newArticles()
	a := addDraft(t, s)
	if _, err := s.Suggest(context.Background(), donna, a.ID); !errors.Is(err, newsroom.ErrForbidden) {
		t.Fatalf("writer: %v", err)
	}
	c.Err = classifier.ErrUnavailable
	if _, err := s.Suggest(context.Background(), admin, a.ID); !errors.Is(err, ErrSuggestionUnavailable) {
		t.Fatalf("model down: %v", err)
	}
	if _, err := s.Publish(context.Background(), admin, a.ID, "science-tech", nil); err != nil {
		t.Fatal(err)
	}
	calls := len(c.Calls)
	if _, err := s.Suggest(context.Background(), admin, a.ID); !errors.Is(err, newsroom.ErrInvalidTransition) || len(c.Calls) != calls {
		t.Fatalf("published: %v, calls %d", err, len(c.Calls))
	}
}

// TestPublishByAuthorOrAdmin checks who publishes: the author and the admin may, another writer
// does not even see the draft, and a second publish is 409.
func TestPublishByAuthorOrAdmin(t *testing.T) {
	s, _, _, _ := newArticles()
	a := addDraft(t, s)
	if _, err := s.Publish(context.Background(), nick, a.ID, "arts", nil); !errors.Is(err, newsroom.ErrNotFound) {
		t.Fatalf("other writer: %v", err)
	}
	got, err := s.Publish(context.Background(), donna, a.ID, "science-tech", nil)
	if err != nil || got.Status != newsroom.StatusPublished || *got.PublishedBy != donna.UserID {
		t.Fatalf("%+v, %v", got, err)
	}
	if _, err := s.Publish(context.Background(), admin, a.ID, "arts", nil); !errors.Is(err, newsroom.ErrInvalidTransition) {
		t.Fatalf("second publish: %v", err)
	}
}

// TestEditPublished checks a correction by the admin, an empty edit and an edit of a draft.
func TestEditPublished(t *testing.T) {
	s, _, _, _ := newArticles()
	a := addDraft(t, s)
	section := "politics"
	if _, err := s.EditPublished(context.Background(), admin, a.ID, 1, Edit{Section: &section}); !errors.Is(err, newsroom.ErrInvalidTransition) {
		t.Fatalf("draft: %v", err)
	}
	published, _ := s.Publish(context.Background(), admin, a.ID, "science-tech", nil)
	if _, err := s.EditPublished(context.Background(), admin, a.ID, published.LockVersion, Edit{}); !errors.Is(err, ErrEmptyEdit) {
		t.Fatalf("empty: %v", err)
	}
	got, err := s.EditPublished(context.Background(), admin, a.ID, published.LockVersion, Edit{Section: &section})
	if err != nil || *got.SectionID != "politics" || *got.PublishedBy != newsroom.AdminID {
		t.Fatalf("%+v, %v", got, err)
	}
}

// TestListScopes checks that a writer lists only own drafts and the admin all of them.
func TestListScopes(t *testing.T) {
	s, _, _, _ := newArticles()
	addDraft(t, s)
	if list, _ := s.List(context.Background(), nick, newsroom.StatusDraft, 50); len(list) != 0 {
		t.Fatalf("nick sees %d drafts", len(list))
	}
	if list, _ := s.List(context.Background(), admin, newsroom.StatusDraft, 50); len(list) != 1 {
		t.Fatalf("admin sees %d drafts", len(list))
	}
}

// TestSummaryIsForTheAdminOnly: the admin gets the counts; a writer gets ErrForbidden without a query.
func TestSummaryIsForTheAdminOnly(t *testing.T) {
	repo := &fakeRepo{articles: map[string]newsroom.Article{
		"a/2026/jul/01/x": {ID: "a/2026/jul/01/x", Status: newsroom.StatusDraft},
		"b/2026/jul/02/y": {ID: "b/2026/jul/02/y", Status: newsroom.StatusPublished},
	}}
	s := New(repo, nil, nil)
	sum, err := s.Summary(context.Background(), newsroom.Principal{UserID: newsroom.AdminID, Role: newsroom.RoleAdmin})
	if err != nil || sum.Drafts != 1 || sum.Published != 1 {
		t.Fatalf("%+v %v", sum, err)
	}
	if _, err := s.Summary(context.Background(), newsroom.Principal{UserID: "profile/x", Role: newsroom.RoleWriter}); !errors.Is(err, newsroom.ErrForbidden) {
		t.Fatalf("writer: %v", err)
	}
}

// TestResetNeedsTheFlagAndTheAdmin: off by default, even for the admin; with the flag a writer gets
// ErrForbidden and the admin empties the repository.
func TestResetNeedsTheFlagAndTheAdmin(t *testing.T) {
	repo := &fakeRepo{articles: map[string]newsroom.Article{"a/2026/jul/01/x": {ID: "a/2026/jul/01/x"}}}
	admin := newsroom.Principal{UserID: newsroom.AdminID, Role: newsroom.RoleAdmin}
	if _, err := New(repo, nil, nil).Reset(context.Background(), admin); !errors.Is(err, ErrResetDisabled) {
		t.Fatalf("off: %v", err)
	}
	s := New(repo, nil, nil).WithReset(true)
	if _, err := s.Reset(context.Background(), newsroom.Principal{UserID: "profile/x", Role: newsroom.RoleWriter}); !errors.Is(err, newsroom.ErrForbidden) {
		t.Fatalf("writer: %v", err)
	}
	if removed, err := s.Reset(context.Background(), admin); err != nil || removed.Articles != 1 || len(repo.articles) != 0 {
		t.Fatalf("%+v %v", removed, err)
	}
}

// TestReplayTimes checks the replay of design F11: the admin creates and publishes with Guardian
// times; a writer may not send a time; a time in the future or before the draft's last change is
// ErrBadEventTime.
func TestReplayTimes(t *testing.T) {
	s, repo, _, _ := newArticles()
	ctx := context.Background()
	created := time.Date(2026, 7, 14, 8, 0, 0, 0, time.UTC)
	published := created.Add(time.Hour)
	a, _, err := s.Create(ctx, admin, NewDraft{ID: guardianID, Author: &Author{ID: donna.UserID}, Headline: "H", CreatedAt: &created})
	if err != nil || !a.Replayed || !repo.articles[guardianID].CreatedAt.Equal(created) {
		t.Fatalf("create %+v %v", a, err)
	}
	if _, _, err := s.Create(ctx, donna, NewDraft{ID: "science/2026/jul/14/own", Headline: "H", CreatedAt: &created}); !errors.Is(err, newsroom.ErrForbidden) {
		t.Fatalf("writer with a time: %v", err)
	}
	future := time.Now().Add(time.Hour)
	if _, _, err := s.Create(ctx, admin, NewDraft{ID: "science/2026/jul/14/x", Headline: "H", CreatedAt: &future}); !errors.Is(err, ErrBadEventTime) {
		t.Fatalf("future: %v", err)
	}
	early := created.Add(-time.Minute)
	if _, err := s.Publish(ctx, admin, guardianID, "science-tech", &early); !errors.Is(err, ErrBadEventTime) {
		t.Fatalf("before the draft: %v", err)
	}
	got, err := s.Publish(ctx, admin, guardianID, "science-tech", &published)
	if err != nil || got.PublishedAt == nil || !got.PublishedAt.Equal(published) {
		t.Fatalf("publish %+v %v", got, err)
	}
}

// TestSectionIsFinalAfter24Hours checks design F4: a correction 23 h after publication is allowed;
// at 24 h a new section is ErrLabelFinal, while a text edit and the unchanged section still pass.
func TestSectionIsFinalAfter24Hours(t *testing.T) {
	s, _, _, _ := newArticles()
	ctx := context.Background()
	published := time.Date(2026, 11, 27, 11, 47, 0, 0, time.UTC)
	addDraft(t, s)
	a, err := s.Publish(ctx, admin, guardianID, "society", &published)
	if err != nil {
		t.Fatal(err)
	}
	politics, society, body := "politics", "society", "rewritten"
	s.now = func() time.Time { return published.Add(23 * time.Hour) }
	a, err = s.EditPublished(ctx, admin, guardianID, a.LockVersion, Edit{Section: &politics})
	if err != nil || *a.SectionID != "politics" {
		t.Fatalf("correction at 23 h: %+v %v", a, err)
	}
	s.now = func() time.Time { return published.Add(newsroom.LabelFinalAfter) }
	if _, err := s.EditPublished(ctx, admin, guardianID, a.LockVersion, Edit{Section: &society}); !errors.Is(err, newsroom.ErrLabelFinal) {
		t.Fatalf("correction at 24 h: %v", err)
	}
	if _, err := s.EditPublished(ctx, donna, guardianID, a.LockVersion, Edit{Body: &body, Section: &politics}); err != nil {
		t.Fatalf("text edit with the same section at 24 h: %v", err)
	}
}
