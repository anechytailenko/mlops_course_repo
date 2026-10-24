package auth

import (
	"context"

	"github.com/anechytailenko/mlops_course_repo/services/article-service/internal/newsroom"
)

// principalKey is the private context key of the authenticated principal.
type principalKey struct{}

// WithPrincipal returns a copy of ctx that carries p; the API middleware calls it after Verify.
func WithPrincipal(ctx context.Context, p newsroom.Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// FromContext returns the principal of the request and true, or false if the request was not
// authenticated (an open operation such as login).
func FromContext(ctx context.Context) (newsroom.Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(newsroom.Principal)
	return p, ok
}
