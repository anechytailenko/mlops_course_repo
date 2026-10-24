package api

import (
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/auth"
	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/newsroom"
)

// Verifier turns a bearer token into a principal; *auth.Tokens implements it.
type Verifier interface {
	Verify(token string) (newsroom.Principal, error)
}

// rejectAll is the Verifier used when only the OpenAPI document is generated.
type rejectAll struct{}

// Verify always fails.
func (rejectAll) Verify(string) (newsroom.Principal, error) {
	return newsroom.Principal{}, auth.ErrInvalidToken
}

// Authenticate returns a Huma middleware (Decorator around every operation). For an operation with
// a security requirement it reads Authorization: Bearer <token>, verifies it with v and puts the
// principal into the request context (auth.FromContext); a missing or invalid token gets 401 before
// any input is parsed. Open operations such as login pass through unchanged.
func Authenticate(api huma.API, v Verifier) func(huma.Context, func(huma.Context)) {
	return func(ctx huma.Context, next func(huma.Context)) {
		if op := ctx.Operation(); op == nil || len(op.Security) == 0 {
			next(ctx)
			return
		}
		token, ok := strings.CutPrefix(ctx.Header("Authorization"), "Bearer ")
		if !ok || token == "" {
			unauthorized(api, ctx, "missing bearer token")
			return
		}
		p, err := v.Verify(token)
		if err != nil {
			unauthorized(api, ctx, "invalid or expired token")
			return
		}
		next(huma.WithContext(ctx, auth.WithPrincipal(ctx.Context(), p)))
	}
}

// unauthorized writes a 401 problem with the WWW-Authenticate header of RFC 6750.
func unauthorized(api huma.API, ctx huma.Context, msg string) {
	ctx.SetHeader("WWW-Authenticate", `Bearer realm="article-service"`)
	_ = huma.WriteErr(api, ctx, http.StatusUnauthorized, msg)
}
