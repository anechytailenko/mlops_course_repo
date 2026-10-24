package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Classifier is where classifier-service answers POST /v1/classify. URL is empty while it is not
// running: suggestions are then not requested. The token is unexported and never printed.
type Classifier struct {
	URL   string
	token string
}

// ClassifierFromEnv reads CLASSIFIER_URL and CLASSIFIER_TOKEN (both optional) through lookup.
func ClassifierFromEnv(lookup func(string) string) Classifier {
	return Classifier{URL: lookup("CLASSIFIER_URL"), token: lookup("CLASSIFIER_TOKEN")}
}

// Token returns the bearer token for classifier-service ("" for none); it is never logged.
func (c Classifier) Token() string {
	return c.token
}

// String names the URL, or "none", without the token.
func (c Classifier) String() string {
	if c.URL == "" {
		return "none"
	}
	return c.URL
}

// GoString keeps %#v from printing the token.
func (c Classifier) GoString() string {
	return c.String()
}

// Service holds the settings of the article-service process. The JWT secret and the writer
// password are unexported and masked by String and GoString, so they are never printed.
type Service struct {
	Addr           string
	TokenTTL       time.Duration
	Classifier     Classifier
	AllowReset     bool
	secret         string
	writerPassword string
}

// DefaultAddr is where the service listens when HTTP_ADDR is empty.
const DefaultAddr = ":8080"

// DefaultTokenTTL is how long a login token is valid when JWT_TTL is empty.
const DefaultTokenTTL = 12 * time.Hour

// ServiceFromEnv reads JWT_SECRET and WRITER_PASSWORD (required), HTTP_ADDR, JWT_TTL (a Go duration
// such as 12h), ALLOW_RESET (exactly "true" enables POST /admin/reset; anything else keeps it off)
// and the classifier settings through lookup. The secret length is checked by
// auth.New and the password length by auth.HashPassword, which own those rules.
func ServiceFromEnv(lookup func(string) string) (Service, error) {
	if err := required(lookup, "JWT_SECRET", "WRITER_PASSWORD"); err != nil {
		return Service{}, err
	}
	ttl := DefaultTokenTTL
	if value := lookup("JWT_TTL"); value != "" {
		parsed, err := time.ParseDuration(value)
		if err != nil || parsed <= 0 {
			return Service{}, fmt.Errorf("JWT_TTL is not a positive duration: %q", value)
		}
		ttl = parsed
	}
	return Service{
		Addr:           withDefault(lookup("HTTP_ADDR"), DefaultAddr),
		TokenTTL:       ttl,
		Classifier:     ClassifierFromEnv(lookup),
		AllowReset:     lookup("ALLOW_RESET") == "true",
		secret:         lookup("JWT_SECRET"),
		writerPassword: lookup("WRITER_PASSWORD"),
	}, nil
}

// Secret returns the key that signs login tokens; it goes to auth.New and is never logged.
func (s Service) Secret() string {
	return s.secret
}

// WriterPassword returns the password shared by every writer, hashed for each new writer; never logged.
func (s Service) WriterPassword() string {
	return s.writerPassword
}

// String describes the settings without the secrets.
func (s Service) String() string {
	return fmt.Sprintf("addr=%s token_ttl=%s classifier=%s allow_reset=%t jwt_secret=*** writer_password=***", s.Addr, s.TokenTTL, s.Classifier, s.AllowReset)
}

// GoString keeps %#v from printing the secret fields.
func (s Service) GoString() string {
	return s.String()
}

// Worker holds the settings of suggestion-worker (design F3): how often it looks for drafts
// without a suggestion, how many it takes per round, and the classifier it calls.
type Worker struct {
	Interval   time.Duration
	Batch      int
	Classifier Classifier
}

// Defaults of the worker: every 5 s, 20 drafts per round (design 6.3).
const (
	DefaultWorkerInterval = 5 * time.Second
	DefaultWorkerBatch    = 20
)

// WorkerFromEnv reads WORKER_INTERVAL (a Go duration), WORKER_BATCH and the classifier settings.
func WorkerFromEnv(lookup func(string) string) (Worker, error) {
	w := Worker{Interval: DefaultWorkerInterval, Batch: DefaultWorkerBatch, Classifier: ClassifierFromEnv(lookup)}
	if value := lookup("WORKER_INTERVAL"); value != "" {
		parsed, err := time.ParseDuration(value)
		if err != nil || parsed <= 0 {
			return Worker{}, fmt.Errorf("WORKER_INTERVAL is not a positive duration: %q", value)
		}
		w.Interval = parsed
	}
	if value := lookup("WORKER_BATCH"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 1 || parsed > 500 {
			return Worker{}, fmt.Errorf("WORKER_BATCH is not a number from 1 to 500: %q", value)
		}
		w.Batch = parsed
	}
	return w, nil
}

// Seed holds the two passwords of the seed job: the admin's and the one shared by writers (staff).
// Both are unexported and never printed.
type Seed struct {
	adminPassword  string
	writerPassword string
}

// SeedFromEnv reads ADMIN_PASSWORD and WRITER_PASSWORD (both required) through lookup.
func SeedFromEnv(lookup func(string) string) (Seed, error) {
	if err := required(lookup, "ADMIN_PASSWORD", "WRITER_PASSWORD"); err != nil {
		return Seed{}, err
	}
	return Seed{adminPassword: lookup("ADMIN_PASSWORD"), writerPassword: lookup("WRITER_PASSWORD")}, nil
}

// AdminPassword returns the password of the user admin; never logged.
func (s Seed) AdminPassword() string {
	return s.adminPassword
}

// WriterPassword returns the password shared by writers; never logged.
func (s Seed) WriterPassword() string {
	return s.writerPassword
}

// String hides both passwords.
func (s Seed) String() string {
	return "admin_password=*** writer_password=***"
}

// GoString keeps %#v from printing the passwords.
func (s Seed) GoString() string {
	return s.String()
}

// required returns an error naming every empty variable of names, or nil.
func required(lookup func(string) string, names ...string) error {
	var missing []string
	for _, name := range names {
		if lookup(name) == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("set %s in .env", strings.Join(missing, ", "))
	}
	return nil
}
