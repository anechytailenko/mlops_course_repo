package newsroom

import (
	"errors"
	"testing"
	"time"
)

// TestStateMachine checks every status × action pair against design §2: five actions, two states.
func TestStateMachine(t *testing.T) {
	want := map[Status]map[Action]Status{
		StatusDraft:     {ActionEdit: StatusDraft, ActionSuggest: StatusDraft, ActionPublish: StatusPublished},
		StatusPublished: {ActionEditPublished: StatusPublished},
	}
	for _, from := range Statuses {
		for _, action := range Actions {
			to, err := Next(from, action)
			expected, ok := want[from][action]
			switch {
			case ok && (err != nil || to != expected):
				t.Errorf("%s + %s = %s, %v; want %s", from, action, to, err, expected)
			case !ok && !errors.Is(err, ErrInvalidTransition):
				t.Errorf("%s + %s allowed, want ErrInvalidTransition", from, action)
			}
		}
	}
}

// TestNoWayBackToDraft checks that a published article is never a draft again, so its first
// publication is its only label.
func TestNoWayBackToDraft(t *testing.T) {
	for _, action := range Actions {
		if to, err := Next(StatusPublished, action); err == nil && to == StatusDraft {
			t.Fatalf("%s turns a published article into a draft", action)
		}
	}
}

// TestInvalidTransitionNamesBoth checks the error text the API returns with 409.
func TestInvalidTransitionNamesBoth(t *testing.T) {
	_, err := Next(StatusPublished, ActionPublish)
	if err == nil || err.Error() != "invalid transition: cannot publish an article in status published" {
		t.Fatalf("error %v", err)
	}
}

// TestSectionLocked: locked from published_at + 24 h on, never before publication.
func TestSectionLocked(t *testing.T) {
	published := time.Date(2026, 11, 27, 11, 47, 0, 0, time.UTC)
	if SectionLocked(&published, published.Add(LabelFinalAfter-time.Second)) || !SectionLocked(&published, published.Add(LabelFinalAfter)) {
		t.Fatal("the lock must start exactly at final_at")
	}
	if SectionLocked(nil, published) {
		t.Fatal("a draft is never locked")
	}
}
