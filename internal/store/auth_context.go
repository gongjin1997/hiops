package store

import (
	"context"
	"strings"
)

// Authenticated subject types propagated through request contexts (方案 7.1, P5-01).
const (
	SubjectTypeUser           = "user"
	SubjectTypePersonalToken  = "personal_token"
	SubjectTypeServiceAccount = "service_account"
)

type subjectTypeCtxKey struct{}

// WithSubjectType attaches the authenticated principal kind ("user", "personal_token",
// or "service_account") to ctx so downstream authorization and audit layers enforce
// strict subject isolation.
func WithSubjectType(ctx context.Context, subjectType string) context.Context {
	st := strings.TrimSpace(subjectType)
	if st == "" {
		return ctx
	}
	return context.WithValue(ctx, subjectTypeCtxKey{}, st)
}

// SubjectTypeFromContext returns the authenticated principal kind attached to ctx,
// or "" when absent (e.g., background worker execution outside an HTTP request).
func SubjectTypeFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(subjectTypeCtxKey{}).(string); ok {
		return v
	}
	return ""
}
