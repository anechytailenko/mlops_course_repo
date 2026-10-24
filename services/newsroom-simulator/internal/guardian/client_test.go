package guardian

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anechytailenko/mlops_course_repo/services/newsroom-simulator/internal/corpus/corpustest"
)

const secret = "test-key-not-real"

// fixture returns a saved file of tests/fixtures/guardian.
func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(corpustest.Repo(), "tests", "fixtures", "guardian", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// reply is one canned answer of the fake API.
type reply struct {
	status int
	body   []byte
	header map[string]string
}

// fakeAPI answers with the replies in order and records the requests.
type fakeAPI struct {
	replies  []reply
	requests []*http.Request
}

// ServeHTTP answers the next reply; past the end it repeats the last.
func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.requests = append(f.requests, r)
	next := f.replies[min(len(f.requests), len(f.replies))-1]
	for k, v := range next.header {
		w.Header().Set(k, v)
	}
	w.WriteHeader(next.status)
	w.Write(next.body)
}

// client returns a client of the fake API with no real waits; rec records the retry waits.
func client(t *testing.T, f *fakeAPI) (*Client, *recorder) {
	t.Helper()
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	rec := &recorder{}
	limit, _ := NewRateLimit(1000, time.Minute, time.Now, rec.sleep)
	c, err := NewClient(secret, server.URL, server.Client(), limit, Retry{Attempts: 4, Base: time.Second, Max: time.Minute, Sleep: rec.sleep})
	if err != nil {
		t.Fatal(err)
	}
	return c, rec
}

// TestPageKeepsTheRawBodyAndTheKeyOnlyInTheHeader: the body is byte for byte the response, paging
// comes from the envelope, the key is in the api-key header and nowhere in the URL.
func TestPageKeepsTheRawBodyAndTheKeyOnlyInTheHeader(t *testing.T) {
	body := fixture(t, "search.json")
	f := &fakeAPI{replies: []reply{{status: 200, body: body}}}
	c, _ := client(t, f)
	page, err := c.Search(context.Background(), url.Values{"q": {"x"}, "page": {"1"}})
	if err != nil {
		t.Fatal(err)
	}
	if string(page.Raw) != string(body) || page.Total != 270 || page.Pages != 90 || page.CurrentPage != 1 || len(page.Results) != 3 {
		t.Fatalf("page %d/%d of %d, %d results", page.CurrentPage, page.Pages, page.Total, len(page.Results))
	}
	r := f.requests[0]
	if r.URL.Path != "/search" || r.URL.Query().Get("q") != "x" || r.Header.Get("api-key") != secret || strings.Contains(r.URL.String(), secret) {
		t.Fatalf("request %s, header %q", r.URL, r.Header.Get("api-key"))
	}
	if _, err := c.Search(context.Background(), url.Values{"api-key": {secret}}); err == nil || len(f.requests) != 1 {
		t.Fatal("a key in params was sent")
	}
	if strings.Contains(c.String(), secret) {
		t.Fatal("String shows the key")
	}
}

// TestRefusalsFailOnTheFirstCall: auth, not found, the daily quota and another 4xx are not retried.
func TestRefusalsFailOnTheFirstCall(t *testing.T) {
	cases := []struct {
		reply reply
		want  error
	}{
		{reply{status: 401, body: fixture(t, "error_401.json")}, ErrAuth},
		{reply{status: 403}, ErrAuth},
		{reply{status: 404, body: fixture(t, "error_404.json")}, ErrNotFound},
		{reply{status: 429, header: map[string]string{"X-RateLimit-Remaining-Day": "0"}}, ErrQuota},
		{reply{status: 400}, ErrRefused},
	}
	for _, c := range cases {
		f := &fakeAPI{replies: []reply{c.reply}}
		cl, _ := client(t, f)
		_, err := cl.Search(context.Background(), url.Values{})
		if !errors.Is(err, c.want) || len(f.requests) != 1 || strings.Contains(err.Error(), secret) {
			t.Errorf("status %d: err %v after %d calls", c.reply.status, err, len(f.requests))
		}
	}
}

// TestTransientFailuresAreRetried: a per-minute 429 waits RateLimit-Reset, a 502 the backoff; then
// the page arrives. When every attempt fails, the caller gets a *TransientError.
func TestTransientFailuresAreRetried(t *testing.T) {
	ok := reply{status: 200, body: fixture(t, "search.json")}
	f := &fakeAPI{replies: []reply{{status: 429, header: map[string]string{"X-RateLimit-Remaining-Day": "400", "RateLimit-Reset": "7"}}, {status: 502}, ok}}
	c, rec := client(t, f)
	if _, err := c.Search(context.Background(), url.Values{}); err != nil || len(f.requests) != 3 {
		t.Fatalf("err %v after %d calls", err, len(f.requests))
	}
	if rec.waits[0] != 7*time.Second || rec.waits[1] != 2*time.Second {
		t.Fatalf("waits %v", rec.waits)
	}
	f = &fakeAPI{replies: []reply{{status: 503}}}
	c, _ = client(t, f)
	var transient *TransientError
	if _, err := c.Search(context.Background(), url.Values{}); !errors.As(err, &transient) || len(f.requests) != 4 {
		t.Fatalf("err %v after %d calls", err, len(f.requests))
	}
}

// TestBodiesThatAreNotPagesAreRefused: not JSON, no envelope, or status error.
func TestBodiesThatAreNotPagesAreRefused(t *testing.T) {
	for _, body := range []string{"<html>", `{"message":"x"}`, `{"response":{"status":"error","message":"bad"}}`} {
		if _, err := ParsePage([]byte(body)); !errors.Is(err, ErrRefused) {
			t.Errorf("%s: %v", body, err)
		}
	}
}

// TestUnreachableAPIIsTransientAndNamesNoURL: a closed port fails after the retries with a message
// that holds neither the URL nor the key.
func TestUnreachableAPIIsTransientAndNamesNoURL(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	rec := &recorder{}
	c, _ := NewClient(secret, server.URL, http.DefaultClient, DefaultRateLimit(), Retry{Attempts: 2, Base: time.Second, Max: time.Minute, Sleep: rec.sleep})
	_, err := c.Search(context.Background(), url.Values{})
	var transient *TransientError
	if !errors.As(err, &transient) || strings.Contains(err.Error(), server.URL) || strings.Contains(err.Error(), secret) {
		t.Fatalf("err %v", err)
	}
}

// TestEmptyKeyIsRefused: a client without a key would only collect 401s.
func TestEmptyKeyIsRefused(t *testing.T) {
	if _, err := NewClient("", DefaultBaseURL, http.DefaultClient, DefaultRateLimit(), DefaultRetry()); err == nil || !strings.Contains(err.Error(), "GUARDIAN_API_KEY") {
		t.Fatalf("err %v", err)
	}
}
