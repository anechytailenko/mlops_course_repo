// Package seed creates the two fixed users of design 6.4: admin, the demo user, and staff, the
// writer of Guardian articles without a contributor. Every other writer is created by
// article-service with its first draft. Users are environment data, so they are not in a
// migration: test databases stay empty. Running it twice changes nothing, except that a changed
// ADMIN_PASSWORD or WRITER_PASSWORD replaces the stored hash.
package seed

import (
	"context"
	"fmt"

	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/auth"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/newsroom"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/store"
)

// Users creates users and replaces password hashes; *store.Store implements it.
type Users interface {
	EnsureUser(ctx context.Context, u store.NewUser) (newsroom.User, bool, error)
	SetPasswordHash(ctx context.Context, id, hash string) error
}

// Passwords are the plain passwords of the seeded users, read from the environment.
type Passwords struct {
	Admin  string
	Writer string
}

// fixed is one seeded user: id, display name, role and which password it gets.
type fixed struct {
	id, name string
	role     newsroom.Role
	password func(Passwords) string
}

// users are the seeded users, in order.
var users = []fixed{
	{newsroom.AdminID, "Admin", newsroom.RoleAdmin, func(p Passwords) string { return p.Admin }},
	{newsroom.StaffID, "Guardian staff", newsroom.RoleWriter, func(p Passwords) string { return p.Writer }},
}

// Run ensures admin and staff exist with hashes of their passwords and returns one report line per
// user: created, unchanged, or password updated. The passwords themselves are never reported.
func Run(ctx context.Context, p Passwords, db Users) ([]string, error) {
	var report []string
	for _, u := range users {
		password := u.password(p)
		hash, err := auth.HashPassword(password)
		if err != nil {
			return report, fmt.Errorf("user %s: %w", u.id, err)
		}
		got, created, err := db.EnsureUser(ctx, store.NewUser{ID: u.id, Name: u.name, Role: u.role, PasswordHash: hash})
		switch {
		case err != nil:
			return report, fmt.Errorf("user %s: %w", u.id, err)
		case created:
			report = append(report, fmt.Sprintf("created %s (%s)", got.ID, got.Role))
		case auth.CheckPassword(got.PasswordHash, password) == nil:
			report = append(report, fmt.Sprintf("exists  %s (%s), password unchanged", got.ID, got.Role))
		default:
			if err := db.SetPasswordHash(ctx, got.ID, hash); err != nil {
				return report, fmt.Errorf("user %s: %w", u.id, err)
			}
			report = append(report, fmt.Sprintf("exists  %s (%s), password updated", got.ID, got.Role))
		}
	}
	return report, nil
}
