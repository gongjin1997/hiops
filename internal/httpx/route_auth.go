package httpx

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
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

// RouteSpec declares the authorization metadata for a single /api/v1 route (方案 7.3).
type RouteSpec struct {
	Method             string
	Pattern            string    // Canonical suffix under /api/v1 (e.g. "/environments/{project}/releases")
	Permission         string    // Required permission code (e.g. "release.release:read")
	AnyOf              []string  // Optional OR-list of permission codes (any single match permits)
	PlatformPermission string    // Optional platform-level permission that also authorizes this route (e.g. system.environment:write)
	Scope              ScopeKind // public, authenticated, platform, environment, application, resource
	EnvParam           string    // Path value name for environment ID (defaults to "project" for env/app/resource scopes)
	ScopeParam         string    // Path value name for application slug or resource ID
	DenyStatus         int       // Optional HTTP status when denied (defaults to 403)
	LegacyActiveEnv    bool      // True for legacy routes whose environment scope comes from the active session scope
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

// RouteRegistry records every declared /api/v1 route and applies unified authorization middleware.
type RouteRegistry struct {
	mu           sync.Mutex
	legacyPrefix string
	authorizer   RouteAuthorizer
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

// Register validates and mounts a declared /api/v1 route on m.
// If reg is nil (e.g., standalone package route tests), it registers directly without auth wrapping.
func RegisterAPI(m *http.ServeMux, reg *RouteRegistry, legacyPrefix string, spec RouteSpec, h http.HandlerFunc) {
	spec = normalizeRouteSpec(spec)
	if reg != nil {
		if spec.Scope != ScopePublic && spec.Scope != ScopeAuthenticated &&
			spec.Permission == "" && len(spec.AnyOf) == 0 && spec.PlatformPermission == "" {
			panic(fmt.Sprintf("api route %s %s missing declared permission", spec.Method, spec.Pattern))
		}
		reg.mu.Lock()
		reg.specs = append(reg.specs, spec)
		reg.mu.Unlock()
		if reg.authorizer != nil {
			h = reg.authorizer(spec, h)
		}
		if legacyPrefix == "" {
			legacyPrefix = reg.legacyPrefix
		}
	}
	HandleAPI(m, legacyPrefix, spec.Method, spec.Pattern, h)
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
	HandleAPI(m, legacyPrefix, alias.Method, alias.Pattern, wrapped)
}

// RegisterLegacy mounts a legacy route directly on spec.Pattern with unified IAM authorization
// and records its declared RouteSpec for permission matrix verification.
func RegisterLegacy(m *http.ServeMux, reg *RouteRegistry, spec RouteSpec, h http.HandlerFunc) {
	spec.Method = strings.ToUpper(strings.TrimSpace(spec.Method))
	if reg != nil {
		if spec.Scope != ScopePublic && spec.Scope != ScopeAuthenticated &&
			spec.Permission == "" && len(spec.AnyOf) == 0 && spec.PlatformPermission == "" {
			panic(fmt.Sprintf("legacy route %s %s missing declared permission", spec.Method, spec.Pattern))
		}
		reg.mu.Lock()
		reg.legacySpecs = append(reg.legacySpecs, spec)
		reg.mu.Unlock()
		if reg.authorizer != nil {
			h = reg.authorizer(spec, h)
		}
	}
	m.HandleFunc(spec.Method+" "+spec.Pattern, h)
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
