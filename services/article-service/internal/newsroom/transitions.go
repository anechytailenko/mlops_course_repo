package newsroom

import (
	"errors"
	"fmt"
	"time"
)

// Action is what a user or the suggestion worker does with an existing article; each is one
// operation of design §2.
type Action string

// The five actions of the state machine. Creation is not a transition: a new article starts in InitialStatus.
const (
	ActionEdit          Action = "edit"
	ActionSuggest       Action = "suggest"
	ActionPublish       Action = "publish"
	ActionEditPublished Action = "edit_published"
)

// Actions lists every action on an existing article, in the order of the article's life.
var Actions = []Action{ActionEdit, ActionSuggest, ActionPublish, ActionEditPublished}

// InitialStatus is the status of a newly created article.
const InitialStatus = StatusDraft

// ErrInvalidTransition means the action is not allowed in the article's current status (HTTP 409).
var ErrInvalidTransition = errors.New("invalid transition")

// LabelFinalAfter is how long after publication the section may still be corrected (design F4,
// decided 2026-11-30): at published_at + LabelFinalAfter (final_at) the label is final.
const LabelFinalAfter = 24 * time.Hour

// ErrLabelFinal means a section change after final_at (HTTP 409); the text may still change.
var ErrLabelFinal = errors.New("the section is final 24 h after publication")

// SectionLocked reports whether the section of an article published at publishedAt can no longer
// change at now; nil (not published) is never locked.
func SectionLocked(publishedAt *time.Time, now time.Time) bool {
	return publishedAt != nil && !now.Before(publishedAt.Add(LabelFinalAfter))
}

// transitions is the whole state machine: status → action → next status. Any pair not listed is invalid.
var transitions = map[Status]map[Action]Status{
	StatusDraft: {
		ActionEdit:    StatusDraft,
		ActionSuggest: StatusDraft,
		ActionPublish: StatusPublished,
	},
	StatusPublished: {
		ActionEditPublished: StatusPublished,
	},
}

// Next takes the current status and an action; returns the status after the action, or an error
// wrapping ErrInvalidTransition that names both, e.g. "cannot publish an article in status published".
func Next(from Status, action Action) (Status, error) {
	if to, ok := transitions[from][action]; ok {
		return to, nil
	}
	return "", fmt.Errorf("%w: cannot %s an article in status %s", ErrInvalidTransition, action, from)
}
