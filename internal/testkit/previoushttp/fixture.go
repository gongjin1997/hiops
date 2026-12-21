// Package previoushttp exercises historical data producers in isolated tests.
// The server never imports this package. A historical request must first be
// rejected by the actual handler; only then can the fixture build old data.
package previoushttp

import (
	"context"
	"crypto/tls"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/lib/pq"
	"hiops/internal/audit"
	"hiops/internal/cmdb"
	"hiops/internal/configcenter"
	"hiops/internal/delivery/engineering"
	"hiops/internal/deploy/stackops"
	"hiops/internal/environment"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/node"
	"hiops/internal/ops"
	"hiops/internal/software"
	"hiops/internal/upgrade"
)

type Services interface {
	LegacyProject() string
	LegacyAppID() string
	IAMService() *iam.Service
	EnvironmentService() *environment.Service
	EngineeringService() *engineering.Service
	NodeService() *node.Service
	OpsService() *ops.Service
	StackOpsService() *stackops.Service
	UpgradeService() *upgrade.Service
}

type Options struct {
	ConfigCenter       configcenter.Options
	CMDB               cmdb.Options
	Software           software.Options
	SM4WorkKey         []byte
	EncryptUseSM4      bool
	Upstreams          map[string]*url.URL
	GatewayUpstreamTLS *tls.Config
}

type scope struct {
	Services
	DB      *sql.DB
	options Options
	root    *scope

	mux  *http.ServeMux
	open func(context.Context, string) (*scope, error)
}

func (s *scope) authorizeWork(ctx context.Context, actor string) (bool, error) {
	var matched bool
	err := s.root.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM iam_users u
 LEFT JOIN iam_memberships m ON m.project_id=$1 AND m.user_id=u.id
 WHERE u.id=$2 AND u.account_status='active' AND (u.is_admin OR m.level IN ('operate','manage')))`, s.LegacyProject(), actor).Scan(&matched)
	return matched, err
}
func (s *scope) checkManagedTargets(r *http.Request, hosts []string) (bool, error) {
	project, actor := r.PathValue("project"), r.Header.Get("userid")
	if project == "" || actor == "" || r.Header.Get("X-HiOPS-Role") != "admin" || len(hosts) == 0 {
		return false, nil
	}
	var valid bool
	err := s.root.DB.QueryRowContext(r.Context(), `SELECT count(*)=$4 AND count(DISTINCT n.name)=$4
 FROM node_agents n JOIN iam_users u ON u.id=$2 AND u.account_status='active'
 LEFT JOIN iam_memberships m ON m.project_id=n.project_id AND m.user_id=u.id
 WHERE n.project_id=$1 AND n.name=ANY($3) AND n.disabled_at IS NULL AND n.token_hash<>''
 AND (u.is_admin OR m.role='admin')`, project, actor, pq.Array(hosts), len(hosts)).Scan(&valid)
	return valid, err
}

func Handler[S interface {
	Services
	Handler(http.Handler) http.Handler
	OpenEnvironment(context.Context, string) (S, error)
}](t testing.TB, s S, site http.Handler, config func(S) Options) http.Handler {
	t.Helper()
	current := s.Handler(site)
	root := &scope{Services: s, DB: s.EnvironmentService().DB, options: config(s)}
	root.root = root

	root.mux = root.newLegacyRoutes()
	var lock sync.Mutex
	scopes := map[string]*scope{}
	root.open = func(ctx context.Context, id string) (*scope, error) {
		server, err := s.OpenEnvironment(ctx, id)
		if err != nil {
			return nil, err
		}
		lock.Lock()
		defer lock.Unlock()
		if hit := scopes[id]; hit != nil && hit.DB == server.EnvironmentService().DB {
			return hit, nil
		}
		scoped := &scope{Services: server, DB: server.EnvironmentService().DB, root: root, options: config(server)}
		scoped.mux = scoped.newLegacyRoutes()
		scopes[id] = scoped
		return scoped, nil
	}
	history := audit.RequestContextMiddleware(s.IAMService().EnforceCSRF(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		root.serveLegacyEnvironment(w, r, root.mux)
	})))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p != "/healthy" && !strings.HasPrefix(p, httpx.LegacyPrefix+"/") {
			current.ServeHTTP(w, r)
			return
		}
		probe := httptest.NewRecorder()
		current.ServeHTTP(probe, r.Clone(r.Context()))
		if probe.Code != http.StatusNotFound {
			t.Errorf("retired public endpoint %s %s returned %d", r.Method, p, probe.Code)
			return
		}
		if _, pattern := root.mux.Handler(r); pattern != "" {
			history.ServeHTTP(w, r)
			return
		}
		if environment.IsLegacyDocumentPath(p) && site != nil && !root.gateOriginalDocument(w, r) {
			return
		}
		for k, values := range probe.Header() {
			w.Header()[k] = values
		}
		w.WriteHeader(probe.Code)
		_, _ = w.Write(probe.Body.Bytes())
	})
}
