package seed

import (
	"context"
	"strings"
	"testing"

	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/auth"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/newsroom"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/store"
)

// fakeUsers keeps users in memory like EnsureUser and SetPasswordHash of the store.
type fakeUsers map[string]newsroom.User

// EnsureUser inserts u if its id is new.
func (f fakeUsers) EnsureUser(_ context.Context, u store.NewUser) (newsroom.User, bool, error) {
	if got, ok := f[u.ID]; ok {
		return got, false, nil
	}
	f[u.ID] = newsroom.User{ID: u.ID, Name: u.Name, Role: u.Role, PasswordHash: u.PasswordHash}
	return f[u.ID], true, nil
}

// SetPasswordHash replaces the hash of id.
func (f fakeUsers) SetPasswordHash(_ context.Context, id, hash string) error {
	u := f[id]
	u.PasswordHash = hash
	f[id] = u
	return nil
}

// passwords are the test passwords.
var passwords = Passwords{Admin: "admin-password-1", Writer: "writer-password-1"}

// TestSeedCreatesAdminAndStaff checks the two users, their roles and that each password verifies.
func TestSeedCreatesAdminAndStaff(t *testing.T) {
	db := fakeUsers{}
	report, err := Run(context.Background(), passwords, db)
	if err != nil || len(report) != 2 || !strings.HasPrefix(report[0], "created admin") {
		t.Fatalf("%v, %v", report, err)
	}
	if db["admin"].Role != newsroom.RoleAdmin || db["staff"].Role != newsroom.RoleWriter || len(db) != 2 {
		t.Fatalf("%+v", db)
	}
	if auth.CheckPassword(db["admin"].PasswordHash, passwords.Admin) != nil || auth.CheckPassword(db["staff"].PasswordHash, passwords.Writer) != nil {
		t.Fatal("stored hash does not verify")
	}
}

// TestSeedTwiceKeepsHashesAndUpdatesChangedPassword checks idempotence and password rotation.
func TestSeedTwiceKeepsHashesAndUpdatesChangedPassword(t *testing.T) {
	db := fakeUsers{}
	_, _ = Run(context.Background(), passwords, db)
	first := db["admin"].PasswordHash
	report, _ := Run(context.Background(), passwords, db)
	if db["admin"].PasswordHash != first || !strings.Contains(report[0], "unchanged") {
		t.Fatalf("second run changed the hash: %v", report)
	}
	report, _ = Run(context.Background(), Passwords{Admin: "new-admin-password", Writer: passwords.Writer}, db)
	if !strings.Contains(report[0], "updated") || auth.CheckPassword(db["admin"].PasswordHash, "new-admin-password") != nil {
		t.Fatalf("rotation failed: %v", report)
	}
	for _, line := range report {
		if strings.Contains(line, "new-admin-password") {
			t.Fatal("password in the report")
		}
	}
}

// TestSeedRefusesShortPassword checks that a weak password stops the job before any write.
func TestSeedRefusesShortPassword(t *testing.T) {
	db := fakeUsers{}
	if _, err := Run(context.Background(), Passwords{Admin: "short", Writer: passwords.Writer}, db); err == nil || len(db) != 0 {
		t.Fatalf("%v, %d users", err, len(db))
	}
}
