package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/humatest"

	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/auth"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/newsroom"
)

// testSecret is a JWT key of the minimum length.
const testSecret = "0123456789abcdef0123456789abcdef"

// adminPassword is the password of the admin in fakeUsers.
const adminPassword = "admin-password-1"

// fakeUsers is a UserFinder over a fixed map of users by id.
type fakeUsers map[string]newsroom.User

// GetUser returns the user or newsroom.ErrNotFound.
func (f fakeUsers) GetUser(_ context.Context, id string) (newsroom.User, error) {
	if u, ok := f[id]; ok {
		return u, nil
	}
	return newsroom.User{}, newsroom.ErrNotFound
}

// testUsers returns the admin with a real bcrypt hash of adminPassword.
func testUsers(t *testing.T) fakeUsers {
	t.Helper()
	hash, err := auth.HashPassword(adminPassword)
	if err != nil {
		t.Fatal(err)
	}
	return fakeUsers{newsroom.AdminID: {ID: newsroom.AdminID, Name: "Admin", Role: newsroom.RoleAdmin, PasswordHash: hash}}
}

// newAuthAPI returns a test API with the real middleware and Server and the tokens it trusts.
func newAuthAPI(t *testing.T) (humatest.TestAPI, *auth.Tokens) {
	t.Helper()
	tokens, err := auth.New(testSecret, time.Hour, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	_, api := humatest.New(t, Config())
	api.UseMiddleware(Authenticate(api, tokens))
	Register(api, NewServer(testUsers(t), tokens, nil))
	return api, tokens
}

// TestLoginReturnsVerifiableToken checks login: the token verifies to the admin's id and role.
func TestLoginReturnsVerifiableToken(t *testing.T) {
	api, tokens := newAuthAPI(t)
	resp := api.Post("/auth/login", map[string]any{"user_id": "admin", "password": adminPassword})
	if resp.Code != http.StatusOK {
		t.Fatalf("status %d: %s", resp.Code, resp.Body)
	}
	var out struct {
		AccessToken string `json:"access_token"`
		UserID      string `json:"user_id"`
		Role        string `json:"role"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	p, err := tokens.Verify(out.AccessToken)
	if err != nil || p != (newsroom.Principal{UserID: "admin", Role: newsroom.RoleAdmin}) || out.Role != "admin" || out.UserID != "admin" {
		t.Fatalf("principal %+v, %v, body %+v", p, err, out)
	}
}

// TestLoginFailuresLookAlike checks that a wrong password and an unknown id get the same 401.
func TestLoginFailuresLookAlike(t *testing.T) {
	api, _ := newAuthAPI(t)
	wrong := api.Post("/auth/login", map[string]any{"user_id": "admin", "password": "not-the-password"})
	unknown := api.Post("/auth/login", map[string]any{"user_id": "profile/nobody", "password": adminPassword})
	if wrong.Code != http.StatusUnauthorized || unknown.Code != http.StatusUnauthorized {
		t.Fatalf("status %d and %d", wrong.Code, unknown.Code)
	}
	var a, b struct{ Detail string }
	_ = json.Unmarshal(wrong.Body.Bytes(), &a)
	_ = json.Unmarshal(unknown.Body.Bytes(), &b)
	if a.Detail != b.Detail || a.Detail == "" {
		t.Fatalf("details differ: %q vs %q", a.Detail, b.Detail)
	}
}

// TestSecuredOperationNeedsToken checks 401 with WWW-Authenticate for a missing, malformed or
// forged token, before the request reaches a handler.
func TestSecuredOperationNeedsToken(t *testing.T) {
	api, _ := newAuthAPI(t)
	other, _ := auth.New("another-secret-of-at-least-32-bytes!", time.Hour, time.Now)
	forged, _, _ := other.Issue(newsroom.Principal{UserID: "admin", Role: newsroom.RoleAdmin})
	for name, header := range map[string][]any{
		"missing":    nil,
		"not bearer": {"Authorization: Basic abc"},
		"forged":     {"Authorization: Bearer " + forged},
	} {
		t.Run(name, func(t *testing.T) {
			resp := api.Get("/articles", header...)
			if resp.Code != http.StatusUnauthorized || resp.Header().Get("WWW-Authenticate") == "" {
				t.Fatalf("status %d, header %q", resp.Code, resp.Header().Get("WWW-Authenticate"))
			}
		})
	}
}
