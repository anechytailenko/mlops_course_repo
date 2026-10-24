package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/auth"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/newsroom"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/service"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/store"
)

// UserFinder looks up a user by id for login; *store.Store implements it.
type UserFinder interface {
	GetUser(ctx context.Context, id string) (newsroom.User, error)
}

// Issuer signs a token for a principal; *auth.Tokens implements it.
type Issuer interface {
	Issue(p newsroom.Principal) (string, time.Time, error)
}

// ArticleService is the part of *service.Articles the handlers call.
type ArticleService interface {
	Create(ctx context.Context, p newsroom.Principal, d service.NewDraft) (newsroom.Article, bool, error)
	List(ctx context.Context, p newsroom.Principal, status newsroom.Status, limit int) ([]newsroom.Article, error)
	Summary(ctx context.Context, p newsroom.Principal) (store.Summary, error)
	Reset(ctx context.Context, p newsroom.Principal) (store.Removed, error)
	Get(ctx context.Context, p newsroom.Principal, id string) (newsroom.Article, error)
	Update(ctx context.Context, p newsroom.Principal, id string, version int32, d service.Draft) (newsroom.Article, error)
	Suggest(ctx context.Context, p newsroom.Principal, id string) (newsroom.Article, error)
	Publish(ctx context.Context, p newsroom.Principal, id, section string, at *time.Time) (newsroom.Article, error)
	EditPublished(ctx context.Context, p newsroom.Principal, id string, version int32, e service.Edit) (newsroom.Article, error)
}

// Server implements Handlers: each handler reads the principal, calls the service and converts the
// result.
type Server struct {
	users    UserFinder
	tokens   Issuer
	articles ArticleService
}

// NewServer takes the user lookup, the token issuer and the article use cases.
func NewServer(users UserFinder, tokens Issuer, articles ArticleService) *Server {
	return &Server{users: users, tokens: tokens, articles: articles}
}

// Login checks the user id and password and returns a JWT with the user's id and role. An unknown
// id and a wrong password both get the same 401 after the same bcrypt work (design 6.4).
func (s *Server) Login(ctx context.Context, in *LoginInput) (*TokenOutput, error) {
	user, err := s.users.GetUser(ctx, in.Body.UserID)
	if err != nil && !errors.Is(err, newsroom.ErrNotFound) {
		return nil, httpError(err)
	}
	if auth.CheckPassword(user.PasswordHash, in.Body.Password) != nil {
		return nil, huma.Error401Unauthorized(auth.ErrBadCredentials.Error())
	}
	token, expires, err := s.tokens.Issue(newsroom.Principal{UserID: user.ID, Role: user.Role})
	if err != nil {
		return nil, httpError(err)
	}
	out := &TokenOutput{}
	out.Body.AccessToken = token
	out.Body.TokenType = "bearer"
	out.Body.ExpiresAt = expires
	out.Body.UserID = user.ID
	out.Body.Role = string(user.Role)
	return out, nil
}

// CreateArticle creates a draft: 201, or 200 with the stored article when its id already existed.
func (s *Server) CreateArticle(ctx context.Context, in *CreateArticleInput) (*CreatedArticleOutput, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	d := service.NewDraft{ID: in.Body.ID, Headline: in.Body.Headline, Standfirst: in.Body.Standfirst, Body: in.Body.Body, CreatedAt: in.Body.CreatedAt}
	if in.Body.Author != nil {
		d.Author = &service.Author{ID: in.Body.Author.ID, Name: in.Body.Author.Name}
	}
	a, created, err := s.articles.Create(ctx, p, d)
	if err != nil {
		return nil, httpError(err)
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	return &CreatedArticleOutput{Status: status, Body: toArticle(a)}, nil
}

// ListArticles lists drafts or published articles the caller may see.
func (s *Server) ListArticles(ctx context.Context, in *ListArticlesInput) (*ArticleListOutput, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	list, err := s.articles.List(ctx, p, newsroom.Status(in.Status), in.Limit)
	if err != nil {
		return nil, httpError(err)
	}
	return toList(list), nil
}

// Summary returns the article counts and the period of the newsroom database; 403 for a writer.
func (s *Server) Summary(ctx context.Context, _ *struct{}) (*SummaryOutput, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	sum, err := s.articles.Summary(ctx, p)
	if err != nil {
		return nil, httpError(err)
	}
	out := &SummaryOutput{}
	out.Body.Drafts, out.Body.Published, out.Body.Days, out.Body.Undated = sum.Drafts, sum.Published, sum.Days, sum.Undated
	out.Body.FirstDay, out.Body.LastDay = dateOnly(sum.FirstDay), dateOnly(sum.LastDay)
	return out, nil
}

// Reset empties the newsroom database and returns what it deleted; 403 when it is off or for a writer.
func (s *Server) Reset(ctx context.Context, _ *struct{}) (*ResetOutput, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	removed, err := s.articles.Reset(ctx, p)
	if err != nil {
		return nil, httpError(err)
	}
	out := &ResetOutput{}
	out.Body.Articles, out.Body.Writers = removed.Articles, removed.Writers
	return out, nil
}

// dateOnly formats t as yyyy-mm-dd, or nil for nil.
func dateOnly(t *time.Time) *string {
	if t == nil {
		return nil
	}
	day := t.Format(time.DateOnly)
	return &day
}

// GetArticle returns one article if the caller may see it, 404 otherwise.
func (s *Server) GetArticle(ctx context.Context, in *ArticleIDInput) (*ArticleOutput, error) {
	return s.one(ctx, func(p newsroom.Principal) (newsroom.Article, error) { return s.articles.Get(ctx, p, in.ID) })
}

// UpdateArticle replaces the text of a draft; If-Match carries the lock_version the client read.
func (s *Server) UpdateArticle(ctx context.Context, in *UpdateArticleInput) (*ArticleOutput, error) {
	d := service.Draft{Headline: in.Body.Headline, Standfirst: in.Body.Standfirst, Body: in.Body.Body}
	return s.one(ctx, func(p newsroom.Principal) (newsroom.Article, error) {
		return s.articles.Update(ctx, p, in.ID, int32(in.IfMatch), d)
	})
}

// SuggestSection asks the model for the section of a draft now (admin).
func (s *Server) SuggestSection(ctx context.Context, in *ArticleIDInput) (*ArticleOutput, error) {
	return s.one(ctx, func(p newsroom.Principal) (newsroom.Article, error) { return s.articles.Suggest(ctx, p, in.ID) })
}

// PublishArticle publishes a draft under the section the caller chose.
func (s *Server) PublishArticle(ctx context.Context, in *PublishInput) (*ArticleOutput, error) {
	return s.one(ctx, func(p newsroom.Principal) (newsroom.Article, error) {
		return s.articles.Publish(ctx, p, in.ID, in.Body.FinalSection, in.Body.PublishedAt)
	})
}

// EditPublished changes a published article; only the fields present in the body change.
func (s *Server) EditPublished(ctx context.Context, in *EditPublishedInput) (*ArticleOutput, error) {
	e := service.Edit{Headline: in.Body.Headline, Standfirst: in.Body.Standfirst, Body: in.Body.Body, Section: in.Body.Section}
	return s.one(ctx, func(p newsroom.Principal) (newsroom.Article, error) {
		return s.articles.EditPublished(ctx, p, in.ID, int32(in.IfMatch), e)
	})
}

// one runs a use case that returns one article for the caller and converts its result or error.
func (s *Server) one(ctx context.Context, call func(newsroom.Principal) (newsroom.Article, error)) (*ArticleOutput, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	a, err := call(p)
	if err != nil {
		return nil, httpError(err)
	}
	return &ArticleOutput{Body: toArticle(a)}, nil
}
