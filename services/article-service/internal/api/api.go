// Package api declares the HTTP contract of article-service (design 6.8) with Huma: request and
// response types, operations, roles in the description, and the error codes of each operation.
// The OpenAPI document is generated from this code (code-first) and committed as api/openapi.yaml.
// Section, status and role enums in types.go are kept equal to package newsroom by a test.
package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
)

// Title and Version name the API in the OpenAPI document.
const (
	Title   = "Newsroom article-service"
	Version = "0.2.0"
)

// LocalServer is the address the service listens on in Docker Compose.
const LocalServer = "http://localhost:8080"

// bearerAuth is the security scheme name of the JWT issued by POST /auth/login.
const bearerAuth = "bearerAuth"

// Handlers is what the API calls; one method per operation, with Huma input and output types.
// Server is the real implementation; NotImplemented builds the spec without a database.
type Handlers interface {
	Login(context.Context, *LoginInput) (*TokenOutput, error)
	CreateArticle(context.Context, *CreateArticleInput) (*CreatedArticleOutput, error)
	ListArticles(context.Context, *ListArticlesInput) (*ArticleListOutput, error)
	Summary(context.Context, *struct{}) (*SummaryOutput, error)
	Reset(context.Context, *struct{}) (*ResetOutput, error)
	GetArticle(context.Context, *ArticleIDInput) (*ArticleOutput, error)
	UpdateArticle(context.Context, *UpdateArticleInput) (*ArticleOutput, error)
	SuggestSection(context.Context, *ArticleIDInput) (*ArticleOutput, error)
	PublishArticle(context.Context, *PublishInput) (*ArticleOutput, error)
	EditPublished(context.Context, *EditPublishedInput) (*ArticleOutput, error)
}

// Config returns the Huma configuration: OpenAPI 3.1, the local server, the JWT scheme,
// Swagger UI at /docs and the spec at /openapi.yaml. Errors are RFC 9457 problem details.
func Config() huma.Config {
	config := huma.DefaultConfig(Title, Version)
	config.Info.Description = "Drafts get a section suggestion from the model; the writer or the admin publishes them under a section, which is the label (docs/design.md). Ids in paths are URL-encoded: science%2F2026%2Fnov%2F20%2Fslug."
	config.Servers = []*huma.Server{{URL: LocalServer, Description: "Docker Compose"}}
	config.Components.SecuritySchemes = map[string]*huma.SecurityScheme{
		bearerAuth: {Type: "http", Scheme: "bearer", BearerFormat: "JWT"},
	}
	config.DocsRenderer = huma.DocsRendererSwaggerUI
	config.CreateHooks = nil
	config.SchemasPath = ""
	return config
}

// New mounts the API on mux: the authentication middleware with v, then every operation of h.
// Returns the Huma API.
func New(mux *http.ServeMux, h Handlers, v Verifier) huma.API {
	api := humago.New(mux, Config())
	api.UseMiddleware(Authenticate(api, v))
	Register(api, h)
	return api
}

// Spec builds the API with NotImplemented handlers and returns its OpenAPI document as YAML.
func Spec() ([]byte, error) {
	return New(http.NewServeMux(), NotImplemented{}, rejectAll{}).OpenAPI().YAML()
}

// Register adds the ten operations of design 6.8 to api, each with its roles, status codes and handler.
func Register(api huma.API, h Handlers) {
	huma.Register(api, huma.Operation{
		OperationID: "login", Method: http.MethodPost, Path: "/auth/login", Tags: []string{"auth"},
		Summary:     "Log in with user id and password",
		Description: "Returns a JWT carrying user_id and role. 401 for a wrong id or password, without saying which (design 6.4).",
		Errors:      []int{http.StatusUnauthorized},
	}, h.Login)
	huma.Register(api, secured(huma.Operation{
		OperationID: "createArticle", Method: http.MethodPost, Path: "/articles", Tags: []string{"articles"},
		Summary:       "Create a draft",
		Description:   "Writer: own draft. Admin: any author; an unknown author becomes a writer (author.name required). An existing id of the same author returns 200 with the stored article; of another author, 409. No suggestion yet: suggestion-worker adds it within seconds.",
		DefaultStatus: http.StatusCreated,
		Errors:        []int{http.StatusConflict},
	}), h.CreateArticle)
	huma.Register(api, secured(huma.Operation{
		OperationID: "listArticles", Method: http.MethodGet, Path: "/articles", Tags: []string{"articles"},
		Summary:     "List drafts or published articles",
		Description: "Most recently changed first. Admin: every article; writer: own drafts and every published article.",
	}), h.ListArticles)
	huma.Register(api, secured(huma.Operation{
		OperationID: "articleSummary", Method: http.MethodGet, Path: "/articles/summary", Tags: []string{"admin"},
		Summary:     "Count the articles and give the period of their days",
		Description: "Admin only. Drafts and published articles, and the first and last date found in the article ids (section/yyyy/mon/dd/slug), which for Guardian ids is the first publication day. The admin panel shows it next to the corpus period of newsroom-simulator.",
	}), h.Summary)
	huma.Register(api, secured(huma.Operation{
		OperationID: "resetNewsroom", Method: http.MethodPost, Path: "/admin/reset", Tags: []string{"admin"},
		Summary:     "Empty the newsroom database (local demo only)",
		Description: "Admin only, and only when the service runs with ALLOW_RESET=true (403 otherwise). Deletes every article and every user except admin and staff, in one transaction; the sections stay. The Init button of newsroom-web calls it through newsroom-simulator, then syncs the corpus again.",
	}), h.Reset)
	huma.Register(api, secured(huma.Operation{
		OperationID: "getArticle", Method: http.MethodGet, Path: "/articles/{id}", Tags: []string{"articles"},
		Summary:     "Read one article",
		Description: "A draft with its suggestion, or a published article. Writers see their own drafts and every published article.",
		Errors:      []int{http.StatusNotFound},
	}), h.GetArticle)
	huma.Register(api, secured(huma.Operation{
		OperationID: "updateArticle", Method: http.MethodPut, Path: "/articles/{id}", Tags: []string{"articles"},
		Summary:     "Replace the text of a draft",
		Description: "Author or admin, status draft. Clears the suggestion; suggestion-worker classifies the new text. 409 if If-Match is not the current lock_version or the article is published.",
		Errors:      []int{http.StatusNotFound, http.StatusConflict},
	}), h.UpdateArticle)
	huma.Register(api, secured(huma.Operation{
		OperationID: "suggestSection", Method: http.MethodPost, Path: "/articles/{id}/suggest", Tags: []string{"admin"},
		Summary:     "Ask the model for the section of a draft now",
		Description: "Admin only, status draft. Calls classifier-service with a 1 s timeout, stores and returns the suggestion; 503 if the model does not answer (F3).",
		Errors:      []int{http.StatusNotFound, http.StatusConflict, http.StatusServiceUnavailable},
	}), h.SuggestSection)
	huma.Register(api, secured(huma.Operation{
		OperationID: "publishArticle", Method: http.MethodPost, Path: "/articles/{id}/publish", Tags: []string{"articles"},
		Summary:     "Publish under the chosen section",
		Description: "Author or admin. draft → published; final_section is the label. 409 if already published.",
		Errors:      []int{http.StatusNotFound, http.StatusConflict},
	}), h.PublishArticle)
	huma.Register(api, secured(huma.Operation{
		OperationID: "editPublished", Method: http.MethodPatch, Path: "/articles/{id}", Tags: []string{"articles"},
		Summary:     "Edit a published article",
		Description: "Author or admin. Status stays published; any of headline, standfirst, body and section. A new section is a correction in clean.decisions. 409 if If-Match is not the current lock_version or the article is a draft.",
		Errors:      []int{http.StatusNotFound, http.StatusConflict},
	}), h.EditPublished)
}

// secured adds the JWT requirement and the 401 and 403 responses every non-login operation has.
func secured(op huma.Operation) huma.Operation {
	op.Security = []map[string][]string{{bearerAuth: {}}}
	op.Errors = append([]int{http.StatusUnauthorized, http.StatusForbidden}, op.Errors...)
	return op
}
