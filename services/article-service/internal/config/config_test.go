package config

import (
	"fmt"
	"net/url"
	"strings"
	"testing"
)

// env returns a lookup function over a fixed map, standing in for os.Getenv.
func env(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

var credentials = map[string]string{"POSTGRES_USER": "admin", "POSTGRES_PASSWORD": "s3cret/@value"}

// TestDefaults checks that host and port fall back to localhost:5432.
func TestDefaults(t *testing.T) {
	p, err := FromEnv(env(credentials))
	if err != nil {
		t.Fatal(err)
	}
	if p.Host != "localhost" || p.Port != 5432 {
		t.Fatalf("got %s:%d, want localhost:5432", p.Host, p.Port)
	}
}

// TestMissingCredentials checks that the error names every empty variable.
func TestMissingCredentials(t *testing.T) {
	_, err := FromEnv(env(map[string]string{}))
	if err == nil || !strings.Contains(err.Error(), "POSTGRES_USER, POSTGRES_PASSWORD") {
		t.Fatalf("got %v, want both variables named", err)
	}
}

// TestBadPort checks that a non-numeric port is an error.
func TestBadPort(t *testing.T) {
	values := map[string]string{"POSTGRES_PORT": "five"}
	for k, v := range credentials {
		values[k] = v
	}
	if _, err := FromEnv(env(values)); err == nil {
		t.Fatal("want an error for POSTGRES_PORT=five")
	}
}

// TestPasswordNeverPrinted checks %v, %+v and %#v of the settings.
func TestPasswordNeverPrinted(t *testing.T) {
	p, _ := FromEnv(env(credentials))
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		if strings.Contains(fmt.Sprintf(verb, p), "s3cret") {
			t.Fatalf("%s printed the password", verb)
		}
	}
}

// TestDSNEscapesPassword checks that special characters survive a round trip through the URL.
func TestDSNEscapesPassword(t *testing.T) {
	p, _ := FromEnv(env(credentials))
	u, err := url.Parse(p.DSN("inference"))
	if err != nil {
		t.Fatal(err)
	}
	password, _ := u.User.Password()
	if password != "s3cret/@value" || u.Path != "/inference" {
		t.Fatalf("got password %q path %q", password, u.Path)
	}
}
