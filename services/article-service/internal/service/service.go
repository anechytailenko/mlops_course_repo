// Package service holds the use cases of article-service and suggestion-worker (design §2, F1, F3):
// it checks the policy (newsroom.Authorize), the state machine (newsroom.Next) and then calls the
// repository and the classifier. It knows nothing about HTTP or Huma; the API layer turns its
// errors into status codes.
package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/classifier"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/newsroom"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/store"
)

// Repository is the part of *store.Store the article use cases need; tests pass an in-memory fake.
type Repository interface {
	CreateArticle(ctx context.Context, a store.NewArticle, writer *store.NewUser) (newsroom.Article, bool, error)
	GetArticle(ctx context.Context, id string) (newsroom.Article, error)
	GetUser(ctx context.Context, id string) (newsroom.User, error)
	UpdateDraft(ctx context.Context, id string, version int32, d store.Draft) (newsroom.Article, error)
	SetSuggestion(ctx context.Context, id string, version int32, sg store.Suggestion) (newsroom.Article, error)
	Publish(ctx context.Context, id, by, section string, at *time.Time) (newsroom.Article, error)
	EditPublished(ctx context.Context, id string, version int32, e store.Edit) (newsroom.Article, error)
	List(ctx context.Context, status newsroom.Status, author string, limit int) ([]newsroom.Article, error)
	Summary(ctx context.Context) (store.Summary, error)
	Reset(ctx context.Context) (store.Removed, error)
}

// ErrResetDisabled means POST /admin/reset was called while ALLOW_RESET is not true (HTTP 403).
var ErrResetDisabled = errors.New("reset is disabled: set ALLOW_RESET=true for article-service (local demo only)")

// ErrEmptyEdit means an edit of a published article changes no field (HTTP 422): it would only
// bump lock_version and send a no-op UPDATE to the lakehouse.
var ErrEmptyEdit = errors.New("edit changes nothing: give at least one of headline, standfirst, body, section")

// ErrAuthorNameRequired means the admin created a draft for an unknown author without a name (HTTP 422).
var ErrAuthorNameRequired = errors.New("author.name is required to create a new writer")

// ErrBadArticleID means the given article id has no slash or bad characters (HTTP 422).
var ErrBadArticleID = errors.New("article id must look like section/yyyy/mon/dd/slug")

// ErrBadEventTime means a replay time is in the future or before the article's last change (HTTP 422).
var ErrBadEventTime = errors.New("event time must not be in the future nor before the article's last change")

// ErrSuggestionUnavailable means the classifier failed on an on-demand suggestion (HTTP 503).
var ErrSuggestionUnavailable = errors.New("classifier-service did not answer")

// Hasher returns a fresh bcrypt hash of the shared writer password, salted anew for every writer.
type Hasher func() (string, error)

// Author names the writer of a draft the admin creates; Name is needed only for a new writer.
type Author struct {
	ID   string
	Name string
}

// NewDraft is a draft to create. ID "" means a generated newsroom/yyyy/mon/dd/slug-xxxx id;
// Author nil means the caller is the author; CreatedAt nil means now, otherwise the Guardian time
// of a replayed draft (admin only, design F11).
type NewDraft struct {
	ID         string
	Author     *Author
	Headline   string
	Standfirst string
	Body       string
	CreatedAt  *time.Time
}

// Draft is the replaced text of a draft.
type Draft struct {
	Headline   string
	Standfirst string
	Body       string
}

// Edit is a change of a published article; nil fields stay as they are.
type Edit struct {
	Headline   *string
	Standfirst *string
	Body       *string
	Section    *string
}

// Articles runs the article use cases for one repository and one classifier.
type Articles struct {
	repo       Repository
	classifier classifier.Classifier
	hashWriter Hasher
	now        func() time.Time
	allowReset bool
}

// New takes the repository, the classifier of on-demand suggestions (classifier.Disabled when
// classifier-service is not configured) and the hasher of new writers' passwords.
func New(repo Repository, c classifier.Classifier, hashWriter Hasher) *Articles {
	return &Articles{repo: repo, classifier: c, hashWriter: hashWriter, now: time.Now}
}

// Create makes a draft (design §2, step 1). A writer creates only own drafts; the admin creates for
// any author, and an author not in users becomes a writer with the shared password. An existing id
// of the same author returns that article with created = false. Errors: newsroom.ErrForbidden
// (also a writer sending CreatedAt), ErrBadEventTime, ErrBadArticleID, ErrAuthorNameRequired,
// store.ErrIDInUse.
func (s *Articles) Create(ctx context.Context, p newsroom.Principal, d NewDraft) (newsroom.Article, bool, error) {
	author := Author{ID: p.UserID}
	if d.Author != nil {
		author = *d.Author
	}
	if err := newsroom.CanCreateFor(p, author.ID); err != nil {
		return newsroom.Article{}, false, err
	}
	if err := s.checkEventTime(p, d.CreatedAt, time.Time{}); err != nil {
		return newsroom.Article{}, false, err
	}
	id := d.ID
	if id == "" {
		id = s.generatedID(d.Headline)
	}
	if !newsroom.ValidArticleID(id) {
		return newsroom.Article{}, false, ErrBadArticleID
	}
	writer, err := s.newWriter(ctx, author)
	if err != nil {
		return newsroom.Article{}, false, err
	}
	return s.repo.CreateArticle(ctx, store.NewArticle{
		ID: id, AuthorID: author.ID, Headline: d.Headline, Standfirst: d.Standfirst, Body: d.Body, CreatedAt: d.CreatedAt,
	}, writer)
}

// WithReset turns the reset of the database on or off (ALLOW_RESET) and returns s.
func (s *Articles) WithReset(allowed bool) *Articles {
	s.allowReset = allowed
	return s
}

// Reset empties the newsroom database for the Init button: ErrResetDisabled unless ALLOW_RESET is
// true, newsroom.ErrForbidden for a writer; returns what was deleted.
func (s *Articles) Reset(ctx context.Context, p newsroom.Principal) (store.Removed, error) {
	if !s.allowReset {
		return store.Removed{}, ErrResetDisabled
	}
	if err := newsroom.CanReset(p); err != nil {
		return store.Removed{}, err
	}
	return s.repo.Reset(ctx)
}

// Summary returns the counts and the period of the newsroom database for the admin panel (F11);
// newsroom.ErrForbidden for a writer.
func (s *Articles) Summary(ctx context.Context, p newsroom.Principal) (store.Summary, error) {
	if err := newsroom.CanSummarize(p); err != nil {
		return store.Summary{}, err
	}
	return s.repo.Summary(ctx)
}

// Get returns the article if p may read it. A missing article and one p may not see both give
// newsroom.ErrNotFound, so a hidden draft cannot be told from a missing id.
func (s *Articles) Get(ctx context.Context, p newsroom.Principal, id string) (newsroom.Article, error) {
	return s.authorized(ctx, p, newsroom.ActionRead, id)
}

// Update replaces the text of draft id if its lock_version is still version (If-Match); the old
// suggestion is cleared and suggestion-worker classifies the new text. Errors: newsroom.ErrNotFound,
// newsroom.ErrForbidden, newsroom.ErrInvalidTransition (no longer a draft), store.ErrStaleVersion.
func (s *Articles) Update(ctx context.Context, p newsroom.Principal, id string, version int32, d Draft) (newsroom.Article, error) {
	if _, err := s.transition(ctx, p, newsroom.ActionEdit, id); err != nil {
		return newsroom.Article{}, err
	}
	return s.repo.UpdateDraft(ctx, id, version, store.Draft(d))
}

// Suggest asks the classifier now for the section of draft id and stores the answer (the admin's
// on-demand suggestion, design F3). Errors: newsroom.ErrForbidden (not the admin),
// newsroom.ErrNotFound, newsroom.ErrInvalidTransition (published), ErrSuggestionUnavailable,
// store.ErrStaleVersion (edited while the model was answering).
func (s *Articles) Suggest(ctx context.Context, p newsroom.Principal, id string) (newsroom.Article, error) {
	a, err := s.transition(ctx, p, newsroom.ActionSuggest, id)
	if err != nil {
		return newsroom.Article{}, err
	}
	sg, err := classify(ctx, s.classifier, a, s.now())
	if err != nil {
		return newsroom.Article{}, fmt.Errorf("%w: %v", ErrSuggestionUnavailable, err)
	}
	return s.repo.SetSuggestion(ctx, id, a.LockVersion, sg)
}

// Publish moves draft id to published under section, chosen by p; the section is the label
// (design 5.1). at is the Guardian time of a replayed publication (admin only, F11), nil for now.
// Errors: newsroom.ErrForbidden, newsroom.ErrNotFound, newsroom.ErrInvalidTransition (already
// published), ErrBadEventTime (at in the future or before the draft's last change).
func (s *Articles) Publish(ctx context.Context, p newsroom.Principal, id, section string, at *time.Time) (newsroom.Article, error) {
	a, err := s.transition(ctx, p, newsroom.ActionPublish, id)
	if err != nil {
		return newsroom.Article{}, err
	}
	if err := s.checkEventTime(p, at, a.UpdatedAt); err != nil {
		return newsroom.Article{}, err
	}
	return s.repo.Publish(ctx, id, p.UserID, section, at)
}

// checkEventTime allows a replay time at only from the admin, not in the future and not before
// notBefore (the article's last change); nil is always allowed and means now.
func (s *Articles) checkEventTime(p newsroom.Principal, at *time.Time, notBefore time.Time) error {
	switch {
	case at == nil:
		return nil
	case p.Role != newsroom.RoleAdmin:
		return fmt.Errorf("%w: only the admin replays with a given time", newsroom.ErrForbidden)
	case at.After(s.now()), at.Before(notBefore):
		return fmt.Errorf("%w: %s", ErrBadEventTime, at.UTC().Format(time.RFC3339))
	}
	return nil
}

// EditPublished applies p's change to published article id if its lock_version is still version.
// A new section corrects the label; the first publication stays in published_by (design 5.2).
// A new section is refused at or after final_at = published_at + 24 h (design F4); the text may
// still change, and the unchanged section may be sent again. Errors: ErrEmptyEdit,
// newsroom.ErrForbidden, newsroom.ErrNotFound, newsroom.ErrInvalidTransition (a draft),
// newsroom.ErrLabelFinal, store.ErrStaleVersion.
func (s *Articles) EditPublished(ctx context.Context, p newsroom.Principal, id string, version int32, e Edit) (newsroom.Article, error) {
	if e == (Edit{}) {
		return newsroom.Article{}, ErrEmptyEdit
	}
	a, err := s.transition(ctx, p, newsroom.ActionEditPublished, id)
	if err != nil {
		return newsroom.Article{}, err
	}
	changesSection := e.Section != nil && (a.SectionID == nil || *e.Section != *a.SectionID)
	if changesSection && newsroom.SectionLocked(a.PublishedAt, s.now()) {
		return newsroom.Article{}, fmt.Errorf("%w: published at %s", newsroom.ErrLabelFinal, a.PublishedAt.UTC().Format(time.RFC3339))
	}
	return s.repo.EditPublished(ctx, id, version, store.Edit(e))
}

// List returns up to limit articles of status that p may see, the most recently changed first:
// the admin sees all, a writer sees own drafts and every published article.
func (s *Articles) List(ctx context.Context, p newsroom.Principal, status newsroom.Status, limit int) ([]newsroom.Article, error) {
	author, err := newsroom.ListScope(p, status)
	if err != nil {
		return nil, err
	}
	return s.repo.List(ctx, status, author, limit)
}

// newWriter returns the writer to create with the draft, or nil when the author exists. A new
// author needs a name; its password hash is fresh, with its own salt.
func (s *Articles) newWriter(ctx context.Context, author Author) (*store.NewUser, error) {
	_, err := s.repo.GetUser(ctx, author.ID)
	switch {
	case err == nil:
		return nil, nil
	case !errors.Is(err, newsroom.ErrNotFound):
		return nil, err
	case author.Name == "":
		return nil, fmt.Errorf("%w: %s", ErrAuthorNameRequired, author.ID)
	}
	hash, err := s.hashWriter()
	if err != nil {
		return nil, err
	}
	return &store.NewUser{ID: author.ID, Name: author.Name, Role: newsroom.RoleWriter, PasswordHash: hash}, nil
}

// nonSlug matches every run of characters that cannot be in a slug.
var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// generatedID returns newsroom/yyyy/mon/dd/<slug of headline>-<4 hex>: like a Guardian id, but
// without a section in front, so it tells the model nothing (design 5.2).
func (s *Articles) generatedID(headline string) string {
	slug := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(headline), "-"), "-")
	if len(slug) > 60 {
		slug = strings.TrimRight(slug[:60], "-")
	}
	if slug == "" {
		slug = "article"
	}
	suffix := make([]byte, 2)
	_, _ = rand.Read(suffix)
	day := s.now().UTC()
	return fmt.Sprintf("newsroom/%d/%s/%02d/%s-%s", day.Year(), strings.ToLower(day.Format("Jan")), day.Day(), slug, hex.EncodeToString(suffix))
}

// authorized reads article id and checks that p may take action on it; returns the article.
func (s *Articles) authorized(ctx context.Context, p newsroom.Principal, action newsroom.Action, id string) (newsroom.Article, error) {
	a, err := s.repo.GetArticle(ctx, id)
	if err != nil {
		return newsroom.Article{}, err
	}
	if err := newsroom.Authorize(p, action, newsroom.ArticleFacts{AuthorID: a.AuthorID, Status: a.Status}); err != nil {
		return newsroom.Article{}, err
	}
	return a, nil
}

// transition is authorized plus the state machine: it also returns newsroom.ErrInvalidTransition if
// action is not allowed from the current status, so a refused suggestion never calls the classifier.
// The store repeats the status condition in its UPDATE, which settles a concurrent change.
func (s *Articles) transition(ctx context.Context, p newsroom.Principal, action newsroom.Action, id string) (newsroom.Article, error) {
	a, err := s.authorized(ctx, p, action, id)
	if err != nil {
		return newsroom.Article{}, err
	}
	if _, err := newsroom.Next(a.Status, action); err != nil {
		return newsroom.Article{}, err
	}
	return a, nil
}
