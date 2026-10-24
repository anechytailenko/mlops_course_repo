package auth

import (
	"errors"
	"fmt"

	"golang.org/x/crypto/bcrypt"
)

// HashCost is the bcrypt work factor of every stored password hash (design 6.4).
const HashCost = bcrypt.DefaultCost

// MinPasswordBytes is the shortest ADMIN_PASSWORD or WRITER_PASSWORD accepted.
const MinPasswordBytes = 8

// ErrBadCredentials means the user id or the password is wrong (HTTP 401); which one is not said.
var ErrBadCredentials = errors.New("wrong user id or password")

// dummyHash is compared when the user does not exist, so an unknown id costs as much time as a
// wrong password and the response time does not reveal which ids exist.
var dummyHash = mustHash("not-a-real-password")

// HashPassword returns the bcrypt hash of password with a new random salt, so two users with the
// same password get different hashes.
func HashPassword(password string) (string, error) {
	if len(password) < MinPasswordBytes {
		return "", fmt.Errorf("password must be at least %d bytes", MinPasswordBytes)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), HashCost)
	if err != nil {
		return "", fmt.Errorf("hash password: %w", err)
	}
	return string(hash), nil
}

// CheckPassword returns nil if password matches hash, ErrBadCredentials otherwise. An empty hash
// (unknown user) is compared with a dummy hash and always fails.
func CheckPassword(hash, password string) error {
	if hash == "" {
		_ = bcrypt.CompareHashAndPassword([]byte(dummyHash), []byte(password))
		return ErrBadCredentials
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		return ErrBadCredentials
	}
	return nil
}

// mustHash hashes a constant at start-up and panics if bcrypt fails.
func mustHash(password string) string {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), HashCost)
	if err != nil {
		panic(err)
	}
	return string(hash)
}
