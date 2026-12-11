package app

import (
	"context"
	"database/sql"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"hiops/internal/approval"
	auditpkg "hiops/internal/audit"
	"hiops/internal/cmdb"
	"hiops/internal/configcenter"
	"hiops/internal/delivery"
	"hiops/internal/deploy"
	"hiops/internal/environment"
	"hiops/internal/gateway"
	"hiops/internal/httpx"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/parameter"
	"hiops/internal/delivery/specification"
	"hiops/internal/deploy/contract"
	"hiops/internal/iam/perm"
	"hiops/internal/software"
)

const defaultInstalledEnvironment = "main"

func (s *Server) legacyProject() string {
	if s.options.LegacyProject != "" {
		return s.options.LegacyProject
	}
	return defaultInstalledEnvironment
}
func (s *Server) legacyAppID() string {
	if s.options.LegacyAppID != "" {
		return s.options.LegacyAppID
	}
	return s.legacyProject()
}

// The published database namespaces have no project column. The instance binds
// them to one authorized project; browser-supplied identity headers are replaced.
func (s *Server) legacyAccess(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		project := s.legacyProject()
		r.SetPathValue("project", project)
		a, ok := s.project(w, r, "viewer")
		if !ok {
			return
		}
		if r.URL.Path == software.SoftwareRankPath && a.Role != "admin" {
			fail(w, 403, "当前角色无此操作权限")
			return
		}
		if strings.HasPrefix(r.URL.Path, catalog.RolePath) && r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions && a.Role != "admin" {
			fail(w, 403, "当前角色无此操作权限")
			return
		}
		if r.URL.Path == parameter.GlobalParameterPath && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			reveal, _ := strconv.ParseBool(r.URL.Query().Get("decrypt"))
			if reveal && a.Role != "admin" {
				fail(w, 403, "查看加密参数需要环境管理员权限")
				return
			}
		}
		if strings.HasPrefix(r.URL.Path, httpx.LegacyPrefix+"/foundation/api/obsconfig/") && r.URL.Path != httpx.LegacyPrefix+"/foundation/api/obsconfig/query" && a.Role != "admin" {
			fail(w, 403, "需要环境管理员权限")
			return
		}
		if cmdb.RequiresAdmin(r) && a.Role != "admin" {
			fail(w, 403, "当前角色无此操作权限")
			return
		}
		if ranks[a.Role] < ranks["operator"] && !legacyRead(r) {
			if isCMDBResourceWrite(r) {
				allowed, err := s.platformServer().iamService().HasResourceScopePermission(r.Context(), a.ID, project, perm.PermCMDBAssetWrite)
				if err != nil {
					internalError(w, err)
					return
				}
				if !allowed {
					fail(w, 403, "当前角色无此操作权限")
					return
				}
			} else {
				fail(w, 403, "当前角色无此操作权限")
				return
			}
		}
		if strings.HasPrefix(r.URL.Path, parameter.CertPrefix) && a.Role != "admin" && (r.Method != "GET" && r.Method != "HEAD" || strings.HasSuffix(r.URL.Path, "/export/all")) {
			fail(w, 403, "管理证书或导出内容需要环境管理员权限")
			return
		}
		r.Header.Del("X-HiOPS-Role")
		r.Header.Del("X-HiOPS-Subject-Type")
		r.Header.Del("X-HiOPS-SA-Name")
		r.Header.Set("X-HiOPS-Role", a.Role)
		if strings.HasPrefix(a.Username, "sa:") {
			r.Header.Set("X-HiOPS-Subject-Type", perm.SubjectServiceAccount)
			r.Header.Set("X-HiOPS-SA-Name", strings.TrimPrefix(a.Username, "sa:"))
		} else {
			r.Header.Set("X-HiOPS-Subject-Type", perm.SubjectUser)
		}
		r.Header.Del("X-USER-APPID")
		r.Header.Del("X-USER-APPNAME")
		r.Header.Set("appid", s.legacyAppID())
		r.Header.Set("ops-appid", s.legacyAppID())
		r.Header.Set("userid", a.ID)
		next.ServeHTTP(w, r)
	})
}
func legacyRead(r *http.Request) bool {
	if r.Method == http.MethodPost && cmdb.IsRead(r) {
		return true
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	if strings.HasPrefix(r.URL.Path, configcenter.Prefix+"/") {
		return configcenter.IsRead(r)
	}
	if deploy.IsRead(r) || artifact.IsRuleQuery(r) {
		return true
	}
	if r.Method != http.MethodPost {
		return false
	}
	switch strings.TrimSuffix(r.URL.Path, "/") {
	case engineeringTemplatePrefix + "/select/" + httpx.LegacyStoreType:
		return true
	case httpx.LegacyPrefix + "/model/api/deploy/service/param/select/" + httpx.LegacyStoreType, httpx.LegacyPrefix + "/model/api/project/manage/getjson", httpx.LegacyPrefix + "/foundation/api/project/package-version", httpx.LegacyPrefix + "/foundation/api/project/package-json", httpx.LegacyPrefix + "/foundation/api/project/items-query", software.TransferPrefix + "downLoadFile", httpx.LegacyPrefix + "/foundation/api/obsconfig/query", artifact.ProjectParamsPath, specification.SpecificationPrefix + "/view", artifact.ProjectVersionsPath, cmdb.Prefix + "/host/list", gateway.RouterPrefix + "/list", gateway.Prefix + "/listData", gateway.Prefix + "/queryOne", gateway.Prefix + "/queryData", gateway.Prefix + "/queryMonitor":
		return true
	}
	return false
}
func (s *Server) newLegacyRoutes() *http.ServeMux {
	mux := http.NewServeMux()
	s.registerLegacyRoutes(mux)
	s.registerOriginalPortal(mux)
	return mux
}

func (s *Server) registerLegacyRoutes(mux *http.ServeMux) {
	s.registerOriginalAgentAPI(mux)
	s.registerEngineeringTemplates(mux)
	s.registerBasicJobs(mux)
	s.registerEngineeringRuns(mux)
	mux.HandleFunc("GET /healthy", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, struct {
			Code    string            `json:"code"`
			Data    map[string]string `json:"data"`
			Message string            `json:"message"`
		}{Code: "200", Data: map[string]string{"pid": strconv.Itoa(os.Getpid())}, Message: "SUCCESS"})
	})
	modelAudit := func(r *http.Request, operation, target string) {
		s.recordLegacyAudit(r, "legacy.appmodel."+operation, target)
	}
	modelSources := contract.StorageSources{
		StackStatus: s.stackStatusBackend(), StackCommandExec: s.stackCommandBackend(), StackCheckRunner: s.runStackOpsChecks,
		AuthorizeStackConfigText: s.canReadStackConfigText,
		IACAgent:                 s.iacAgentBackend(),
		ConfigWorkKey:            s.options.ConfigCenter.WorkKey,
		Objects:                  s.options.Delivery.Storage, CredentialKey: s.options.Delivery.CredentialKey,
		KittingKitRoot: s.options.Delivery.VersionSourceDir, KittingBucket: s.options.Delivery.VersionSourceBucket,
		IACInstallMinion:    s.iacInstallMinionBackend(),
		CheckManagedTargets: s.checkLegacyAppDeployTargets,
		AuthorizeWork:       s.legacyAppDeployActorAllowed, AuthorizeRuntimeWrite: s.authorizeRuntimeGlobalWrite,
		ParameterEnvironment: s.legacyProject(), ParameterApp: s.legacyAppID(), AuthorizeParameterDefaults: s.authorizeParameterDefaults,
		AuthorizeDeploymentDictionary:       s.authorizeDeploymentDictionary,
		AuthorizeProtectedParameterDefaults: s.authorizeProtectedParameterDefaults, AuthorizeStackDeploy: s.authorizeDeploymentAction,
		AuthorizeLibraryModel: s.authorizeLibraryModel, AuthorizeLibraryRead: s.authorizeLibraryObjectRead,
		AuthorizeProtectedTarget: func(ctx context.Context, _ *sql.Tx, declaredTarget, changePlanID string, hosts []string, allowEmptyHosts, hasDynamicHosts bool) (string, string, error) {
			return approval.EnforceProtectedTargetHosts(ctx, s.platformServer().DB, s.legacyProject(), declaredTarget, changePlanID, hosts, allowEmptyHosts, hasDynamicHosts)
		},
	}
	deploy.RegisterWithStorageSources(mux, s.DB, s.legacyAccess, modelAudit, s.options.AppDeploy, modelSources)
	software.SetAuditRecorder(func(ctx context.Context, db software.AuditExec, project, actor, action, resourceType, resourceID, legacyRef string, detail map[string]any) error {
		return auditpkg.RecordEnv(ctx, db, auditpkg.Event{
			ProjectID:    project,
			ActorID:      actor,
			Action:       action,
			ResourceType: resourceType,
			ResourceID:   resourceID,
			Outcome:      "success",
			Detail:       detail,
			LegacyRef:    legacyRef,
		})
	})
	software.RegisterTransfer(mux, s.DB, s.legacyAccess, s.authorizeLibraryTransfer)
	cmdbOptions := s.options.CMDB
	cmdbOptions.AuthorizeResource = func(ctx context.Context, r *http.Request, resourceID, _ string) (bool, error) {
		return s.platformServer().iamService().AuthorizeResourceScope(ctx, r, s.legacyProject(), resourceID, perm.PermCMDBAssetWrite)
	}
	cmdbOptions.TransferTarget = s.cmdbTransferTarget
	cmdbOptions.SaltScanner = s.scanCMDBSaltHosts
	cmdbOptions.EnrollAgent = s.issueLegacyNodeEnrollment
	cmdbOptions.ProvisionAgent = func(r *http.Request, hostname, address string) (string, bool, error) {
		return s.queueAgentProvisionByHost(r, "install", "", hostname, address)
	}

	cmdbOptions.Audit = func(r *http.Request, status int, _ string) {
		s.recordLegacyAudit(r, "legacy.cmdb."+r.Method, r.URL.Path+" "+strconv.Itoa(status))
	}
	cmdb.Register(mux, s.DB, s.legacyAccess, cmdbOptions)
	software.Register(mux, s.DB, s.legacyAccess, s.options.Software)
	deliveryOpts := s.registryDeliveryOptions()
	deliveryOpts.ProjectID = s.legacyProject()
	deliveryOpts.ParameterImport = s.parameterImportScope()
	deliveryOpts.OpenLibraryRead = s.openLegacyLibraryRead
	deliveryOpts.AuthorizeKittingPublish = func(r *http.Request, tx *sql.Tx) (bool, error) {
		return s.authorizeLegacyRoutes(r, tx, true, []businessRoute{{Method: r.Method, Path: r.URL.Path}})
	}
	delivery.Register(mux, s.DB, s.legacyAccess, deliveryOpts)
	opts := s.options.ConfigCenter
	opts.ProjectID = s.legacyProject()
	opts.Audit = func(r *http.Request, operation, code string) {
		s.recordLegacyAudit(r, "legacy.config."+operation, code)
	}
	configcenter.Register(mux, s.DB, s.legacyAccess, opts)
	root := s.platformServer()
	envID := s.legacyProject()
	gateway.RegisterDispatchWithTLS(mux, s.DB, s.upstreams, s.legacyAccess, root.options.GatewayUpstreamTLS, func(ctx context.Context) map[string]*url.URL {
		return environment.ResolveUpstreamDefaults(ctx, root.DB, envID)
	})
	gateway.Register(mux, s.DB, s.legacyAccess, gateway.Options{AuditManage: func(r *http.Request, operation string, status int) {
		s.recordLegacyAudit(r, "legacy.runtime."+operation, strconv.Itoa(status))
	}, AuditExport: func(r *http.Request, n int) { s.recordLegacyAudit(r, "legacy.runtime.export", strconv.Itoa(n)) }})
}
func isCMDBResourceWrite(r *http.Request) bool {
	if r.Method != http.MethodPost && r.Method != http.MethodPut && r.Method != http.MethodDelete {
		return false
	}
	p := strings.TrimSuffix(r.URL.Path, "/")
	return p == cmdb.Prefix+"/modelinstance" || strings.HasPrefix(p, cmdb.Prefix+"/dynamicmenu/")
}

func (s *Server) recordLegacyAudit(r *http.Request, operation, target string) {
	if err := auditpkg.RecordEnvSimple(r.Context(), s.DB, s.legacyProject(), r.Header.Get("userid"), operation, target); err != nil {
		log.Printf("hiops audit: %v", err)
	}
}
