package api

import (
	"context"
	"errors"
	"log/slog"

	"github.com/danielgtaylor/huma/v2"

	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/auth"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/newsroom"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/service"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/store"
)

// principal returns the caller set by Authenticate, or 401 if the request was not authenticated.
func principal(ctx context.Context) (newsroom.Principal, error) {
	p, ok := auth.FromContext(ctx)
	if !ok {
		return newsroom.Principal{}, huma.Error401Unauthorized("missing bearer token")
	}
	return p, nil
}

// httpError turns a domain or store error into its HTTP problem: 403, 404, 409, 422 or 503 with the
// error text; anything else is 500 with a generic message, so database details never reach the client.
// The full text of a 500 goes to the log instead.
func httpError(err error) error {
	switch {
	case errors.Is(err, newsroom.ErrForbidden), errors.Is(err, service.ErrResetDisabled):
		return huma.Error403Forbidden(err.Error())
	case errors.Is(err, newsroom.ErrNotFound):
		return huma.Error404NotFound("article not found")
	case errors.Is(err, newsroom.ErrInvalidTransition), errors.Is(err, store.ErrStaleVersion), errors.Is(err, store.ErrIDInUse),
		errors.Is(err, newsroom.ErrLabelFinal):
		return huma.Error409Conflict(err.Error())
	case errors.Is(err, service.ErrEmptyEdit), errors.Is(err, service.ErrAuthorNameRequired),
		errors.Is(err, service.ErrBadArticleID), errors.Is(err, store.ErrUnknownAuthor), errors.Is(err, service.ErrBadEventTime):
		return huma.Error422UnprocessableEntity(err.Error())
	case errors.Is(err, service.ErrSuggestionUnavailable):
		return huma.Error503ServiceUnavailable("classifier-service did not answer; the draft keeps no suggestion")
	default:
		slog.Error("internal error", "err", err)
		return huma.Error500InternalServerError("internal error")
	}
}

// toArticle converts a row into the API shape. The suggestion is shown only if suggestion_shown is
// true, and neither the flag nor the model version is exposed (design 5.4, F5).
func toArticle(a newsroom.Article) Article {
	out := Article{
		ID:          a.ID,
		AuthorID:    a.AuthorID,
		Status:      string(a.Status),
		Headline:    a.Headline,
		Standfirst:  a.Standfirst,
		Body:        a.Body,
		Section:     a.SectionID,
		PublishedBy: a.PublishedBy,
		PublishedAt: a.PublishedAt,
		LockVersion: int(a.LockVersion),
		CreatedAt:   a.CreatedAt,
		UpdatedAt:   a.UpdatedAt,
		Replayed:    a.Replayed,
	}
	if a.SuggestionShown != nil && *a.SuggestionShown {
		out.SuggestedSection, out.SuggestedAt = a.SuggestedSection, a.SuggestedAt
	}
	return out
}

// toList converts rows into the list response; an empty list is [] in JSON, never null.
func toList(list []newsroom.Article) *ArticleListOutput {
	out := &ArticleListOutput{}
	out.Body.Items = make([]Article, 0, len(list))
	for _, a := range list {
		out.Body.Items = append(out.Body.Items, toArticle(a))
	}
	return out
}
