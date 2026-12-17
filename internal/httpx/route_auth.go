package httpx

import (
	"database/sql"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// ScopeKind describes how a /api/v1 route resolves its authorization scope.
type ScopeKind string

const (
	ScopePublic        ScopeKind = "public"
	ScopeAuthenticated ScopeKind = "authenticated"
	ScopePlatform      ScopeKind = "platform"
	ScopeEnvironment   ScopeKind = "environment"
	ScopeApplication   ScopeKind = "application"
	ScopeResource      ScopeKind = "resource"
)

// RouteSpec declares the authorization and OpenAPI metadata for a single /api/v1 or legacy route (方案 3.4, 7.3).
type RouteSpec struct {
	Method               string
	Pattern              string    // Canonical suffix under /api/v1 (e.g. "/environments/{project}/releases")
	Permission           string    // Required permission code (e.g. "release.release:read")
	AnyOf                []string  // Optional OR-list of permission codes (any single match permits)
	PlatformPermission   string    // Optional platform-level permission that also authorizes this route (e.g. system.environment:write)
	Scope                ScopeKind // public, authenticated, platform, environment, application, resource
	EnvParam             string    // Path value name for environment ID (defaults to "project" for env/app/resource scopes)
	ScopeParam           string    // Path value name for application slug or resource ID
	DenyStatus           int       // Optional HTTP status when denied (defaults to 403)
	LegacyActiveEnv      bool      // True for legacy routes whose environment scope comes from the active session scope
	OperationID          string    // Optional OpenAPI operationId override
	Tag                  string    // Optional OpenAPI domain tag override
	Summary              string    // Optional OpenAPI summary override
	Idempotent           bool      // True when execution-creating POST supports/requires Idempotency-Key
	AsyncAccepted        bool      // True when handler returns 202 Accepted for background scheduler execution
	StreamSSE            bool      // True when handler streams text/event-stream events with Last-Event-ID
	Request              any       // Go value reflecting the actual payload, without server-derived fields.
	NoRequestBody        bool      // Explicit action without a payload (not a missing contract).
	RequestMediaType     string    // Defaults to application/json.
	AdditionalMediaTypes []string  // Alternative content types sharing the same schema.
	RequestOptional      bool      // Allows omission of a declared payload.
	Response             any       // Optional Go struct zero-value for OpenAPI response schema reflection (G01)
}

// EffectivePermissions returns all permission codes declared on the route.
func (s RouteSpec) EffectivePermissions() []string {
	if s.Permission != "" {
		out := make([]string, 0, 1+len(s.AnyOf))
		out = append(out, s.Permission)
		out = append(out, s.AnyOf...)
		return out
	}
	if len(s.AnyOf) > 0 {
		out := make([]string, len(s.AnyOf))
		copy(out, s.AnyOf)
		return out
	}
	return nil
}

// RouteAuthorizer wraps a route handler to enforce the declared RouteSpec.
type RouteAuthorizer func(spec RouteSpec, next http.HandlerFunc) http.HandlerFunc

// RouteRegistry records every declared /api/v1 route and applies unified authorization
// and optional idempotency middleware.
type RouteRegistry struct {
	mu           sync.Mutex
	legacyPrefix string
	authorizer   RouteAuthorizer
	idemDB       *sql.DB
	idemTTL      time.Duration
	idemScope    func(*http.Request) string
	specs        []RouteSpec
	legacySpecs  []RouteSpec
}

// NewRouteRegistry creates a per-server route registry with optional legacy /api/v1 alias prefix
// and unified IAM authorization middleware.
func NewRouteRegistry(legacyPrefix string, authorizer RouteAuthorizer) *RouteRegistry {
	return &RouteRegistry{
		legacyPrefix: legacyPrefix,
		authorizer:   authorizer,
	}
}

// SetIdempotency enables automatic DB-backed Idempotency-Key replay/conflict enforcement
// for any /api/v1 route registered with spec.Idempotent=true.
func (r *RouteRegistry) SetIdempotency(db *sql.DB, ttl time.Duration, actorScope func(*http.Request) string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.idemDB = db
	r.idemTTL = ttl
	r.idemScope = actorScope
}

func validateRouteSpec(kind string, spec RouteSpec) {
	if spec.Method == "" || spec.Pattern == "" {
		panic(fmt.Sprintf("%s route missing method or pattern: %+v", kind, spec))
	}
	switch spec.Scope {
	case ScopePublic, ScopeAuthenticated:
		return
	case ScopePlatform, ScopeEnvironment, ScopeApplication, ScopeResource:
		if spec.Permission == "" && len(spec.AnyOf) == 0 && spec.PlatformPermission == "" {
			panic(fmt.Sprintf("%s route %s %s missing declared permission", kind, spec.Method, spec.Pattern))
		}
	default:
		panic(fmt.Sprintf("%s route %s %s missing or invalid scope %q", kind, spec.Method, spec.Pattern, spec.Scope))
	}
}

// RegisterAPI validates and mounts a declared /api/v1 route on m.
// Routes lacking an explicit scope or permission panic immediately at startup (P5-01).
func RegisterAPI(m *http.ServeMux, reg *RouteRegistry, legacyPrefix string, spec RouteSpec, h http.HandlerFunc) {
	spec = normalizeRouteSpec(spec)
	validateRouteSpec("api", spec)
	if reg != nil {
		reg.mu.Lock()
		reg.specs = append(reg.specs, spec)
		idemDB, idemTTL, idemScope := reg.idemDB, reg.idemTTL, reg.idemScope
		reg.mu.Unlock()
		if spec.Idempotent && idemDB != nil {
			h = IdempotencyMiddleware(idemDB, idemTTL, false, idemScope, h)
		}
		if reg.authorizer != nil {
			h = reg.authorizer(spec, h)
		}
		if legacyPrefix == "" {
			legacyPrefix = reg.legacyPrefix
		}
	}
	handleAPI(m, legacyPrefix, spec.Method, spec.Pattern, h)
}

// RegisterEnvAPI registers both canonical /environments/{project}<suffix> and compatibility
// /projects/{project}<suffix> routes with the same declared authorization spec.
// Only the canonical /environments/{project}<suffix> entry is recorded in the route registry.
func RegisterEnvAPI(m *http.ServeMux, reg *RouteRegistry, legacyPrefix string, spec RouteSpec, h http.HandlerFunc) {
	suffix := spec.Pattern
	if !strings.HasPrefix(suffix, "/") {
		suffix = "/" + suffix
	}
	canonical := spec
	canonical.Pattern = "/environments/{project}" + suffix
	if canonical.Scope == "" {
		canonical.Scope = ScopeEnvironment
	}
	if canonical.EnvParam == "" {
		canonical.EnvParam = "project"
	}
	RegisterAPI(m, reg, legacyPrefix, canonical, h)

	alias := canonical
	alias.Pattern = "/projects/{project}" + suffix
	wrapped := h
	if reg != nil && reg.authorizer != nil {
		wrapped = reg.authorizer(alias, h)
	}
	if legacyPrefix == "" && reg != nil {
		legacyPrefix = reg.legacyPrefix
	}
	handleAPI(m, legacyPrefix, alias.Method, alias.Pattern, wrapped)
}

// RegisterLegacy mounts a legacy route directly on spec.Pattern with unified IAM authorization
// and records its declared RouteSpec for permission matrix verification.
func RegisterLegacy(m *http.ServeMux, reg *RouteRegistry, spec RouteSpec, h http.HandlerFunc) {
	spec.Method = strings.ToUpper(strings.TrimSpace(spec.Method))
	validateRouteSpec("legacy", spec)
	if reg != nil {
		reg.mu.Lock()
		reg.legacySpecs = append(reg.legacySpecs, spec)
		reg.mu.Unlock()
		if reg.authorizer != nil {
			h = reg.authorizer(spec, h)
		}
	}
	m.HandleFunc(spec.Method+" "+spec.Pattern, h)
}

// Validate checks every registered canonical and legacy route against validPerm,
// failing startup if any route omits permissions or references an unknown code.
func (r *RouteRegistry) Validate(validPerm func(string) bool) error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	all := make([]RouteSpec, 0, len(r.specs)+len(r.legacySpecs))
	all = append(all, r.specs...)
	all = append(all, r.legacySpecs...)
	r.mu.Unlock()
	for _, spec := range all {
		if spec.Scope == ScopePublic || spec.Scope == ScopeAuthenticated {
			continue
		}
		perms := spec.EffectivePermissions()
		if spec.PlatformPermission != "" {
			perms = append(perms, spec.PlatformPermission)
		}
		if len(perms) == 0 {
			return fmt.Errorf("route %s %s has no declared permission", spec.Method, spec.Pattern)
		}
		if validPerm != nil {
			for _, p := range perms {
				if !validPerm(p) {
					return fmt.Errorf("route %s %s declares unknown permission %q", spec.Method, spec.Pattern, p)
				}
			}
		}
	}
	return nil
}

// Specs returns a snapshot of all declared canonical /api/v1 routes.
func (r *RouteRegistry) Specs() []RouteSpec {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]RouteSpec, len(r.specs))
	copy(out, r.specs)
	return out
}

// LegacySpecs returns a snapshot of all declared legacy routes with IAM authorization specs.
func (r *RouteRegistry) LegacySpecs() []RouteSpec {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]RouteSpec, len(r.legacySpecs))
	copy(out, r.legacySpecs)
	return out
}

func normalizeRouteSpec(spec RouteSpec) RouteSpec {
	spec.Method = strings.ToUpper(strings.TrimSpace(spec.Method))
	if spec.Scope == "" {
		if strings.HasPrefix(spec.Pattern, "/environments/") || strings.HasPrefix(spec.Pattern, "/projects/") {
			spec.Scope = ScopeEnvironment
		} else if strings.HasPrefix(spec.Pattern, "/system/") || strings.HasPrefix(spec.Pattern, "/accounts") {
			spec.Scope = ScopePlatform
		}
	}
	if (spec.Scope == ScopeEnvironment || spec.Scope == ScopeApplication || spec.Scope == ScopeResource) && spec.EnvParam == "" {
		if strings.Contains(spec.Pattern, "{env}") {
			spec.EnvParam = "env"
		} else {
			spec.EnvParam = "project"
		}
	}
	return spec
}
