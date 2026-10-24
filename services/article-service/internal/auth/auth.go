// Package auth issues and verifies the JWT of POST /auth/login (design 6.4): HS256 signed with
// JWT_SECRET, carrying the user id and role; and hashes and checks the bcrypt passwords of users.
// Authorisation is enforced by newsroom.Authorize on every request.
package auth

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/newsroom"
)

// Issuer is the iss claim of every token; tokens from anyone else are rejected.
const Issuer = "article-service"

// DefaultTTL is how long a token is valid.
const DefaultTTL = 12 * time.Hour

// MinSecretBytes is the shortest JWT_SECRET accepted: the HS256 key should be at least 256 bits.
const MinSecretBytes = 32

// ErrInvalidToken means the token is missing, malformed, badly signed, expired or carries an
// unknown role (HTTP 401).
var ErrInvalidToken = errors.New("invalid token")

// userID is the shape of the sub claim: a users.id such as admin or profile/donna-lu.
var userID = regexp.MustCompile(newsroom.IDPattern)

// claims is the token payload: the standard claims (sub = user id) plus the role.
type claims struct {
	Role newsroom.Role `json:"role"`
	jwt.RegisteredClaims
}

// Tokens signs and verifies tokens with one secret.
type Tokens struct {
	secret []byte
	ttl    time.Duration
	now    func() time.Time
}

// New takes the secret and the token lifetime; now is the clock (time.Now in production, a fixed
// time in tests). Returns an error if the secret is shorter than MinSecretBytes.
func New(secret string, ttl time.Duration, now func() time.Time) (*Tokens, error) {
	if len(secret) < MinSecretBytes {
		return nil, fmt.Errorf("JWT_SECRET must be at least %d bytes, got %d", MinSecretBytes, len(secret))
	}
	return &Tokens{secret: []byte(secret), ttl: ttl, now: now}, nil
}

// Issue signs a token for p; returns the token and when it expires.
func (t *Tokens) Issue(p newsroom.Principal) (string, time.Time, error) {
	issued := t.now()
	expires := issued.Add(t.ttl)
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims{
		Role: p.Role,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    Issuer,
			Subject:   p.UserID,
			IssuedAt:  jwt.NewNumericDate(issued),
			ExpiresAt: jwt.NewNumericDate(expires),
		},
	})
	signed, err := token.SignedString(t.secret)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("sign token: %w", err)
	}
	return signed, expires, nil
}

// Verify checks the signature (HS256 only), issuer and expiry of a token and returns its principal,
// or an error wrapping ErrInvalidToken.
func (t *Tokens) Verify(token string) (newsroom.Principal, error) {
	var c claims
	_, err := jwt.ParseWithClaims(token, &c, func(*jwt.Token) (any, error) { return t.secret, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer(Issuer),
		jwt.WithExpirationRequired(),
		jwt.WithTimeFunc(t.now),
	)
	if err != nil {
		return newsroom.Principal{}, fmt.Errorf("%w: %v", ErrInvalidToken, err)
	}
	if !userID.MatchString(c.Subject) {
		return newsroom.Principal{}, fmt.Errorf("%w: bad subject %q", ErrInvalidToken, c.Subject)
	}
	if !slices.Contains(newsroom.Roles, c.Role) {
		return newsroom.Principal{}, fmt.Errorf("%w: unknown role %q", ErrInvalidToken, c.Role)
	}
	return newsroom.Principal{UserID: c.Subject, Role: c.Role}, nil
}
