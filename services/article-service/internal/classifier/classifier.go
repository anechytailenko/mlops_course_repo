// Package classifier is the client of classifier-service used by suggestion-worker and by the
// admin's on-demand suggestion: POST /v1/classify with a 1 s timeout (design F3, 6.8). Any failure
// is reported as ErrUnavailable, and the draft stays without a suggestion.
package classifier

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/newsroom"
)

// DefaultTimeout is the caller timeout of design 6.3: beyond it the draft gets no suggestion this round.
const DefaultTimeout = time.Second

// ErrUnavailable wraps every failure: timeout, connection error, non-2xx status, bad response.
var ErrUnavailable = errors.New("classifier unavailable")

// Input is the request body of POST /v1/classify. The Guardian section is never sent, and
// ArticleID (a Guardian id that starts with the section) is a log key only, never a feature (design 5.4).
type Input struct {
	ArticleID   string    `json:"article_id"`
	Headline    string    `json:"headline"`
	Standfirst  string    `json:"standfirst"`
	Body        string    `json:"body"`
	AuthorID    string    `json:"author_id"`
	RequestedAt time.Time `json:"requested_at"`
}

// Result is the response body of POST /v1/classify; unknown fields are ignored.
type Result struct {
	TopSection   string             `json:"top_section"`
	Scores       map[string]float64 `json:"scores"`
	Top3         []string           `json:"top3"`
	ModelVersion string             `json:"model_version"`
	FallbackUsed bool               `json:"fallback_used"`
}

// Classifier suggests a section for an article; the service layer depends on this interface only.
type Classifier interface {
	Classify(ctx context.Context, in Input) (Result, error)
}

// HTTP calls classifier-service over HTTP with a bearer token (design 6.4).
type HTTP struct {
	url    string
	token  string
	client *http.Client
}

// NewHTTP takes the service base URL (e.g. http://classifier-service:8000), the token ("" for none)
// and the timeout of the whole call.
func NewHTTP(baseURL, token string, timeout time.Duration) *HTTP {
	return &HTTP{
		url:    strings.TrimRight(baseURL, "/") + "/v1/classify",
		token:  token,
		client: &http.Client{Timeout: timeout},
	}
}

// Classify sends in and returns the result, or an error wrapping ErrUnavailable. A response whose
// top section is not one of newsroom.Sections, or without a model version, is rejected.
func (c *HTTP) Classify(ctx context.Context, in Input) (Result, error) {
	body, err := json.Marshal(in)
	if err != nil {
		return Result{}, fmt.Errorf("%w: encode request: %v", ErrUnavailable, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return Result{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return Result{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return Result{}, fmt.Errorf("%w: status %d", ErrUnavailable, resp.StatusCode)
	}
	var result Result
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return Result{}, fmt.Errorf("%w: decode response: %v", ErrUnavailable, err)
	}
	if err := check(result); err != nil {
		return Result{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return result, nil
}

// check rejects a response that cannot be stored: an unknown section or an empty model version.
func check(r Result) error {
	if r.ModelVersion == "" {
		return errors.New("response has no model_version")
	}
	if !newsroom.KnownSection(r.TopSection) {
		return fmt.Errorf("unknown top_section %q", r.TopSection)
	}
	return nil
}

// Fake is a Classifier for tests: it records every input and answers with Result and Err.
type Fake struct {
	Result Result
	Err    error
	Calls  []Input
}

// Classify records in and returns f.Result and f.Err.
func (f *Fake) Classify(_ context.Context, in Input) (Result, error) {
	f.Calls = append(f.Calls, in)
	return f.Result, f.Err
}

// Disabled is the Classifier used when CLASSIFIER_URL is not set: every call fails with
// ErrUnavailable without a network call, so a draft keeps no suggestion (F3).
type Disabled struct{}

// Classify returns ErrUnavailable.
func (Disabled) Classify(context.Context, Input) (Result, error) {
	return Result{}, fmt.Errorf("%w: CLASSIFIER_URL is not set", ErrUnavailable)
}
