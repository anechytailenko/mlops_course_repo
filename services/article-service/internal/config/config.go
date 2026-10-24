// Package config reads connection settings from the environment; secrets never live in code (design 6.4).
package config

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// NewsroomDatabase is the database owned by article-service.
const NewsroomDatabase = "newsroom"

// Postgres holds the address and credentials of the PostgreSQL server.
// The password is unexported and masked by String and GoString, so it is never printed.
type Postgres struct {
	Host     string
	Port     int
	User     string
	password string
}

// FromEnv reads POSTGRES_HOST, _PORT, _USER, _PASSWORD through lookup (os.Getenv in production).
// Host and port default to localhost:5432; an error names every empty required variable.
func FromEnv(lookup func(string) string) (Postgres, error) {
	var missing []string
	for _, name := range []string{"POSTGRES_USER", "POSTGRES_PASSWORD"} {
		if lookup(name) == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return Postgres{}, fmt.Errorf("set %s in .env", strings.Join(missing, ", "))
	}
	port, err := parsePort(lookup("POSTGRES_PORT"))
	if err != nil {
		return Postgres{}, err
	}
	return Postgres{
		Host:     withDefault(lookup("POSTGRES_HOST"), "localhost"),
		Port:     port,
		User:     lookup("POSTGRES_USER"),
		password: lookup("POSTGRES_PASSWORD"),
	}, nil
}

// DSN returns the postgres:// URL of one database on this server, for pgx.
// It contains the password, so it goes to the driver and is never logged.
func (p Postgres) DSN(database string) string {
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(p.User, p.password),
		Host:     net.JoinHostPort(p.Host, strconv.Itoa(p.Port)),
		Path:     "/" + database,
		RawQuery: "sslmode=disable",
	}
	return u.String()
}

// String describes the server without the password.
func (p Postgres) String() string {
	return fmt.Sprintf("postgres://%s:***@%s", p.User, net.JoinHostPort(p.Host, strconv.Itoa(p.Port)))
}

// GoString keeps %#v from printing the password field.
func (p Postgres) GoString() string {
	return p.String()
}

// parsePort returns 5432 for an empty value, the parsed port otherwise, or an error for a non-number.
func parsePort(value string) (int, error) {
	if value == "" {
		return 5432, nil
	}
	port, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("POSTGRES_PORT is not a number: %q", value)
	}
	return port, nil
}

// withDefault returns value, or fallback when value is empty.
func withDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}
