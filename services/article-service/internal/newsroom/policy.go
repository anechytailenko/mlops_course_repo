package newsroom

import "errors"

// ActionRead is checked by the policy but does not change the status, so it is not in Actions.
const ActionRead Action = "read"

// ErrForbidden means the role may not do the action, or the article belongs to someone else (HTTP 403).
var ErrForbidden = errors.New("forbidden")

// ErrNotFound means the article does not exist or is not visible to this user (HTTP 404), so a
// hidden draft cannot be told apart from a missing one.
var ErrNotFound = errors.New("not found")

// Principal is who makes the request: the user id and role from the JWT (design 6.4).
type Principal struct {
	UserID string
	Role   Role
}

// ArticleFacts are the parts of an article the policy needs.
type ArticleFacts struct {
	AuthorID string
	Status   Status
}

// writerActions are what a writer may do, on own articles only (reading published ones aside).
var writerActions = map[Action]bool{ActionRead: true, ActionEdit: true, ActionPublish: true, ActionEditPublished: true}

// CanCreateFor returns nil if p may create a draft authored by author: a writer only for self,
// the admin for anyone (design F1). ErrForbidden otherwise.
func CanCreateFor(p Principal, author string) error {
	switch {
	case p.Role == RoleAdmin:
		return nil
	case p.Role == RoleWriter && author == p.UserID:
		return nil
	default:
		return ErrForbidden
	}
}

// CanSummarize returns nil if p may read the summary of the whole newsroom database (the admin
// panel, design F11), ErrForbidden otherwise: it counts every author's drafts.
func CanSummarize(p Principal) error {
	if p.Role != RoleAdmin {
		return ErrForbidden
	}
	return nil
}

// CanReset returns nil if p may empty the newsroom database (the Init button), ErrForbidden otherwise.
func CanReset(p Principal) error {
	return CanSummarize(p)
}

// ListScope returns which author's articles of status p may list: "" means every author (the admin,
// or published articles for anyone), p.UserID means own drafts only (a writer). ErrForbidden for an
// unknown role.
func ListScope(p Principal, status Status) (string, error) {
	switch {
	case p.Role == RoleAdmin, p.Role == RoleWriter && status == StatusPublished:
		return "", nil
	case p.Role == RoleWriter:
		return p.UserID, nil
	default:
		return "", ErrForbidden
	}
}

// Authorize takes the principal, the action and the article; returns nil, ErrForbidden or ErrNotFound.
// The admin may do everything. A writer sees own articles and published ones (404 for other drafts),
// may not ask for a suggestion (403), and may change only own articles (403). The status is checked
// separately by Next.
func Authorize(p Principal, action Action, a ArticleFacts) error {
	switch p.Role {
	case RoleAdmin:
		return nil
	case RoleWriter:
	default:
		return ErrForbidden
	}
	own := a.AuthorID == p.UserID
	if !own && a.Status != StatusPublished {
		return ErrNotFound
	}
	if !writerActions[action] || (action != ActionRead && !own) {
		return ErrForbidden
	}
	return nil
}
