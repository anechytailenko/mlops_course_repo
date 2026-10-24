package auth

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/newsroom"
)

// secret is a test key of exactly MinSecretBytes bytes.
const secret = "0123456789abcdef0123456789abcdef"

// start is the fixed clock of the tests.
var start = time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)

// tokensAt returns Tokens with the test secret whose clock is at.
func tokensAt(t *testing.T, at time.Time) *Tokens {
	t.Helper()
	tokens, err := New(secret, time.Hour, func() time.Time { return at })
	if err != nil {
		t.Fatal(err)
	}
	return tokens
}

// TestIssueThenVerify checks the round trip: the principal comes back, expiry is now + TTL.
func TestIssueThenVerify(t *testing.T) {
	tokens := tokensAt(t, start)
	want := newsroom.Principal{UserID: "profile/donna-lu", Role: newsroom.RoleWriter}
	token, expires, err := tokens.Issue(want)
	if err != nil {
		t.Fatal(err)
	}
	if !expires.Equal(start.Add(time.Hour)) {
		t.Fatalf("expires %v", expires)
	}
	got, err := tokens.Verify(token)
	if err != nil || got != want {
		t.Fatalf("got %+v, %v", got, err)
	}
}

// TestRejectedTokens checks every kind of bad token: each is ErrInvalidToken.
func TestRejectedTokens(t *testing.T) {
	tokens := tokensAt(t, start)
	valid, _, _ := tokens.Issue(newsroom.Principal{UserID: "admin", Role: newsroom.RoleAdmin})
	other, _ := New(strings.Repeat("x", MinSecretBytes), time.Hour, func() time.Time { return start })
	foreign, _, _ := other.Issue(newsroom.Principal{UserID: "admin", Role: newsroom.RoleAdmin})
	sign := func(c claims, method jwt.SigningMethod, key any) string {
		s, err := jwt.NewWithClaims(method, c).SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	base := jwt.RegisteredClaims{Issuer: Issuer, Subject: "1", ExpiresAt: jwt.NewNumericDate(start.Add(time.Hour))}
	cases := map[string]string{
		"empty":           "",
		"garbage":         "not.a.token",
		"tampered":        valid[:len(valid)-2] + "xx",
		"other secret":    foreign,
		"alg none":        sign(claims{Role: newsroom.RoleAdmin, RegisteredClaims: base}, jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType),
		"other issuer":    sign(claims{Role: newsroom.RoleAdmin, RegisteredClaims: jwt.RegisteredClaims{Issuer: "evil", Subject: "1", ExpiresAt: base.ExpiresAt}}, jwt.SigningMethodHS256, []byte(secret)),
		"no expiry":       sign(claims{Role: newsroom.RoleAdmin, RegisteredClaims: jwt.RegisteredClaims{Issuer: Issuer, Subject: "1"}}, jwt.SigningMethodHS256, []byte(secret)),
		"unknown role":    sign(claims{Role: "editor", RegisteredClaims: base}, jwt.SigningMethodHS256, []byte(secret)),
		"bad subject":     sign(claims{Role: newsroom.RoleAdmin, RegisteredClaims: jwt.RegisteredClaims{Issuer: Issuer, Subject: "../etc passwd", ExpiresAt: base.ExpiresAt}}, jwt.SigningMethodHS256, []byte(secret)),
		"expired already": sign(claims{Role: newsroom.RoleAdmin, RegisteredClaims: jwt.RegisteredClaims{Issuer: Issuer, Subject: "1", ExpiresAt: jwt.NewNumericDate(start.Add(-time.Minute))}}, jwt.SigningMethodHS256, []byte(secret)),
	}
	for name, token := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := tokens.Verify(token); !errors.Is(err, ErrInvalidToken) {
				t.Fatalf("got %v, want ErrInvalidToken", err)
			}
		})
	}
}

// TestTokenExpires checks that a token is valid until its TTL ends and rejected afterwards.
func TestTokenExpires(t *testing.T) {
	token, _, err := tokensAt(t, start).Issue(newsroom.Principal{UserID: "admin", Role: newsroom.RoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tokensAt(t, start.Add(59*time.Minute)).Verify(token); err != nil {
		t.Fatalf("before expiry: %v", err)
	}
	if _, err := tokensAt(t, start.Add(61*time.Minute)).Verify(token); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("after expiry: %v, want ErrInvalidToken", err)
	}
}

// TestShortSecretIsRefused checks that a weak JWT_SECRET stops the service from starting.
func TestShortSecretIsRefused(t *testing.T) {
	if _, err := New("short", time.Hour, time.Now); err == nil {
		t.Fatal("accepted a 5-byte secret")
	}
}
