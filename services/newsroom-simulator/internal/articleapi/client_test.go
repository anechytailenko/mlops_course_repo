package articleapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeService records requests and answers from a table keyed by "METHOD path".
type fakeService struct {
	mu       sync.Mutex
	requests []string
	auth     []string
	bodies   []string
	answers  map[string]func() (int, string)
}

// ServeHTTP records the request line (with the escaped path), the Authorization header and the body.
func (f *fakeService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	key := r.Method + " " + r.URL.EscapedPath()
	if r.URL.RawQuery != "" {
		key += "?" + r.URL.RawQuery
	}
	f.mu.Lock()
	f.requests = append(f.requests, key)
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	f.bodies = append(f.bodies, string(body))
	answer, ok := f.answers[key]
	f.mu.Unlock()
	status, text := http.StatusNotFound, `{"detail":"no such route"}`
	if ok {
		status, text = answer()
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	io.WriteString(w, text)
}

// serve starts f and returns its URL.
func serve(t *testing.T, f *fakeService) string {
	t.Helper()
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	return server.URL
}

// answer returns a fixed answer.
func answer(status int, body string) func() (int, string) {
	return func() (int, string) { return status, body }
}

const id = "science/2026/oct/22/slug"

// TestLogsInOnceAndEncodesIds: the first call logs in, later calls reuse the token, and the id goes
// into the path as science%2F2026%2F….
func TestLogsInOnceAndEncodesIds(t *testing.T) {
	f := &fakeService{answers: map[string]func() (int, string){
		"POST /auth/login": answer(200, `{"access_token":"tok"}`),
		"POST /articles":   answer(201, `{"id":"science/2026/oct/22/slug"}`),
		"POST /articles/science%2F2026%2Foct%2F22%2Fslug/publish": answer(200, `{}`),
	}}
	c := NewWithPassword(serve(t, f), "admin", "pw", http.DefaultClient)
	created, err := c.Create(context.Background(), Draft{ID: id, Author: Author{ID: "staff"}, Headline: "H"})
	if err != nil || !created {
		t.Fatalf("create: %v %v", created, err)
	}
	if err := c.Publish(context.Background(), id, "science-tech", nil); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 7, 14, 9, 0, 0, 0, time.UTC)
	if err := c.Publish(context.Background(), id, "science-tech", &at); err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.requests, " | ") != "POST /auth/login | POST /articles | POST /articles/science%2F2026%2Foct%2F22%2Fslug/publish | POST /articles/science%2F2026%2Foct%2F22%2Fslug/publish" {
		t.Fatalf("requests %v", f.requests)
	}
	if f.auth[1] != "Bearer tok" || f.auth[2] != "Bearer tok" {
		t.Fatalf("auth %v", f.auth)
	}
	var login map[string]string
	json.Unmarshal([]byte(f.bodies[0]), &login)
	if login["user_id"] != "admin" || login["password"] != "pw" || f.bodies[2] != `{"final_section":"science-tech"}` ||
		f.bodies[3] != `{"final_section":"science-tech","published_at":"2026-07-14T09:00:00Z"}` {
		t.Fatalf("bodies %v", f.bodies)
	}
}

// TestExistingIdIsNotCreated: 200 instead of 201 means the draft was there already.
func TestExistingIdIsNotCreated(t *testing.T) {
	f := &fakeService{answers: map[string]func() (int, string){"POST /articles": answer(200, `{}`)}}
	created, err := NewWithToken(serve(t, f), "tok", http.DefaultClient).Create(context.Background(), Draft{ID: id})
	if err != nil || created {
		t.Fatalf("created %v, err %v", created, err)
	}
}

// TestWithTokenNeverLogsInAndListsDrafts: the given token is sent as is and the list is decoded.
func TestWithTokenNeverLogsInAndListsDrafts(t *testing.T) {
	f := &fakeService{answers: map[string]func() (int, string){
		"GET /articles?status=draft&limit=50": answer(200, `{"items":[{"id":"a/b","status":"draft","suggested_section":"sport"}]}`),
	}}
	items, err := NewWithToken(serve(t, f), "tok-from-page", http.DefaultClient).List(context.Background(), "draft", 50)
	if err != nil || len(items) != 1 || items[0].SuggestedSection != "sport" {
		t.Fatalf("items %+v, err %v", items, err)
	}
	if len(f.requests) != 1 || f.auth[0] != "Bearer tok-from-page" {
		t.Fatalf("requests %v auth %v", f.requests, f.auth)
	}
}

// TestErrorsCarryStatusAndDetail: a problem document becomes *Error; 404 on Get is "not found", not
// an error; a refused login is ErrLoginRefused.
func TestErrorsCarryStatusAndDetail(t *testing.T) {
	f := &fakeService{answers: map[string]func() (int, string){
		"POST /articles/a%2Fb/publish": answer(409, `{"detail":"invalid transition"}`),
		"GET /articles/a%2Fb":          answer(404, `{"detail":"article not found"}`),
		"POST /auth/login":             answer(401, `{"detail":"bad"}`),
	}}
	url := serve(t, f)
	err := NewWithToken(url, "tok", http.DefaultClient).Publish(context.Background(), "a/b", "sport", nil)
	if StatusOf(err) != 409 || !strings.Contains(err.Error(), "invalid transition") {
		t.Fatalf("err = %v", err)
	}
	if _, found, err := NewWithToken(url, "tok", http.DefaultClient).Get(context.Background(), "a/b"); found || err != nil {
		t.Fatalf("get: found %v err %v", found, err)
	}
	_, err = NewWithPassword(url, "admin", "wrong", http.DefaultClient).List(context.Background(), "draft", 1)
	if !errors.Is(err, ErrLoginRefused) || strings.Contains(err.Error(), "wrong") {
		t.Fatalf("err = %v", err)
	}
	if StatusOf(errors.New("other")) != 0 {
		t.Fatal("a plain error has a status")
	}
}

// TestUnreachableServiceIsNotAnAPIError: a closed port gives an error with status 0.
func TestUnreachableServiceIsNotAnAPIError(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	_, err := NewWithToken(server.URL, "tok", http.DefaultClient).List(context.Background(), "draft", 1)
	if err == nil || StatusOf(err) != 0 || !strings.Contains(err.Error(), "unreachable") {
		t.Fatalf("err = %v", err)
	}
}

// TestResetReturnsTheCountsOrTheReason: the counts on 200; a 403 keeps its status and detail.
func TestResetReturnsTheCountsOrTheReason(t *testing.T) {
	f := &fakeService{answers: map[string]func() (int, string){"POST /admin/reset": answer(200, `{"articles":3,"writers":1}`)}}
	c := NewWithToken(serve(t, f), "tok", http.DefaultClient)
	if removed, err := c.Reset(context.Background()); err != nil || removed != (Removed{Articles: 3, Writers: 1}) || f.auth[0] != "Bearer tok" {
		t.Fatalf("%+v %v %v", removed, err, f.auth)
	}
	f.answers["POST /admin/reset"] = answer(403, `{"detail":"reset is disabled: set ALLOW_RESET=true"}`)
	if _, err := c.Reset(context.Background()); StatusOf(err) != 403 || !strings.Contains(err.Error(), "ALLOW_RESET") {
		t.Fatalf("%v", err)
	}
}
