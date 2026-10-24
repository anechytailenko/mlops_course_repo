package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/humatest"

	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/auth"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/newsroom"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/service"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/store"
)

// fakeArticles is an ArticleService that returns fixed answers and records the last call.
type fakeArticles struct {
	article newsroom.Article
	created bool
	err     error
	caller  newsroom.Principal
	draft   service.NewDraft
	text    service.Draft
	id      string
	version int32
	section string
	status  newsroom.Status
	limit   int
	list    []newsroom.Article
	edit    service.Edit
	summary store.Summary
	at      *time.Time
}

// Reset records the caller and deletes nothing.
func (f *fakeArticles) Reset(_ context.Context, p newsroom.Principal) (store.Removed, error) {
	f.caller = p
	return store.Removed{Articles: 4, Writers: 2}, f.err
}

// Summary records the caller and returns the fixed summary.
func (f *fakeArticles) Summary(_ context.Context, p newsroom.Principal) (store.Summary, error) {
	f.caller = p
	return f.summary, f.err
}

// Create records the call and returns the fixed answer.
func (f *fakeArticles) Create(_ context.Context, p newsroom.Principal, d service.NewDraft) (newsroom.Article, bool, error) {
	f.caller, f.draft = p, d
	return f.article, f.created, f.err
}

// List records the call and returns the fixed list.
func (f *fakeArticles) List(_ context.Context, p newsroom.Principal, status newsroom.Status, limit int) ([]newsroom.Article, error) {
	f.caller, f.status, f.limit = p, status, limit
	return f.list, f.err
}

// Get records the call and returns the fixed answer.
func (f *fakeArticles) Get(_ context.Context, p newsroom.Principal, id string) (newsroom.Article, error) {
	f.caller, f.id = p, id
	return f.article, f.err
}

// Update records the call and returns the fixed answer.
func (f *fakeArticles) Update(_ context.Context, p newsroom.Principal, id string, version int32, d service.Draft) (newsroom.Article, error) {
	f.caller, f.id, f.version, f.text = p, id, version, d
	return f.article, f.err
}

// Suggest records the call and returns the fixed answer.
func (f *fakeArticles) Suggest(_ context.Context, p newsroom.Principal, id string) (newsroom.Article, error) {
	f.caller, f.id = p, id
	return f.article, f.err
}

// Publish records the call and returns the fixed answer.
func (f *fakeArticles) Publish(_ context.Context, p newsroom.Principal, id, section string, at *time.Time) (newsroom.Article, error) {
	f.caller, f.id, f.section, f.at = p, id, section, at
	return f.article, f.err
}

// EditPublished records the call and returns the fixed answer.
func (f *fakeArticles) EditPublished(_ context.Context, p newsroom.Principal, id string, version int32, e service.Edit) (newsroom.Article, error) {
	f.caller, f.id, f.version, f.edit = p, id, version, e
	return f.article, f.err
}

// The callers of the handler tests.
var (
	admin  = newsroom.Principal{UserID: newsroom.AdminID, Role: newsroom.RoleAdmin}
	writer = newsroom.Principal{UserID: "profile/donna-lu", Role: newsroom.RoleWriter}
)

// guardianID and encodedID are a Guardian article id and its form in a URL path.
const (
	guardianID = "science/2026/nov/20/brick-wall"
	encodedID  = "science%2F2026%2Fnov%2F20%2Fbrick-wall"
)

// articlesAPI returns a test API over f and a function that makes the Authorization header for p.
func articlesAPI(t *testing.T, f *fakeArticles) (humatest.TestAPI, func(newsroom.Principal) string) {
	t.Helper()
	tokens, err := auth.New(testSecret, time.Hour, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	_, api := humatest.New(t, Config())
	api.UseMiddleware(Authenticate(api, tokens))
	Register(api, NewServer(fakeUsers{}, tokens, f))
	return api, bearer(t, tokens)
}

// bearer returns a function that makes the Authorization header of a token for p.
func bearer(t *testing.T, tokens *auth.Tokens) func(newsroom.Principal) string {
	return func(p newsroom.Principal) string {
		token, _, err := tokens.Issue(p)
		if err != nil {
			t.Fatal(err)
		}
		return "Authorization: Bearer " + token
	}
}

// decode reads a JSON response body into v.
func decode(t *testing.T, body []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(body, v); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
}

// draft is the article most fakes return.
func draft() newsroom.Article {
	return newsroom.Article{ID: guardianID, AuthorID: writer.UserID, Status: newsroom.StatusDraft, Headline: "Brick wall", LockVersion: 1}
}

// TestCreateArticleForAuthor checks the simulator's request: id, author and text reach the service, 201.
func TestCreateArticleForAuthor(t *testing.T) {
	f := &fakeArticles{article: draft(), created: true}
	api, auth := articlesAPI(t, f)
	resp := api.Post("/articles", auth(admin), map[string]any{
		"id": guardianID, "author": map[string]any{"id": "profile/donna-lu", "name": "Donna Lu"}, "headline": "Brick wall",
	})
	if resp.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", resp.Code, resp.Body)
	}
	if f.caller != admin || f.draft.ID != guardianID || f.draft.Author == nil || *f.draft.Author != (service.Author{ID: "profile/donna-lu", Name: "Donna Lu"}) {
		t.Fatalf("call %+v by %+v", f.draft, f.caller)
	}
	var out Article
	decode(t, resp.Body.Bytes(), &out)
	if out.ID != guardianID || out.AuthorID != "profile/donna-lu" || out.Status != "draft" {
		t.Fatalf("%+v", out)
	}
}

// TestCreateExistingIDReturns200 checks that a rerun of the simulator is answered 200, not 201.
func TestCreateExistingIDReturns200(t *testing.T) {
	api, auth := articlesAPI(t, &fakeArticles{article: draft()})
	if resp := api.Post("/articles", auth(admin), map[string]any{"id": guardianID, "headline": "x"}); resp.Code != http.StatusOK {
		t.Fatalf("status %d", resp.Code)
	}
}

// TestDomainErrorsBecomeStatusCodes checks the mapping of every service error to a problem status.
func TestDomainErrorsBecomeStatusCodes(t *testing.T) {
	cases := map[error]int{
		newsroom.ErrForbidden:            http.StatusForbidden,
		newsroom.ErrNotFound:             http.StatusNotFound,
		newsroom.ErrInvalidTransition:    http.StatusConflict,
		store.ErrStaleVersion:            http.StatusConflict,
		store.ErrIDInUse:                 http.StatusConflict,
		service.ErrEmptyEdit:             http.StatusUnprocessableEntity,
		service.ErrAuthorNameRequired:    http.StatusUnprocessableEntity,
		store.ErrUnknownAuthor:           http.StatusUnprocessableEntity,
		service.ErrBadEventTime:          http.StatusUnprocessableEntity,
		newsroom.ErrLabelFinal:           http.StatusConflict,
		service.ErrSuggestionUnavailable: http.StatusServiceUnavailable,
		errors.New("connection refused"): http.StatusInternalServerError,
	}
	for err, want := range cases {
		t.Run(err.Error(), func(t *testing.T) {
			api, auth := articlesAPI(t, &fakeArticles{err: fmt.Errorf("wrapped: %w", err)})
			resp := api.Get("/articles/"+encodedID, auth(admin))
			if resp.Code != want {
				t.Fatalf("status %d, want %d", resp.Code, want)
			}
			if want == http.StatusInternalServerError && strings.Contains(resp.Body.String(), "connection refused") {
				t.Fatal("internal error text reached the client")
			}
		})
	}
}

// TestSuggestionHiddenInHoldout checks that a suggestion is returned only if it is shown (F5).
func TestSuggestionHiddenInHoldout(t *testing.T) {
	for shown, want := range map[bool]bool{true: true, false: false} {
		a := draft()
		section, now := "science-tech", time.Now()
		a.SuggestedSection, a.SuggestionShown, a.SuggestedAt = &section, &shown, &now
		api, auth := articlesAPI(t, &fakeArticles{article: a})
		var out Article
		decode(t, api.Get("/articles/"+encodedID, auth(admin)).Body.Bytes(), &out)
		if (out.SuggestedSection != nil) != want {
			t.Fatalf("shown %v: suggestion %v", shown, out.SuggestedSection)
		}
	}
}

// TestHandlersPassDecodedIDAndBody checks each operation on one article: the path id arrives with
// its slashes, together with If-Match, the section and the body fields.
func TestHandlersPassDecodedIDAndBody(t *testing.T) {
	f := &fakeArticles{article: draft()}
	api, auth := articlesAPI(t, f)
	api.Put("/articles/"+encodedID, auth(writer), "If-Match: 3", map[string]any{"headline": "New"})
	if f.id != guardianID || f.version != 3 || f.text.Headline != "New" || f.caller != writer {
		t.Fatalf("update %+v", f)
	}
	api.Post("/articles/"+encodedID+"/suggest", auth(admin))
	if f.id != guardianID || f.caller != admin {
		t.Fatalf("suggest %+v", f)
	}
	api.Post("/articles/"+encodedID+"/publish", auth(admin), map[string]any{"final_section": "society"})
	if f.section != "society" || f.at != nil {
		t.Fatalf("publish %+v", f)
	}
	api.Post("/articles/"+encodedID+"/publish", auth(admin), map[string]any{"final_section": "society", "published_at": "2026-07-14T09:00:00Z"})
	if f.at == nil || !f.at.Equal(time.Date(2026, 7, 14, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("replayed publish %+v", f.at)
	}
	api.Post("/articles", auth(admin), map[string]any{"id": guardianID, "headline": "H", "created_at": "2026-07-14T08:00:00Z"})
	if f.draft.CreatedAt == nil || f.draft.CreatedAt.Hour() != 8 {
		t.Fatalf("replayed create %+v", f.draft)
	}
	api.Patch("/articles/"+encodedID, auth(admin), "If-Match: 4", map[string]any{"section": "politics"})
	if f.version != 4 || f.edit.Section == nil || *f.edit.Section != "politics" || f.edit.Headline != nil {
		t.Fatalf("edit %+v", f.edit)
	}
}

// TestListArticlesDefaultsToDrafts checks the admin's draft list: default status and limit, and []
// for an empty list.
func TestListArticlesDefaultsToDrafts(t *testing.T) {
	f := &fakeArticles{}
	api, auth := articlesAPI(t, f)
	resp := api.Get("/articles", auth(admin))
	if resp.Code != http.StatusOK || f.status != newsroom.StatusDraft || f.limit != 50 || !strings.Contains(resp.Body.String(), `"items":[]`) {
		t.Fatalf("status %d, %+v, %s", resp.Code, f, resp.Body)
	}
}

// TestRealMuxRoutesEncodedIDs checks the production router (http.ServeMux through humago): an id
// with %2F reaches /articles/{id} and /articles/{id}/publish as one decoded value.
func TestRealMuxRoutesEncodedIDs(t *testing.T) {
	tokens, _ := auth.New(testSecret, time.Hour, time.Now)
	f := &fakeArticles{article: draft()}
	mux := http.NewServeMux()
	New(mux, NewServer(fakeUsers{}, tokens, f), tokens)
	header := strings.TrimPrefix(bearer(t, tokens)(admin), "Authorization: ")
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/articles/" + encodedID},
		{http.MethodPost, "/articles/" + encodedID + "/publish"},
	} {
		f.id = ""
		req := httptest.NewRequest(c.method, c.path, strings.NewReader(`{"final_section":"sport"}`))
		req.Header.Set("Authorization", header)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || f.id != guardianID {
			t.Fatalf("%s %s: status %d, id %q: %s", c.method, c.path, rec.Code, f.id, rec.Body)
		}
	}
}

// TestSummaryGivesCountsAndDays: the admin gets the counts and the days as yyyy-mm-dd; the path is
// not taken for an article id; a writer gets 403 from the service.
func TestSummaryGivesCountsAndDays(t *testing.T) {
	first, last := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)
	f := &fakeArticles{summary: store.Summary{Drafts: 3, Published: 2, Days: 2, FirstDay: &first, LastDay: &last}}
	api, auth := articlesAPI(t, f)
	resp := api.Get("/articles/summary", auth(admin))
	want := `{"drafts":3,"published":2,"first_day":"2026-07-01","last_day":"2026-11-27","days":2,"undated":0}`
	if resp.Code != http.StatusOK || strings.TrimSpace(resp.Body.String()) != want || f.caller != admin || f.id != "" {
		t.Fatalf("%d %s caller %+v id %q", resp.Code, resp.Body, f.caller, f.id)
	}
	f.summary, f.err = store.Summary{}, newsroom.ErrForbidden
	if resp := api.Get("/articles/summary", auth(writer)); resp.Code != http.StatusForbidden {
		t.Fatalf("writer: %d", resp.Code)
	}
	f.err = nil
	if resp := api.Get("/articles/summary", auth(admin)); !strings.Contains(resp.Body.String(), `"first_day":null`) {
		t.Fatalf("empty: %s", resp.Body)
	}
}

// TestResetAnswersWhatWasDeletedOr403: the counts for the admin; the disabled flag is a 403 that says
// how to turn it on.
func TestResetAnswersWhatWasDeletedOr403(t *testing.T) {
	f := &fakeArticles{}
	api, auth := articlesAPI(t, f)
	if resp := api.Post("/admin/reset", auth(admin)); resp.Code != http.StatusOK || strings.TrimSpace(resp.Body.String()) != `{"articles":4,"writers":2}` {
		t.Fatalf("%d %s", resp.Code, resp.Body)
	}
	f.err = service.ErrResetDisabled
	if resp := api.Post("/admin/reset", auth(admin)); resp.Code != http.StatusForbidden || !strings.Contains(resp.Body.String(), "ALLOW_RESET") {
		t.Fatalf("%d %s", resp.Code, resp.Body)
	}
}
