package newsroom

import (
	"errors"
	"testing"
)

// The principals of the policy tests.
var (
	admin = Principal{UserID: AdminID, Role: RoleAdmin}
	donna = Principal{UserID: "profile/donna-lu", Role: RoleWriter}
	nick  = Principal{UserID: "profile/nick-evershed", Role: RoleWriter}
)

// TestAuthorize checks role, visibility and ownership for each action (design F1).
func TestAuthorize(t *testing.T) {
	draft := ArticleFacts{AuthorID: donna.UserID, Status: StatusDraft}
	published := ArticleFacts{AuthorID: donna.UserID, Status: StatusPublished}
	cases := []struct {
		name   string
		p      Principal
		action Action
		a      ArticleFacts
		want   error
	}{
		{"admin edits any draft", admin, ActionEdit, draft, nil},
		{"admin asks for a suggestion", admin, ActionSuggest, draft, nil},
		{"admin publishes any draft", admin, ActionPublish, draft, nil},
		{"admin edits any published", admin, ActionEditPublished, published, nil},
		{"author reads own draft", donna, ActionRead, draft, nil},
		{"author edits own draft", donna, ActionEdit, draft, nil},
		{"author publishes own draft", donna, ActionPublish, draft, nil},
		{"author edits own published", donna, ActionEditPublished, published, nil},
		{"author may not ask for a suggestion", donna, ActionSuggest, draft, ErrForbidden},
		{"other writer does not see the draft", nick, ActionRead, draft, ErrNotFound},
		{"other writer cannot publish it", nick, ActionPublish, draft, ErrNotFound},
		{"other writer reads published", nick, ActionRead, published, nil},
		{"other writer cannot edit published", nick, ActionEditPublished, published, ErrForbidden},
		{"unknown role", Principal{UserID: "x", Role: "editor"}, ActionRead, published, ErrForbidden},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := Authorize(c.p, c.action, c.a); !errors.Is(err, c.want) {
				t.Fatalf("got %v, want %v", err, c.want)
			}
		})
	}
}

// TestCanCreateFor checks that a writer creates only own drafts and the admin creates for anyone.
func TestCanCreateFor(t *testing.T) {
	if CanCreateFor(donna, donna.UserID) != nil || CanCreateFor(admin, nick.UserID) != nil {
		t.Fatal("allowed creation refused")
	}
	if !errors.Is(CanCreateFor(donna, nick.UserID), ErrForbidden) {
		t.Fatal("a writer created a draft for someone else")
	}
}

// TestListScope checks who lists what: the admin everything, a writer every published article
// and only own drafts.
func TestListScope(t *testing.T) {
	cases := []struct {
		p      Principal
		status Status
		want   string
	}{
		{admin, StatusDraft, ""},
		{admin, StatusPublished, ""},
		{donna, StatusPublished, ""},
		{donna, StatusDraft, donna.UserID},
	}
	for _, c := range cases {
		if got, err := ListScope(c.p, c.status); err != nil || got != c.want {
			t.Errorf("%s lists %s: %q, %v", c.p.UserID, c.status, got, err)
		}
	}
	if _, err := ListScope(Principal{Role: "reader"}, StatusPublished); !errors.Is(err, ErrForbidden) {
		t.Fatal("unknown role may list")
	}
}

// TestOnlyTheAdminSummarizes: the summary counts every author's drafts, so only the admin may read it.
func TestOnlyTheAdminSummarizes(t *testing.T) {
	if CanSummarize(Principal{UserID: AdminID, Role: RoleAdmin}) != nil {
		t.Fatal("admin refused")
	}
	for _, role := range []Role{RoleWriter, "editor"} {
		if !errors.Is(CanSummarize(Principal{UserID: "x", Role: role}), ErrForbidden) {
			t.Fatal(role)
		}
	}
}
