package service

import (
	"context"
	"errors"
	"testing"

	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/classifier"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/newsroom"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/store"
)

// editingRepo is a fakeRepo whose draft is edited while the classifier answers.
type editingRepo struct {
	*fakeRepo
}

// SetSuggestion edits the draft first, so the stored lock_version no longer matches.
func (e editingRepo) SetSuggestion(ctx context.Context, id string, version int32, sg store.Suggestion) (newsroom.Article, error) {
	if _, err := e.UpdateDraft(ctx, id, version, store.Draft{Headline: "edited meanwhile"}); err != nil {
		return newsroom.Article{}, err
	}
	return e.fakeRepo.SetSuggestion(ctx, id, version, sg)
}

// TestRoundSuggestsEveryWaitingDraft checks one worker round: every draft without a suggestion gets
// one, drafts that already have one and published articles are left alone.
func TestRoundSuggestsEveryWaitingDraft(t *testing.T) {
	s, repo, c, _ := newArticles()
	addDraft(t, s)
	other, _, _ := s.Create(context.Background(), admin, NewDraft{ID: "sport/2026/nov/20/match", Author: &Author{ID: donna.UserID}, Headline: "Match"})
	worker := NewSuggester(repo, c)
	r, err := worker.RunRound(context.Background(), 20)
	if err != nil || r != (Round{Suggested: 2}) {
		t.Fatalf("%+v, %v", r, err)
	}
	if r, _ := worker.RunRound(context.Background(), 20); r != (Round{}) {
		t.Fatalf("second round %+v", r)
	}
	if got := repo.articles[other.ID]; got.SuggestedSection == nil || *got.SuggestionModelVersion != "7" {
		t.Fatalf("%+v", got)
	}
}

// TestRoundDiscardsSuggestionForOldText checks the lock_version guard: a draft edited while the
// model was answering keeps no suggestion, and the next round classifies the new text.
func TestRoundDiscardsSuggestionForOldText(t *testing.T) {
	s, repo, c, _ := newArticles()
	a := addDraft(t, s)
	r, err := NewSuggester(editingRepo{repo}, c).RunRound(context.Background(), 20)
	if err != nil || r != (Round{Discarded: 1}) || repo.articles[a.ID].SuggestedSection != nil {
		t.Fatalf("%+v, %v", r, err)
	}
	if r, _ := NewSuggester(repo, c).RunRound(context.Background(), 20); r.Suggested != 1 || c.Calls[1].Headline != "edited meanwhile" {
		t.Fatalf("%+v, %+v", r, c.Calls)
	}
}

// TestRoundCountsFailuresAndContinues checks that a classifier failure is counted, not fatal, and a
// database error stops the round.
func TestRoundCountsFailuresAndContinues(t *testing.T) {
	s, repo, c, _ := newArticles()
	addDraft(t, s)
	c.Err = classifier.ErrUnavailable
	if r, err := NewSuggester(repo, c).RunRound(context.Background(), 20); err != nil || r != (Round{Failed: 1}) {
		t.Fatalf("%+v, %v", r, err)
	}
	repo.err = errors.New("database down")
	if _, err := NewSuggester(repo, c).RunRound(context.Background(), 20); err == nil {
		t.Fatal("database error swallowed")
	}
}
