package app

import (
	"context"
	"errors"
	auditpkg "hiops/internal/audit"
	"hiops/internal/cmdb/definition"
	"hiops/internal/cmdb/host"
	"hiops/internal/cmdb/masterdata"
	"hiops/internal/cmdb/region"
	"hiops/internal/cmdb/topology"
	"hiops/internal/configcenter"
	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/parameter"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/deploy/apicall"
	"hiops/internal/envapi"
	"hiops/internal/environment"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/node/inspect"
	"hiops/internal/openapi"
	"hiops/internal/ops"
	"hiops/internal/ops/executions"
	"hiops/internal/ops/jobsapi"
	"hiops/internal/schema"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// OpenAPIDocument builds the OpenAPI 3.1.0 specification for all registered /api/v1 routes.
func (s *Server) OpenAPIDocument() openapi.Document {
	return openapi.Build(s.Routes.Specs())
}

// CollectOpenAPIDocument constructs an offline route table with no DB dependency so build-time
// generators (tools/genapitypes) can emit TypeScript types deterministically.
func CollectOpenAPIDocument() openapi.Document {
	doc, _ := CollectOpenAPIWithSpecs()
	return doc
}

// CollectOpenAPIWithSpecs assembles the OpenAPI document together with registered /api/v1 RouteSpecs without a DB.
func CollectOpenAPIWithSpecs() (openapi.Document, []httpx.RouteSpec) {
	srv, err := assemble(nil, Options{})
	if err != nil {
		panic(err)
	}
	_ = srv.Handler(nil)
	return srv.OpenAPIDocument(), srv.Routes.Specs()
}

type siteHandlerKey struct{}

// Handler shares the server's API registrations and stateful services. The
// optional site belongs to this handler, not to the first caller.
func (s *Server) Handler(site http.Handler) http.Handler {
	s.handlerOnce.Do(func() { s.handler = s.buildHandler() })
	if site == nil {
		return s.handler
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), siteHandlerKey{}, site)))
	})
}

func (s *Server) buildHandler() http.Handler {
	m := http.NewServeMux()
	iamSvc := s.IAM
	s.Routes.SetIdempotency(s.DB, httpx.DefaultIdempotencyTTL, func(r *http.Request) string {
		if actor, err := iamSvc.SessionActor(r); err == nil && actor.ID != "" {
			return actor.ID
		}
		return httpx.ClientIPKey(r)
	})
	iamSvc.SiteBootstrap = func(ctx context.Context, version string, isAdmin bool) any {
		return environment.BuildBootstrapSiteInfo(ctx, s.DB, version, isAdmin)
	}
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { httpx.WriteJSON(w, 200, map[string]bool{"ok": true}) })
	m.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if s.DB.PingContext(ctx) != nil {
			httpx.Fail(w, 503, "数据库暂不可用")
			return
		}
		switch err := schema.Check(ctx, s.DB); {
		case errors.Is(err, schema.ErrEmpty), errors.Is(err, schema.ErrMismatch):
			httpx.Fail(w, 503, "数据库结构和程序不一致")
			return
		case err != nil:
			httpx.Fail(w, 503, "数据库暂不可用")
			return
		}
		httpx.WriteJSON(w, 200, map[string]bool{"ok": true})
	})
	iamSvc.RegisterIdentity(m)
	iamSvc.RegisterRBAC(m)
	iamSvc.RegisterAuthSecurity(m)
	iamSvc.RegisterTokens(m)
	iamSvc.RegisterNativeAccounts(m)
	envSvc := s.EnvironmentService()
	envSvc.RegisterSystemEnvironments(m)
	auditSearch := auditpkg.SearchService{DB: s.DB, PlatformAuth: iamSvc.Actor, ProjectAuth: iamSvc.Project}
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Summary: "检索平台审计日志", Method: "GET", Pattern: "/system/audit-logs", Permission: perm.PermSystemOpLogRead, Scope: httpx.ScopePlatform}, auditSearch.ListPlatformAuditLogs)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Summary: "检索环境审计日志", Method: "GET", Pattern: "/environments/{environment}/audit-logs", Permission: perm.PermAuditLogRead, Scope: httpx.ScopeEnvironment}, auditSearch.ListEnvAuditLogs)
	dictSvc := configcenter.UnifiedDictionaryService{DB: s.DB, OpenEnvDB: s.Envs.Open, ProjectAuth: iamSvc.Project}
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: "/environments/{environment}/dictionaries", Response: struct {
		Items []configcenter.UnifiedDictionaryItem `json:"items"`
		Total int                                  `json:"total"`
		Page  int                                  `json:"page"`
	}{}, Permission: perm.PermConfigItemRead, Scope: httpx.ScopeEnvironment}, dictSvc.List)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: "/environments/{environment}/dictionaries/export", Permission: perm.PermConfigItemRead, Scope: httpx.ScopeEnvironment}, dictSvc.Export)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Summary: "导入字典工作簿", Request: configcenter.DictionaryWorkbookUpload{}, RequestMediaType: "multipart/form-data", Method: "POST", Pattern: "/environments/{environment}/dictionaries/import", Response: struct {
		Namespace string           `json:"namespace"`
		Imported  int              `json:"imported"`
		Items     []map[string]any `json:"items"`
	}{}, Permission: perm.PermConfigDictionaryWrite, Scope: httpx.ScopeEnvironment}, dictSvc.Import)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Summary: "新建数据字典项", Request: configcenter.ConfigDictionaryCreateRequest{}, Method: "POST", Pattern: "/environments/{environment}/dictionaries", Response: configcenter.UnifiedDictionaryItem{}, Permission: perm.PermConfigDictionaryWrite, Scope: httpx.ScopeEnvironment}, dictSvc.Create)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Summary: "更新数据字典项", Request: configcenter.ConfigDictionaryUpdateRequest{}, Method: "PUT", Pattern: "/environments/{environment}/dictionaries/{id}", Response: configcenter.UnifiedDictionaryItem{}, Permission: perm.PermConfigDictionaryWrite, Scope: httpx.ScopeEnvironment}, dictSvc.Update)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "DELETE", Pattern: "/environments/{environment}/dictionaries/{id}", Response: struct {
		Deleted bool   `json:"deleted"`
		Id      string `json:"id"`
	}{}, Permission: perm.PermConfigDictionaryWrite, Scope: httpx.ScopeEnvironment}, dictSvc.Delete)
	relSvc := s.ReleaseService()
	relSvc.RegisterCatalog(m)
	nodeSvc := s.NodeService()
	nodeSvc.RegisterNodeEnrollment(m)
	relSvc.RegisterRoutes(m)
	s.OpsService().RegisterBasicAgent(m)
	nodeSvc.RegisterNodeLifecycle(m)
	nodeSvc.RegisterPeerProbeAPI(m)
	nodeSvc.RegisterNodeProvision(m)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Summary: "续读指定发布的事件流", Method: "GET", Pattern: "/environments/{environment}/releases/{release}/events", Permission: perm.PermReleaseRead, Scope: httpx.ScopeEnvironment}, relSvc.ReleaseEvents)
	envSvc.RegisterEnvironment(m)
	flowSvc := s.FlowService()
	flowSvc.RegisterFlows(m)
	flowSvc.RegisterSchedules(m)
	observeSvc := s.ObserveService()
	observeSvc.RegisterRoutes(m)
	s.NotificationService().RegisterRoutes(m, s.Routes)
	s.registerSchedulerRoutes(m)
	s.UpgradeService().RegisterV1Routes(m, s.Routes)
	assets := envapi.API{Routes: s.Routes, ProjectAuth: iamSvc.Project, OpenEnvDB: s.Envs.Open, Tag: "cmdb"}
	host.API{API: assets}.Register(m)
	topology.API{API: assets}.Register(m)
	region.API{API: assets}.Register(m)
	definition.API{API: assets}.Register(m)
	masterdata.API{API: assets}.Register(m)
	configs := assets
	configs.Tag = "config"
	configcenter.API{API: configs, CredentialKey: s.options.Delivery.CredentialKey}.Register(m)
	nodes := assets
	nodes.Tag = "node"
	inspect.API{API: nodes, CheckFiles: ops.CheckNodeFiles}.Register(m)
	s.StackOpsService().RegisterRoutes(m)
	s.Execution.RegisterRoutes(m)
	s.Versions.RegisterRoutes(m)
	s.Sites.RegisterRoutes(m)
	parameter.API{
		DB:            s.DB,
		CredentialKey: s.options.Delivery.CredentialKey,
		Routes:        s.Routes,
		OpenEnvDB:     s.Envs.Open,
		ProjectAuth:   iamSvc.Project,
	}.RegisterRoutes(m)
	k8s.API{
		DB:            s.DB,
		CredentialKey: s.options.Delivery.CredentialKey,
		SiteService:   s.Sites,
		Routes:        s.Routes,
		ProjectAuth:   iamSvc.Project,
	}.RegisterRoutes(m)
	s.Workflows.RegisterRoutes(m)
	deployapi.NewService(deployapi.Options{
		DB:               s.DB,
		OpenEnvDB:        s.Envs.Open,
		CredentialKey:    s.options.Delivery.CredentialKey,
		KitRoot:          s.options.Delivery.VersionSourceDir,
		ExecutionService: s.Execution,
		Routes:           s.Routes,
		ProjectAuth:      iamSvc.Project,
	}).RegisterRoutes(m)
	jobsapi.NewService(jobsapi.Options{
		DB:               s.DB,
		OpenEnvDB:        s.Envs.Open,
		CredentialKey:    s.options.Delivery.CredentialKey,
		ExecutionService: s.Execution,
		Routes:           s.Routes,
		ProjectAuth:      iamSvc.Project,
	}).RegisterRoutes(m)
	executions.Service{
		Trends:        observeSvc.Trends,
		DB:            s.DB,
		Routes:        s.Routes,
		ProjectAuth:   iamSvc.Project,
		ReadJobDetail: ops.ReadJobDetailTx,
		KernelEvents:  s.Execution.ServeEventsSSE,
	}.RegisterRoutes(m)
	ops.ScriptRegistryAPI{Ops: s.OpsService(), Routes: s.Routes, ProjectAuth: iamSvc.Project}.RegisterRoutes(m)
	deploys := assets
	deploys.Tag = "deploy"
	apicall.API{API: deploys, CredentialKey: s.options.Delivery.CredentialKey}.Register(m)
	s.GatewayService().RegisterNativeRoutes(m)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:  "GET",
		Pattern: "/openapi.json", Response: openapi.Document{},
		Scope:       httpx.ScopeAuthenticated,
		Tag:         "system",
		OperationID: "getOpenAPISpec",
		Summary:     "获取平台 /api/v1 OpenAPI 3.1 规范",
	}, func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteJSON(w, http.StatusOK, s.OpenAPIDocument())
	})
	if err := s.Routes.Validate(perm.ValidPermission); err != nil {
		panic("hiops route registry validation failed: " + err.Error())
	}
	// Validate the registry built for this handler before accepting requests.
	specs := s.Routes.Specs()
	if problems := openapi.ValidateAPIContracts(specs, openapi.Build(specs)); len(problems) > 0 {
		panic("接口声明校验失败：" + strings.Join(problems, "\n"))
	}
	notFoundAPI := func(w http.ResponseWriter, r *http.Request) { httpx.Fail(w, 404, "接口不存在") }
	m.HandleFunc("/api/", notFoundAPI)
	m.HandleFunc("/agent/", notFoundAPI)
	m.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		site, _ := r.Context().Value(siteHandlerKey{}).(http.Handler)
		if site == nil {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			httpx.Fail(w, 405, "此资源只支持读取")
			return
		}
		site.ServeHTTP(w, r)
	}))
	handler := auditpkg.RequestContextMiddleware(iamSvc.EnforceCSRF(observeSvc.Instrument(m)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; object-src 'none'; base-uri 'self'; frame-ancestors 'none'; form-action 'self'")
		if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/agent/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		if r.Method != "GET" && r.Method != "HEAD" {
			origin := r.Header.Get("Origin")
			if origin != "" {
				u, err := url.Parse(origin)
				if err != nil || u.User != nil || u.Host != r.Host || (u.Scheme != "https" && u.Scheme != "http") ||
					((r.TLS != nil || s.options.SecureCookie) && u.Scheme != "https") {
					httpx.Fail(w, 403, "请求来源无效")
					return
				}
			}
		}
		handler.ServeHTTP(w, r)
	})
}
