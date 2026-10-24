package api

import (
	"fmt"
	"net/http"
	"os"
	"slices"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/humatest"

	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/newsroom"
)

// newTestAPI returns a test API with every operation registered on NotImplemented handlers.
func newTestAPI(t *testing.T) humatest.TestAPI {
	t.Helper()
	_, api := humatest.New(t, Config())
	Register(api, NotImplemented{})
	return api
}

// enum returns the enum values of a schema as strings, sorted.
func enum(s *huma.Schema) []string {
	var values []string
	for _, v := range s.Enum {
		values = append(values, fmt.Sprint(v))
	}
	slices.Sort(values)
	return values
}

// sorted converts values of a string type to sorted strings.
func sorted[T ~string](values []T) []string {
	var out []string
	for _, v := range values {
		out = append(out, string(v))
	}
	slices.Sort(out)
	return out
}

// TestOperationsOfDesign checks that every endpoint of design 6.8 exists with its method,
// operation id and security: only login is open. submit and the review queue are gone. Every
// operation with input answers 422 for an invalid one; the summary and the reset take none.
func TestOperationsOfDesign(t *testing.T) {
	spec := newTestAPI(t).OpenAPI()
	want := []struct{ method, path, id string }{
		{http.MethodPost, "/auth/login", "login"},
		{http.MethodPost, "/articles", "createArticle"},
		{http.MethodGet, "/articles", "listArticles"},
		{http.MethodGet, "/articles/summary", "articleSummary"},
		{http.MethodPost, "/admin/reset", "resetNewsroom"},
		{http.MethodGet, "/articles/{id}", "getArticle"},
		{http.MethodPut, "/articles/{id}", "updateArticle"},
		{http.MethodPost, "/articles/{id}/suggest", "suggestSection"},
		{http.MethodPost, "/articles/{id}/publish", "publishArticle"},
		{http.MethodPatch, "/articles/{id}", "editPublished"},
	}
	for _, w := range want {
		item := spec.Paths[w.path]
		if item == nil {
			t.Fatalf("path %s missing", w.path)
		}
		op := map[string]*huma.Operation{
			http.MethodGet: item.Get, http.MethodPost: item.Post, http.MethodPut: item.Put, http.MethodPatch: item.Patch,
		}[w.method]
		if op == nil || op.OperationID != w.id {
			t.Fatalf("%s %s: operation %v, want %s", w.method, w.path, op, w.id)
		}
		if open := len(op.Security) == 0; open != (w.id == "login") {
			t.Errorf("%s: security %v", w.id, op.Security)
		}
		if _, ok := op.Responses["422"]; !ok && w.id != "articleSummary" && w.id != "resetNewsroom" {
			t.Errorf("%s: no 422 response for invalid input", w.id)
		}
	}
	if _, ok := spec.Paths["/articles/{id}/suggest"].Post.Responses["503"]; !ok {
		t.Error("suggestSection: no 503 for a model that does not answer")
	}
	operations := 0
	for _, item := range spec.Paths {
		for _, op := range []*huma.Operation{item.Get, item.Post, item.Put, item.Patch, item.Delete} {
			if op != nil {
				operations++
			}
		}
	}
	if operations != len(want) {
		t.Fatalf("%d operations, want %d", operations, len(want))
	}
}

// TestEnumsMatchNewsroom checks that sections, statuses and roles in the contract equal the Go
// lists that the migration tests compare with the database.
func TestEnumsMatchNewsroom(t *testing.T) {
	spec := newTestAPI(t).OpenAPI()
	schemas := spec.Components.Schemas.Map()
	var sections []string
	for _, s := range newsroom.Sections {
		sections = append(sections, s.ID)
	}
	slices.Sort(sections)
	cases := []struct {
		name string
		got  *huma.Schema
		want []string
	}{
		{"publish final_section", schemas["PublishInputBody"].Properties["final_section"], sections},
		{"edit published section", schemas["EditPublishedInputBody"].Properties["section"], sections},
		{"list status", spec.Paths["/articles"].Get.Parameters[0].Schema, sorted(newsroom.Statuses)},
		{"article status", schemas["Article"].Properties["status"], sorted(newsroom.Statuses)},
		{"token role", schemas["TokenOutputBody"].Properties["role"], sorted(newsroom.Roles)},
	}
	for _, c := range cases {
		if got := enum(c.got); !slices.Equal(got, c.want) {
			t.Errorf("%s: enum %v, want %v", c.name, got, c.want)
		}
	}
}

// TestArticleHidesHoldout checks that the response never tells a publisher about the holdout.
func TestArticleHidesHoldout(t *testing.T) {
	properties := newTestAPI(t).OpenAPI().Components.Schemas.Map()["Article"].Properties
	for _, hidden := range []string{"suggestion_shown", "suggestion_model_version", "password_hash"} {
		if _, ok := properties[hidden]; ok {
			t.Errorf("Article exposes %s", hidden)
		}
	}
}

// TestNotImplementedAnswers501 checks that a valid request reaches the handler and gets a problem document.
func TestNotImplementedAnswers501(t *testing.T) {
	resp := newTestAPI(t).Post("/articles/science%2F2026%2Fnov%2F20%2Fx/suggest")
	if resp.Code != http.StatusNotImplemented {
		t.Fatalf("status %d, want 501: %s", resp.Code, resp.Body)
	}
	if ct := resp.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("content type %q", ct)
	}
}

// TestInvalidInputIsRejectedBeforeHandler checks the validation Huma derives from the struct tags.
func TestInvalidInputIsRejectedBeforeHandler(t *testing.T) {
	api := newTestAPI(t)
	cases := []struct {
		name string
		do   func() int
	}{
		{"unknown section", func() int {
			return api.Post("/articles/sport%2Fx/publish", map[string]any{"final_section": "weather"}).Code
		}},
		{"empty headline", func() int { return api.Post("/articles", map[string]any{"headline": ""}).Code }},
		{"article id without slash", func() int {
			return api.Post("/articles", map[string]any{"id": "brick-wall", "headline": "x"}).Code
		}},
		{"author id with a space", func() int {
			return api.Post("/articles", map[string]any{"headline": "x", "author": map[string]any{"id": "profile/jane doe"}}).Code
		}},
		{"edit without If-Match", func() int { return api.Put("/articles/sport%2Fx", map[string]any{"headline": "x"}).Code }},
		{"unknown status", func() int { return api.Get("/articles?status=in_review").Code }},
		{"limit above 200", func() int { return api.Get("/articles?limit=500").Code }},
		{"login without password", func() int {
			return api.Post("/auth/login", map[string]any{"user_id": "admin"}).Code
		}},
		{"unknown body field", func() int {
			return api.Post("/auth/login", map[string]any{"user_id": "admin", "password": "x", "role": "admin"}).Code
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if code := c.do(); code != http.StatusUnprocessableEntity {
				t.Fatalf("status %d, want 422", code)
			}
		})
	}
}

// TestCommittedSpecIsCurrent checks that api/openapi.yaml equals the document generated from code.
func TestCommittedSpecIsCurrent(t *testing.T) {
	committed, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	generated, err := Spec()
	if err != nil {
		t.Fatal(err)
	}
	if string(committed) != string(generated) {
		t.Fatal("api/openapi.yaml is stale: run make openapi")
	}
}
