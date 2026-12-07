package platform

import (
	"context"
	"database/sql"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/lib/pq"
	"liveops/internal/legacyappmodel"
	"liveops/internal/legacysystem"
)

var sourceCode = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
var policyURI = regexp.MustCompile(`^/?[a-zA-Z0-9_*/.%&?=-]+$`)
var policyVerbs = map[string]bool{"GET": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "OPTIONS": true}

var nativeLibraryRule = regexp.MustCompile(`^/liveops/api/v1/system/environments/[a-zA-Z0-9._*-]+/delivery-files(?:/content)?$`)
var nativeCSBRetryRule = regexp.MustCompile(`^/liveops/api/v1/resource-orders/csb/(?:\*|[a-f0-9]{64})/report/retry$`)

func validPolicyURI(uri string) bool {
	return len(uri) >= 3 && len(uri) <= 256 && policyURI.MatchString(uri) && !strings.Contains(uri, "..") && !strings.Contains(uri, "//") &&
		(!strings.HasPrefix(uri, "/liveops/api/") || nativeLibraryRule.MatchString(uri) || uri == legacyappmodel.CSBOrderPath || nativeCSBRetryRule.MatchString(uri))
}
func canonicalBusinessPath(uri string) string {
	if tail, ok := strings.CutPrefix(uri, "/liveops/agent-platform/api/"); ok {
		return "/liveops/foundation/api/" + tail
	}
	return uri
}

// A rule can only narrow the authenticated membership's normal capabilities.
// Both an encoded literal and the release's wildcard match the decoded path.
// Use a dedicated SQL escape character; literal % and _ must never turn into wildcards.
type businessRoute struct{ method, path string }

const stackConfigSourceRead = legacysystem.ConfigPrefix + "queryAppConfig"

func readsStackConfigSource(route businessRoute) bool {
	return (route.method == http.MethodGet || route.method == http.MethodHead) && route.path == stackConfigSourceRead
}

type businessPolicyQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func evaluateBusinessPolicy(ctx context.Context, db businessPolicyQuery, env, role, user string, routes []businessRoute, requireAllAliases bool) (bool, error) {
	// Configuration files can contain credentials. Apply their explicit
	// content-read policy to environment administrators too. The no-rule
	// default stays in the shared policy query below.
	if role == "admin" {
		if !slices.ContainsFunc(routes, readsStackConfigSource) {
			return true, nil
		}
		routes = []businessRoute{{http.MethodGet, stackConfigSourceRead}}
	}
	methods, paths := make([]string, 0, len(routes)), make([]string, 0, len(routes))
	for _, route := range routes {
		method := route.method
		if method == http.MethodHead {
			method = http.MethodGet
		}
		methods = append(methods, method)
		paths = append(paths, route.path)
	}
	var permitted bool
	err := db.QueryRowContext(ctx, `WITH matched AS (
 SELECT request.n,EXISTS(SELECT 1 FROM liveops_effective_permissions e WHERE (e.env,e.user_id,e.perm_id)=(a.env,$2,a.perm_id)) allowed
 FROM unnest($3::text[],$4::text[]) WITH ORDINALITY AS request(method,path,n)
 JOIN liveops_access_rules a ON a.env=$1 AND a.method=request.method
 AND request.path LIKE '%' || replace(replace(replace(uri,'_','!_'),'%','!%'),'*','%') ESCAPE '!')
 SELECT (NOT EXISTS(SELECT 1 FROM liveops_environment_bindings WHERE env=$1) OR EXISTS(SELECT 1 FROM liveops_environment_bindings WHERE env=$1 AND enabled))
 AND COALESCE(CASE WHEN $5 THEN (SELECT bool_and(allowed) FROM (SELECT bool_or(allowed) allowed FROM matched GROUP BY n) aliases)
 ELSE (SELECT bool_or(allowed) FROM matched) END,true)`,
		env, user, pq.Array(methods), pq.Array(paths), requireAllAliases).Scan(&permitted)
	return permitted, err
}

func checkBusinessPolicy(w http.ResponseWriter, ctx context.Context, db businessPolicyQuery, env, role, user string, routes []businessRoute, requireAllAliases bool) bool {
	permitted, err := evaluateBusinessPolicy(ctx, db, env, role, user, routes, requireAllAliases)
	if err != nil {
		internalError(w, err)
		return false
	}
	if !permitted {
		fail(w, 403, "当前环境尚未授予此业务接口权限")
	}
	return permitted
}

func (s *Server) enforceBusinessPolicy(w http.ResponseWriter, r *http.Request, env environmentView, user string) bool {
	raw := r.URL.Path
	if raw == legacyappmodel.CSBOrderPath && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		return checkBusinessPolicy(w, r.Context(), s.DB, env.ID, env.Role, user, []businessRoute{
			{http.MethodGet, raw}, {http.MethodPost, legacyappmodel.ResourceStackPrefix + "/queryService"},
		}, true)
	}
	path := canonicalBusinessPath(raw)
	routes := []businessRoute{{r.Method, raw}, {r.Method, path}}
	if tail, ok := strings.CutPrefix(path, "/liveops/foundation/api/"); ok {
		routes = append(routes, businessRoute{r.Method, "/liveops/agent-platform/api/" + tail})
	}
	return checkBusinessPolicy(w, r.Context(), s.DB, env.ID, env.Role, user, routes, false)
}
func (s *Server) effectiveMenuPermissions(r *http.Request, user string) ([]string, error) {
	var codes []string
	err := s.DB.QueryRowContext(r.Context(), "SELECT COALESCE(array_agg(code ORDER BY code),'{}') FROM liveops_effective_permissions WHERE env=$1 AND user_id=$2", s.legacyProject(), user).Scan(pq.Array(&codes))
	return codes, err
}
