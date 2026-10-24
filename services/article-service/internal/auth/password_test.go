package auth

import (
	"errors"
	"strings"
	"testing"
)

// TestSamePasswordDifferentHashes checks the salt: two writers with WRITER_PASSWORD get different
// hashes, and both verify.
func TestSamePasswordDifferentHashes(t *testing.T) {
	a, err := HashPassword("shared-writer-pass")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := HashPassword("shared-writer-pass")
	if a == b || !strings.HasPrefix(a, "$2") {
		t.Fatalf("hashes %q and %q", a, b)
	}
	if CheckPassword(a, "shared-writer-pass") != nil || CheckPassword(b, "shared-writer-pass") != nil {
		t.Fatal("correct password refused")
	}
}

// TestWrongPasswordAndUnknownUserLookAlike checks that both fail with the same error.
func TestWrongPasswordAndUnknownUserLookAlike(t *testing.T) {
	hash, _ := HashPassword("right-password")
	for _, err := range []error{CheckPassword(hash, "wrong-password"), CheckPassword("", "right-password")} {
		if !errors.Is(err, ErrBadCredentials) {
			t.Fatalf("error %v", err)
		}
	}
}

// TestShortPasswordIsRefused checks the minimum length.
func TestShortPasswordIsRefused(t *testing.T) {
	if _, err := HashPassword("short"); err == nil {
		t.Fatal("short password hashed")
	}
}
