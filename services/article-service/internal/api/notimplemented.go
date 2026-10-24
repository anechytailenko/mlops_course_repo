package api

import (
	"context"

	"github.com/danielgtaylor/huma/v2"
)

// NotImplemented answers every operation with 501. It lets the contract be generated, served
// and tested without a database.
type NotImplemented struct{}

// errNotImplemented is the 501 problem returned by every NotImplemented method.
func errNotImplemented() error {
	return huma.Error501NotImplemented("not implemented")
}

// Login returns 501.
func (NotImplemented) Login(context.Context, *LoginInput) (*TokenOutput, error) {
	return nil, errNotImplemented()
}

// CreateArticle returns 501.
func (NotImplemented) CreateArticle(context.Context, *CreateArticleInput) (*CreatedArticleOutput, error) {
	return nil, errNotImplemented()
}

// ListArticles returns 501.
func (NotImplemented) ListArticles(context.Context, *ListArticlesInput) (*ArticleListOutput, error) {
	return nil, errNotImplemented()
}

// Reset returns 501.
func (NotImplemented) Reset(context.Context, *struct{}) (*ResetOutput, error) {
	return nil, errNotImplemented()
}

// Summary returns 501.
func (NotImplemented) Summary(context.Context, *struct{}) (*SummaryOutput, error) {
	return nil, errNotImplemented()
}

// GetArticle returns 501.
func (NotImplemented) GetArticle(context.Context, *ArticleIDInput) (*ArticleOutput, error) {
	return nil, errNotImplemented()
}

// UpdateArticle returns 501.
func (NotImplemented) UpdateArticle(context.Context, *UpdateArticleInput) (*ArticleOutput, error) {
	return nil, errNotImplemented()
}

// SuggestSection returns 501.
func (NotImplemented) SuggestSection(context.Context, *ArticleIDInput) (*ArticleOutput, error) {
	return nil, errNotImplemented()
}

// PublishArticle returns 501.
func (NotImplemented) PublishArticle(context.Context, *PublishInput) (*ArticleOutput, error) {
	return nil, errNotImplemented()
}

// EditPublished returns 501.
func (NotImplemented) EditPublished(context.Context, *EditPublishedInput) (*ArticleOutput, error) {
	return nil, errNotImplemented()
}
