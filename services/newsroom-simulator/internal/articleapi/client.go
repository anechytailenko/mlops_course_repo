// Package articleapi is the HTTP client of article-service used by the simulator (design 6.8, F11):
// log in, create drafts, list them and publish. The simulator reaches the newsroom only through this
// public API. Article ids go into paths URL-encoded (science%2F2026%2F…), as the contract requires.
package articleapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// ErrLoginRefused means POST /auth/login answered 401: a wrong ADMIN_PASSWORD or no such user.
var ErrLoginRefused = errors.New("login refused: check ADMIN_PASSWORD in .env")

// Error is an error status of article-service with the detail of its RFC 9457 problem document.
type Error struct {
	Status int
	Detail string
}

// Error returns "article-service <status>: <detail>".
func (e *Error) Error() string {
	return fmt.Sprintf("article-service %d: %s", e.Status, e.Detail)
}

// StatusOf returns the HTTP status of an article-service error inside err, or 0 for any other error.
func StatusOf(err error) int {
	var apiErr *Error
	if errors.As(err, &apiErr) {
		return apiErr.Status
	}
	return 0
}

// Author is the writer of a new draft: a Guardian contributor tag with its name, or staff.
type Author struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// Draft is the body of POST /articles sent by the admin. CreatedAt is the Guardian time of a
// replayed draft (design F11); nil lets article-service use now.
type Draft struct {
	ID         string     `json:"id"`
	Author     Author     `json:"author"`
	Headline   string     `json:"headline"`
	Standfirst string     `json:"standfirst,omitempty"`
	Body       string     `json:"body,omitempty"`
	CreatedAt  *time.Time `json:"created_at,omitempty"`
}

// Article is the part of an article-service article the simulator reads.
type Article struct {
	ID               string `json:"id"`
	Status           string `json:"status"`
	AuthorID         string `json:"author_id"`
	SuggestedSection string `json:"suggested_section"`
	Section          string `json:"section"`
	PublishedBy      string `json:"published_by"`
}

// Client calls article-service as one user. It logs in on first use with a password, or sends a
// token it was given (the admin who pressed a button on newsroom-web). The token and the password
// stay in memory and are never logged.
type Client struct {
	http     *http.Client
	base     string
	userID   string
	password string
	mu       sync.Mutex
	token    string
}

// NewWithPassword returns a client that logs in as userID with password on its first call.
func NewWithPassword(base, userID, password string, hc *http.Client) *Client {
	return &Client{http: hc, base: strings.TrimRight(base, "/"), userID: userID, password: password}
}

// Token returns the token the client acts with, logging in first when it has none yet: newsroom-web
// and tests get the same token a person would.
func (c *Client) Token(ctx context.Context) (string, error) {
	return c.bearer(ctx)
}

// NewWithToken returns a client that sends token as is and never logs in; article-service checks
// what the token may do.
func NewWithToken(base, token string, hc *http.Client) *Client {
	return &Client{http: hc, base: strings.TrimRight(base, "/"), token: token}
}

// Create sends a draft; returns true if it was created now (201), false if the same id of the same
// author already existed (200, a rerun).
func (c *Client) Create(ctx context.Context, d Draft) (bool, error) {
	status, err := c.call(ctx, http.MethodPost, "/articles", d, nil)
	return status == http.StatusCreated, err
}

// List returns up to limit articles of status the caller may see, most recently changed first.
func (c *Client) List(ctx context.Context, status string, limit int) ([]Article, error) {
	var out struct {
		Items []Article `json:"items"`
	}
	path := fmt.Sprintf("/articles?status=%s&limit=%d", url.QueryEscape(status), limit)
	_, err := c.call(ctx, http.MethodGet, path, nil, &out)
	return out.Items, err
}

// Get returns the article and true, or false when it does not exist (404).
func (c *Client) Get(ctx context.Context, id string) (Article, bool, error) {
	var out Article
	_, err := c.call(ctx, http.MethodGet, "/articles/"+url.PathEscape(id), nil, &out)
	if StatusOf(err) == http.StatusNotFound {
		return Article{}, false, nil
	}
	return out, err == nil, err
}

// Publish publishes a draft under section at the Guardian time at (nil means now); an already
// published article gives an *Error with 409.
func (c *Client) Publish(ctx context.Context, id, section string, at *time.Time) error {
	body := map[string]any{"final_section": section}
	if at != nil {
		body["published_at"] = at.UTC().Format(time.RFC3339)
	}
	_, err := c.call(ctx, http.MethodPost, "/articles/"+url.PathEscape(id)+"/publish", body, nil)
	return err
}

// Removed is what POST /admin/reset deleted.
type Removed struct {
	Articles int `json:"articles"`
	Writers  int `json:"writers"`
}

// Reset empties the newsroom database (admin, and article-service started with ALLOW_RESET=true);
// a 403 *Error says why when it is off.
func (c *Client) Reset(ctx context.Context) (Removed, error) {
	var out Removed
	_, err := c.call(ctx, http.MethodPost, "/admin/reset", nil, &out)
	return out, err
}

// call sends one authenticated request, decodes a JSON answer into out when out is not nil, and
// returns the status; any status from 400 is an *Error.
func (c *Client) call(ctx context.Context, method, path string, body, out any) (int, error) {
	token, err := c.bearer(ctx)
	if err != nil {
		return 0, err
	}
	return c.send(ctx, method, path, map[string]string{"Authorization": "Bearer " + token}, body, out)
}

// bearer returns the token, logging in with POST /auth/login the first time when no token was given.
func (c *Client) bearer(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" {
		return c.token, nil
	}
	if c.password == "" {
		return "", errors.New("no token and no password to log in with")
	}
	var out struct {
		AccessToken string `json:"access_token"`
	}
	login := map[string]string{"user_id": c.userID, "password": c.password}
	if _, err := c.send(ctx, http.MethodPost, "/auth/login", nil, login, &out); err != nil {
		if StatusOf(err) == http.StatusUnauthorized {
			return "", ErrLoginRefused
		}
		return "", err
	}
	c.token = out.AccessToken
	return c.token, nil
}

// send encodes body as JSON, sends the request with headers and decodes the answer.
func (c *Client) send(ctx context.Context, method, path string, headers map[string]string, body, out any) (int, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("article-service unreachable at %s: %w", c.base, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, err
	}
	if resp.StatusCode >= 400 {
		return resp.StatusCode, &Error{Status: resp.StatusCode, Detail: problemDetail(data)}
	}
	if out != nil {
		return resp.StatusCode, json.Unmarshal(data, out)
	}
	return resp.StatusCode, nil
}

// problemDetail returns the detail field of a problem document, or "no detail".
func problemDetail(data []byte) string {
	var problem struct {
		Detail string `json:"detail"`
	}
	if json.Unmarshal(data, &problem) != nil || problem.Detail == "" {
		return "no detail"
	}
	return problem.Detail
}
