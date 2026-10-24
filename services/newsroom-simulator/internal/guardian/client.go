// Package guardian is the client of the Guardian Content API (design 5.2, 6.4, 7.3): one
// authenticated GET per call with the key in the api-key header (never in a URL or a log line),
// typed errors, retry with backoff and the 60 calls/minute limit. It also holds the contract of the
// /search response that the corpus relies on, checked daily against the live API.
package guardian

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// DefaultBaseURL is the Content API.
const DefaultBaseURL = "https://content.guardianapis.com"

// keyHeader carries the key, so it never appears in a URL.
const keyHeader = "api-key"

// Errors that retrying will not fix.
var (
	ErrAuth     = errors.New("guardian: key refused (HTTP 401/403): check GUARDIAN_API_KEY")
	ErrNotFound = errors.New("guardian: HTTP 404")
	ErrQuota    = errors.New("guardian: the daily quota is used up")
	ErrRefused  = errors.New("guardian: request refused")
)

// Page is one /search response: the body exactly as received (the corpus stores it unchanged) and
// the paging numbers and per-article dates read from its envelope.
type Page struct {
	Raw         []byte
	Total       int
	Pages       int
	CurrentPage int
	Results     []Result
}

// Result is the part of one article the corpus writer needs for its manifest.
type Result struct {
	WebPublicationDate string `json:"webPublicationDate"`
	Fields             struct {
		FirstPublicationDate string `json:"firstPublicationDate"`
	} `json:"fields"`
}

// FirstPublished returns firstPublicationDate, or webPublicationDate when it is missing (1-3
// articles a day have none).
func (r Result) FirstPublished() string {
	if r.Fields.FirstPublicationDate != "" {
		return r.Fields.FirstPublicationDate
	}
	return r.WebPublicationDate
}

// Client calls the Content API. Every call passes the rate limit inside the retry loop, so retries
// count against the limit too; auth and quota errors return at once.
type Client struct {
	http  *http.Client
	base  string
	key   string
	limit *RateLimit
	retry Retry
}

// NewClient returns a client with key; an empty key is refused, because it would only collect 401s.
func NewClient(key, base string, hc *http.Client, limit *RateLimit, retry Retry) (*Client, error) {
	if key == "" {
		return nil, errors.New("GUARDIAN_API_KEY is not set (see .env.example)")
	}
	return &Client{http: hc, base: strings.TrimRight(base, "/"), key: key, limit: limit, retry: retry}, nil
}

// String describes the client without the key.
func (c *Client) String() string {
	return "guardian.Client(" + c.base + ")"
}

// Search sends /search with params (no key in them) and returns one page.
func (c *Client) Search(ctx context.Context, params url.Values) (Page, error) {
	if params.Has(keyHeader) {
		return Page{}, errors.New("pass the key to the client, not in params")
	}
	var body []byte
	err := c.retry.Do(ctx, func() error {
		if err := c.limit.Wait(ctx); err != nil {
			return err
		}
		var err error
		body, err = c.getOnce(ctx, "search", params)
		return err
	})
	if err != nil {
		return Page{}, err
	}
	return ParsePage(body)
}

// getOnce sends one GET and returns the body of a 200, or the matching error.
func (c *Client) getOnce(ctx context.Context, path string, params url.Values) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/"+path+"?"+params.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set(keyHeader, c.key)
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &TransientError{Msg: "no response from the Guardian API"}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, &TransientError{Msg: "response from the Guardian API cut off"}
	}
	return body, checked(path, resp.StatusCode, resp.Header)
}

// checked maps a status to an error: nil for 200; ErrAuth, ErrNotFound, ErrQuota (429 with no calls
// left today) and ErrRefused at once; per-minute 429 and 5xx are transient, with RateLimit-Reset as
// the wait hint.
func checked(path string, status int, header http.Header) error {
	switch {
	case status == http.StatusOK:
		return nil
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return ErrAuth
	case status == http.StatusNotFound:
		return fmt.Errorf("%w from /%s", ErrNotFound, path)
	case status == http.StatusTooManyRequests && header.Get("X-RateLimit-Remaining-Day") == "0":
		return ErrQuota
	case status == http.StatusTooManyRequests:
		return &TransientError{Msg: "HTTP 429: per-minute limit", RetryAfter: seconds(header.Get("RateLimit-Reset"))}
	case status >= 500:
		return &TransientError{Msg: fmt.Sprintf("HTTP %d from /%s", status, path)}
	default:
		return fmt.Errorf("%w: HTTP %d from /%s", ErrRefused, status, path)
	}
}

// seconds parses a header value in seconds; 0 when it is absent or not a number.
func seconds(value string) time.Duration {
	n, err := strconv.ParseFloat(value, 64)
	if err != nil || n < 0 {
		return 0
	}
	return time.Duration(n * float64(time.Second))
}

// ParsePage reads the envelope of a 200 body; a body that is not JSON, has no envelope or says a
// status other than ok is not a page.
func ParsePage(body []byte) (Page, error) {
	var envelope struct {
		Response *struct {
			Status      string   `json:"status"`
			Message     string   `json:"message"`
			Total       int      `json:"total"`
			Pages       int      `json:"pages"`
			CurrentPage int      `json:"currentPage"`
			Results     []Result `json:"results"`
		} `json:"response"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil || envelope.Response == nil {
		return Page{}, fmt.Errorf("%w: the API answered 200 without a JSON response envelope", ErrRefused)
	}
	r := envelope.Response
	if r.Status != "ok" {
		return Page{}, fmt.Errorf("%w: the API answered status %q: %s", ErrRefused, r.Status, r.Message)
	}
	return Page{Raw: body, Total: r.Total, Pages: r.Pages, CurrentPage: r.CurrentPage, Results: r.Results}, nil
}
