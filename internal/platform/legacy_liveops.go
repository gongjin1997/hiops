package platform

import (
	"context"
	"database/sql"
	"liveops/internal/legacysystem"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"

	"liveops/internal/legacyagent"
	"liveops/internal/legacyappmodel"
	"liveops/internal/legacyappreport"
	"liveops/internal/legacycmdb"
	"liveops/internal/legacyconfig"
	"liveops/internal/legacyconfigcenter"
	"liveops/internal/legacydelivery"
	"liveops/internal/legacyruntime"
	"liveops/internal/legacysoftware"
	"liveops/internal/legacytransfer"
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
		if (r.URL.Path == legacysoftware.SoftwareRankPath || r.URL.Path == legacyagent.Prefix+"/queryByAdmin" || r.URL.Path == legacyagent.BrowserPrefix+"/queryByAdmin") && a.Role != "admin" {
			fail(w, 403, "当前角色无此操作权限")
			return
		}
		if strings.HasPrefix(r.URL.Path, legacycmdb.RolePath) && r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions && a.Role != "admin" {
			fail(w, 403, "当前角色无此操作权限")
			return
		}
		if r.URL.Path == legacydelivery.GlobalParameterPath && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			reveal, _ := strconv.ParseBool(r.URL.Query().Get("decrypt"))
			if reveal && a.Role != "admin" {
				fail(w, 403, "查看加密参数需要环境管理员权限")
				return
			}
		}
		if strings.HasPrefix(r.URL.Path, "/liveops/foundation/api/obsconfig/") && r.URL.Path != "/liveops/foundation/api/obsconfig/query" && a.Role != "admin" {
			fail(w, 403, "需要环境管理员权限")
			return
		}
		if (legacycmdb.RequiresAdmin(r) || legacyconfig.SensitiveEnvironmentFile(r)) && a.Role != "admin" {
			fail(w, 403, "当前角色无此操作权限")
			return
		}
		if ranks[a.Role] < ranks["operator"] && !legacyRead(r) {
			fail(w, 403, "当前角色无此操作权限")
			return
		}
		if strings.HasPrefix(r.URL.Path, legacydelivery.CertPrefix) && a.Role != "admin" && (r.Method != "GET" && r.Method != "HEAD" || strings.HasSuffix(r.URL.Path, "/export/all")) {
			fail(w, 403, "管理证书或导出内容需要环境管理员权限")
			return
		}
		r.Header.Set("LiveOps-Role", a.Role)
		r.Header.Del("X-USER-APPID")
		r.Header.Del("X-USER-APPNAME")
		r.Header.Set("appid", s.legacyAppID())
		r.Header.Set("ops-appid", s.legacyAppID())
		r.Header.Set("userid", a.ID)
		next.ServeHTTP(w, r)
	})
}
func legacyRead(r *http.Request) bool {
	if r.Method == http.MethodPost && legacycmdb.IsRead(r) {
		return true
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	if strings.HasPrefix(r.URL.Path, legacyconfigcenter.Prefix+"/") {
		return legacyconfigcenter.IsRead(r)
	}
	if strings.HasPrefix(r.URL.Path, legacysoftware.ApplicationPrefix+"/") {
		return true
	}
	if legacyappmodel.IsRead(r) || legacyagent.IsRead(r) || legacydelivery.IsRuleQuery(r) {
		return true
	}
	if r.Method != http.MethodPost {
		return false
	}
	switch strings.TrimSuffix(r.URL.Path, "/") {
	case engineeringTemplatePrefix + "/select/obs":
		return true
	case "/liveops/model/api/deploy/service/param/select/obs", "/liveops/model/api/project/manage/getjson", "/liveops/foundation/api/project/package-version", "/liveops/foundation/api/project/package-json", "/liveops/foundation/api/project/items-query", legacytransfer.Prefix + "downLoadFile", "/liveops/foundation/api/obsconfig/query", legacydelivery.ProjectParamsPath, legacydelivery.SpecificationPrefix + "/view", legacydelivery.ProjectVersionsPath, legacyappreport.DeployPath, legacyappreport.ResourcePath, legacyagent.Prefix + "/query", legacyagent.BrowserPrefix + "/query", legacyagent.Prefix + "/detail", legacyagent.BrowserPrefix + "/detail", legacycmdb.Prefix + "/host/list", legacyruntime.RouterPrefix + "/list", legacydelivery.CatalogPrefix + "/script/query", legacyruntime.Prefix + "/listData", legacyruntime.Prefix + "/queryOne", legacyruntime.Prefix + "/queryData", legacyruntime.Prefix + "/queryMonitor":
		return true
	}
	return false
}
func (s *Server) newLegacyRoutes() *http.ServeMux {
	mux := http.NewServeMux()
	s.registerLegacyLiveOps(mux)
	s.registerOriginalPortal(mux)
	return mux
}

func (s *Server) registerLegacyLiveOps(mux *http.ServeMux) {
	s.registerOriginalAgentAPI(mux)
	s.registerEngineeringTemplates(mux)
	s.registerBasicJobs(mux)
	s.registerIaCQueries(mux)
	s.registerEngineeringRuns(mux)
	mux.HandleFunc("GET /healthy", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, struct {
			Code    string            `json:"code"`
			Data    map[string]string `json:"data"`
			Message string            `json:"message"`
		}{Code: "200", Data: map[string]string{"pid": strconv.Itoa(os.Getpid())}, Message: "SUCCESS"})
	})
	legacyappreport.Register(mux, s.DB, s.legacyAccess)
	modelAudit := func(r *http.Request, operation, target string) {
		s.recordLegacyAudit(r, "legacy.appmodel."+operation, target)
	}
	modelSources := legacyappmodel.StorageSources{
		StackStatus: s.stackStatusBackend(), AuthorizeStackConfigText: s.canReadStackConfigText,
		BindIACScriptNodes: s.bindIACScriptNodes, IACAgent: s.iacAgentBackend(),
		ConfigWorkKey: s.options.ConfigCenter.WorkKey, BindPackageNodes: s.bindIACPackageNodes,
		Objects: s.options.Delivery.Storage, CredentialKey: s.options.Delivery.CredentialKey,
		KittingSFSRoot: s.options.Delivery.VersionSourceDir, KittingBucket: s.options.Delivery.VersionSourceBucket,
		IACInstallMinion:    s.iacInstallMinionBackend(),
		CheckManagedTargets: s.checkLegacyAppDeployTargets,
		IngressProject:      s.legacyProject(), IngressAppID: s.legacyAppID(),
		ResourceAgent: s.resourceAgentOperation(), AuthorizeWork: s.legacyAppDeployActorAllowed, AuthorizeRuntimeWrite: s.authorizeRuntimeGlobalWrite,
		ParameterEnvironment: s.legacyProject(), ParameterApp: s.legacyAppID(), AuthorizeParameterDefaults: s.authorizeParameterDefaults,
		AuthorizeDeploymentDictionary:       s.authorizeDeploymentDictionary,
		AuthorizeProtectedParameterDefaults: s.authorizeProtectedParameterDefaults, AuthorizeMasterReport: s.authorizeDeploymentMasterReport, AuthorizeCSBStack: s.authorizeDeploymentAction,
		AuthorizeHistoricalDNS:   s.authorizeHistoricalReceipt,
		AuthorizeHistoricalGauss: s.authorizeHistoricalReceipt,
		AuthorizeLibraryModel:    s.authorizeLibraryModel, AuthorizeLibraryRead: s.authorizeLibraryObjectRead,
	}
	legacyappmodel.RegisterWithStorageSources(mux, s.DB, s.legacyAccess, modelAudit, s.options.AppDeploy, modelSources)
	legacyagent.RegisterManagedRoles(mux, s.DB, s.legacyAccess, s.queueLegacyAgentProvision, s.platformServer().options.HeartbeatProviders[s.legacyProject()], s.queueLegacyRoleProvision, s.handleLegacyRoleLifecycle, lockReleaseProject, s.queueDirectoryAgentMaintenance)
	legacytransfer.Register(mux, s.DB, s.legacyAccess, s.authorizeLibraryTransfer)
	s.registerFoundationCloudDragon(mux)
	cmdbOptions := s.options.CMDB
	cmdbOptions.TransferTarget = s.cmdbTransferTarget
	cmdbOptions.SaltScanner = s.scanCMDBSaltHosts
	cmdbOptions.EnrollAgent = s.issueLegacyNodeEnrollment
	cmdbOptions.ProvisionAgent = func(r *http.Request, hostname, address string) (string, bool, error) {
		return s.queueLegacyAgentProvision(r, "install", "", hostname, address)
	}
	cmdbOptions.RefreshMasters = func(ctx context.Context, environment string) error {
		return legacysystem.RefreshMasterInventory(ctx, s.DB, environment, s.options.Delivery.CredentialKey)
	}

	cmdbOptions.Audit = func(r *http.Request, status int, _ string) {
		s.recordLegacyAudit(r, "legacy.cmdb."+r.Method, r.URL.Path+" "+strconv.Itoa(status))
	}
	legacycmdb.Register(mux, s.DB, s.legacyAccess, cmdbOptions)
	legacysoftware.Register(mux, s.DB, s.legacyAccess, s.options.Software)
	if provider := s.options.IaCProvider; provider != nil {
		legacyconfig.RegisterWithIaC(mux, s.DB, s.legacyAccess, s.options.Delivery, provider)
	} else {
		legacyconfig.Register(mux, s.DB, s.legacyAccess, s.options.Delivery)
	}
	delivery := s.registryDeliveryOptions()
	delivery.ParameterImport = s.parameterImportScope()
	delivery.OpenLibraryRead = s.openLegacyLibraryRead
	delivery.AuthorizeKittingPublish = func(r *http.Request, tx *sql.Tx) (bool, error) {
		return s.authorizeLegacyRoutes(r, tx, true, []businessRoute{{r.Method, r.URL.Path}})
	}
	delivery.CatalogModels = legacyappmodel.DeliveryKitting{DB: s.DB, Sources: modelSources, Audit: modelAudit}
	legacydelivery.Register(mux, s.DB, s.legacyAccess, delivery)
	opts := s.options.ConfigCenter
	if opts.PushCMDB == nil && opts.External == nil {
		opts.PushCMDB = s.enqueueNativeCMDB
	}
	opts.Audit = func(r *http.Request, operation, code string) {
		s.recordLegacyAudit(r, "legacy.config."+operation, code)
	}
	legacyconfigcenter.Register(mux, s.DB, s.legacyAccess, opts)
	legacyruntime.RegisterDispatch(mux, s.DB, s.upstreams, s.legacyAccess)
	legacyruntime.Register(mux, s.DB, s.legacyAccess, legacyruntime.Options{AuditManage: func(r *http.Request, operation string, status int) {
		s.recordLegacyAudit(r, "legacy.runtime."+operation, strconv.Itoa(status))
	}, AuditExport: func(r *http.Request, n int) { s.recordLegacyAudit(r, "legacy.runtime.export", strconv.Itoa(n)) }})
}
func (s *Server) recordLegacyAudit(r *http.Request, operation, target string) {
	_, err := s.DB.ExecContext(r.Context(), "INSERT INTO audit_events(project_id,actor,action,target) VALUES($1,$2,$3,$4)", s.legacyProject(), r.Header.Get("userid"), operation, target)
	if err != nil {
		log.Printf("LiveOps audit: %v", err)
	}
}
