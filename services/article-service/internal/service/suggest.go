package service

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/classifier"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/newsroom"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/store"
)

// SuggestionRepository is the part of *store.Store that suggestion-worker needs.
type SuggestionRepository interface {
	Unsuggested(ctx context.Context, limit int) ([]newsroom.Article, error)
	SetSuggestion(ctx context.Context, id string, version int32, sg store.Suggestion) (newsroom.Article, error)
}

// Round counts what one pass of suggestion-worker did: suggestions stored, suggestions discarded
// because the draft was edited or published meanwhile, and drafts the classifier failed on.
type Round struct {
	Suggested int
	Discarded int
	Failed    int
}

// Suggester is the use case of suggestion-worker (design F3): it takes the oldest drafts without a
// suggestion and stores the classifier's answer for each, guarded by lock_version.
type Suggester struct {
	repo       SuggestionRepository
	classifier classifier.Classifier
	now        func() time.Time
}

// NewSuggester takes the repository and the classifier.
func NewSuggester(repo SuggestionRepository, c classifier.Classifier) *Suggester {
	return &Suggester{repo: repo, classifier: c, now: time.Now}
}

// RunRound classifies up to limit drafts without a suggestion and returns what happened. A failed
// classification is counted and retried in the next round; only a database error stops the round.
func (s *Suggester) RunRound(ctx context.Context, limit int) (Round, error) {
	var r Round
	drafts, err := s.repo.Unsuggested(ctx, limit)
	if err != nil {
		return r, err
	}
	for _, a := range drafts {
		sg, err := classify(ctx, s.classifier, a, s.now())
		if err != nil {
			slog.WarnContext(ctx, "no suggestion this round", "article_id", a.ID, "err", err)
			r.Failed++
			continue
		}
		_, err = s.repo.SetSuggestion(ctx, a.ID, a.LockVersion, sg)
		switch {
		case err == nil:
			r.Suggested++
		case errors.Is(err, store.ErrStaleVersion), errors.Is(err, newsroom.ErrInvalidTransition), errors.Is(err, newsroom.ErrNotFound):
			r.Discarded++
		default:
			return r, err
		}
	}
	return r, nil
}

// classify sends the current text of a to the classifier and returns the suggestion to store. The
// article id goes only as a log key (design 5.4). Every suggestion is shown until the holdout of Lab 4 (F5).
func classify(ctx context.Context, c classifier.Classifier, a newsroom.Article, now time.Time) (store.Suggestion, error) {
	r, err := c.Classify(ctx, classifier.Input{
		ArticleID:   a.ID,
		Headline:    a.Headline,
		Standfirst:  a.Standfirst,
		Body:        a.Body,
		AuthorID:    a.AuthorID,
		RequestedAt: now.UTC(),
	})
	if err != nil {
		return store.Suggestion{}, err
	}
	return store.Suggestion{Section: r.TopSection, ModelVersion: r.ModelVersion, Shown: true}, nil
}
