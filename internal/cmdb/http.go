// Package cmdb serves the CMDB domain APIs and legacy compatibility routes.
package cmdb

import (
	"context"
	"database/sql"
	"log"
	"net/http"
	"strings"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/collect"
	"hiops/internal/cmdb/host"
	"hiops/internal/cmdb/migration"
	"hiops/internal/httpx"
)

const Prefix = catalog.Prefix

type service struct {
	db                *sql.DB
	permissions       bool
	retireLegacyRoles bool
	authorizeResource func(ctx context.Context, r *http.Request, resourceID, action string) (bool, error)
	transferTarget    collect.HostTransferTarget
	provisionAgent    collect.HostAgentProvision
	enrollAgent       collect.HostAgentEnrollment
	saltScanner       collect.HostSaltScanner
}

type Options struct {
	DisableInstancePermissions bool
	// RetireLegacyRoles disables mounting the legacy /authority/role API (returns 404)
	// even when AuthorizeResource is nil under the simplified 3-level authz model (Z3).
	RetireLegacyRoles bool
	// AuthorizeResource replaces the retired CMDB instance role check (ISS-17) with
	// IAM resource-scope evaluation. When set, the legacy /authority/role API is not mounted.
	AuthorizeResource func(ctx context.Context, r *http.Request, resourceID, action string) (bool, error)
	TransferTarget    collect.HostTransferTarget
	ProvisionAgent    collect.HostAgentProvision
	EnrollAgent       collect.HostAgentEnrollment
	SaltScanner       collect.HostSaltScanner
	Audit             func(*http.Request, int, string)
}

// IsRead identifies the original POST endpoints that only return results.
func IsRead(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	switch strings.TrimSuffix(r.URL.Path, "/") {
	case Prefix + "/process/find", Prefix + "/dynamicgroup/preview", Prefix + "/business/statistics/chartdata",
		Prefix + "/host/fine-header-rows", Prefix + "/host/fine-template-headers", Prefix + "/host/downloadDetail":
		return true
	}
	return false
}

// RequiresAdmin identifies configuration, account-catalog and audit mutations.
func RequiresAdmin(r *http.Request) bool {
	path := strings.TrimSuffix(r.URL.Path, "/")
	switch path {
	case Prefix + "/init":
		return r.Method == http.MethodPost || r.Method == http.MethodGet || r.Method == http.MethodHead
	case Prefix + "/init/resetsyncstatus", Prefix + "/process/scan", Prefix + "/systemuserhost/scan":
		return r.Method == http.MethodGet || r.Method == http.MethodHead
	case Prefix + "/log":
		return r.Method == http.MethodDelete
	case Prefix + "/businessmodel/add", Prefix + "/modeltableshow/apply", Prefix + "/host/save-header-rows", Prefix + "/host/installAgent", Prefix + "/migrationhost/receive", Prefix + "/migrationhost/push", Prefix + "/migrationhost/regionSync", Prefix + "/transferhost":
		return r.Method == http.MethodPost
	case Prefix + "/modeltopology":
		return r.Method == http.MethodPut
	case Prefix + "/systemuser", Prefix + "/systemuserhost":
		return r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodDelete
	}
	return false
}

// Register mounts the legacy public paths. The wrapper supplies platform authorization.
func Register(mux *http.ServeMux, db *sql.DB, wrap func(http.Handler) http.Handler, options ...Options) {
	s := service{db: db, permissions: len(options) == 0 || !options[0].DisableInstancePermissions}
	if len(options) > 0 {
		s.retireLegacyRoles = options[0].RetireLegacyRoles
		s.authorizeResource = options[0].AuthorizeResource
		s.transferTarget = options[0].TransferTarget
		s.provisionAgent = options[0].ProvisionAgent
		s.enrollAgent = options[0].EnrollAgent
		s.saltScanner = options[0].SaltScanner
	}

	catSvc := catalog.Service{
		DB:                s.db,
		Permissions:       s.permissions,
		AuthorizeResource: s.authorizeResource,
	}
	colSvc := collect.Service{
		DB:             s.db,
		TransferTarget: s.transferTarget,
		ProvisionAgent: s.provisionAgent,
		EnrollAgent:    s.enrollAgent,
		SaltScanner:    s.saltScanner,
	}
	hostSvc := host.Service{
		DB:             s.db,
		Collector:      colSvc,
		TransferTarget: s.transferTarget,
	}
	migSvc := migration.Service{
		DB:        s.db,
		Collector: colSvc,
	}

	if len(options) > 0 && options[0].Audit != nil {
		original := wrap
		audit := options[0].Audit
		wrap = func(next http.Handler) http.Handler {
			var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				route, catalogAudit := cmdbLogRoute(r)
				systemAudit := (r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodDelete) &&
					!IsRead(r) && strings.TrimSuffix(r.URL.Path, "/") != catalog.HostListPath
				if !catalogAudit && !systemAudit {
					next.ServeHTTP(w, r)
					return
				}
				outcome := &catalog.AuditOutcome{}
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), catalog.AuditKey{}, outcome)))
				if outcome.Reply == nil {
					return
				}
				if systemAudit {
					audit(r, outcome.Status, outcome.Message)
				}
				if catalogAudit {
					if err := s.recordAssetAudit(r, route, *outcome); err != nil {
						log.Print("CMDB operation audit could not be stored")
					}
				}
				outcome.Reply()
			})
			if original != nil {
				h = original(h)
			}
			return h
		}
	}
	if s.authorizeResource == nil && !s.retireLegacyRoles {
		catSvc.RegisterRoles(mux, wrap)
	} else {
		retiredRole := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			httpx.Fail(w, http.StatusNotFound, "资产实例权限角色接口已下线")
		})
		mux.Handle(catalog.RolePath, retiredRole)
		mux.Handle(catalog.RolePath+"/{$}", retiredRole)
		mux.Handle(catalog.RolePath+"/updatePerm", retiredRole)
		mux.Handle(catalog.RolePath+"/updatePerm/{$}", retiredRole)
	}
	catSvc.RegisterInstances(mux, wrap)
	register := func(path, allow string, f http.HandlerFunc) {
		var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodOptions {
				w.Header().Set("Allow", allow)
				w.WriteHeader(http.StatusOK)
				return
			}
			if !strings.Contains(","+allow+",", ","+r.Method+",") {
				w.Header().Set("Allow", allow)
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			f(w, r)
		})
		if wrap != nil {
			h = wrap(h)
		}
		mux.Handle(Prefix+path, h)
		mux.Handle(Prefix+path+"/{$}", h)
	}
	for _, kind := range []string{catalog.GroupsKind, catalog.ModelsKind, catalog.ColumnsKind, catalog.TypesKind, catalog.AssociationsKind} {
		k := kind
		register("/"+k+"/list", "GET,HEAD,OPTIONS", func(w http.ResponseWriter, r *http.Request) { catSvc.Serve(k, w, r) })
		register("/"+k, "POST,PUT,DELETE,OPTIONS", func(w http.ResponseWriter, r *http.Request) { catSvc.Serve(k, w, r) })
	}
	register("/modelcolumns/update/order", "POST,OPTIONS", catSvc.Reorder)
	register("/host/list", "POST,OPTIONS", hostSvc.HostList)
	register("/host/fine-header-rows", "POST,OPTIONS", hostSvc.HostHeaderView)
	register("/host/fine-template-headers", "POST,OPTIONS", hostSvc.HostHeaderView)
	register("/host/save-header-rows", "POST,OPTIONS", hostSvc.HostHeaderView)
	register("/host/download", "GET,HEAD,OPTIONS", hostSvc.HostWorkbook)
	register("/host/downloadModel", "GET,HEAD,OPTIONS", hostSvc.HostWorkbook)
	register("/host/downloadDetail", "POST,OPTIONS", hostSvc.HostWorkbook)
	register("/host/upload", "POST,OPTIONS", hostSvc.ImportHostWorkbook)

	register("/host", "POST,PUT,DELETE,OPTIONS", hostSvc.ManagedHost)
	register("/host/report", "POST,OPTIONS", hostSvc.ReportHosts)
	register("/host/rescan", "POST,OPTIONS", colSvc.RescanHosts)
	register("/host/installAgent", "POST,OPTIONS", colSvc.PrepareHostAgent)
	register("/process/scan", "GET,HEAD,OPTIONS", colSvc.RescanProcesses)
	register("/process/businessScan", "POST,OPTIONS", colSvc.RescanProcesses)
	register("/systemuserhost/scan", "GET,HEAD,OPTIONS", colSvc.RescanHostAccounts)
	register("/migrationhost/receive", "POST,OPTIONS", migSvc.MigrationReceive)
	register("/migrationhost/push", "POST,OPTIONS", migSvc.MigrationPush)
	register("/migrationhost/regionSync", "POST,OPTIONS", migSvc.SyncMigratedHostRegions)
	register("/transferhost", "POST,OPTIONS", hostSvc.TransferHosts)
	register("/init/resetsyncstatus", "GET,HEAD,OPTIONS", hostSvc.ResetAssetInitialization)
	register("/init", "POST,GET,HEAD,OPTIONS", hostSvc.InitializeAssets)
	register("/host/batchDelete", "POST,OPTIONS", hostSvc.BatchManagedHosts)
	register("/host/batchUpdate", "POST,OPTIONS", hostSvc.BatchManagedHosts)
	register("/host/serviceBind", "POST,OPTIONS", hostSvc.BatchManagedHosts)
	register("/host/deleteByIpAndHostname", "POST,OPTIONS", hostSvc.RemoveHostByIdentity)

	register("/sourcemanager", "GET,HEAD,OPTIONS", hostSvc.SourceManager)
	register("/businessmanager", "GET,HEAD,OPTIONS", hostSvc.BusinessManager)
	register("/business/statistics/dropMenu", "GET,HEAD,OPTIONS", catSvc.BusinessStatistics)
	register("/business/statistics/chartdata", "POST,OPTIONS", catSvc.BusinessStatistics)

	register("/bizgroup", "POST,PUT,DELETE,OPTIONS", hostSvc.BizGroup)
	register("/bizgroup/list", "GET,HEAD,OPTIONS", hostSvc.BizGroup)
	register("/dynamicgroup", "POST,PUT,DELETE,OPTIONS", hostSvc.DynamicGroup)
	register("/dynamicgroup/list", "GET,HEAD,OPTIONS", hostSvc.DynamicGroup)
	register("/dynamicgroup/preview", "POST,OPTIONS", hostSvc.GroupPreview)
	register("/sourcemanager/machineView", "GET,HEAD,OPTIONS", hostSvc.MachineView)

	register("/businessmodel", "GET,HEAD,OPTIONS", hostSvc.BusinessModel)
	register("/businessmodel/add", "POST,OPTIONS", hostSvc.BusinessModelAdd)
	register("/modeltopology", "GET,HEAD,PUT,OPTIONS", hostSvc.ModelTopology)
	register("/process/find", "POST,OPTIONS", hostSvc.ProcessFind)
	register("/process/bind", "POST,OPTIONS", hostSvc.ProcessBinding)
	register("/process/unbind", "POST,OPTIONS", hostSvc.ProcessBinding)
	register("/processhost/list", "GET,HEAD,OPTIONS", hostSvc.ProcessHosts)
	register("/processhost/findHostProcess", "GET,HEAD,OPTIONS", hostSvc.ProcessHosts)
	register("/log", "GET,HEAD,DELETE,OPTIONS", s.auditLog)
	register("/modeltableshow", "GET,HEAD,OPTIONS", hostSvc.TableView)
	register("/modeltableshow/apply", "POST,OPTIONS", hostSvc.TableView)
	register("/dynamicmenu/list/{model}", "GET,HEAD,OPTIONS", catSvc.DynamicMenu)
	register("/dynamicmenu/save/{model}", "POST,OPTIONS", catSvc.DynamicMenu)
	register("/dynamicmenu/put/{model}", "PUT,OPTIONS", catSvc.DynamicMenu)
	register("/dynamicmenu/del/{model}", "DELETE,OPTIONS", catSvc.DynamicMenu)

	register("/process", "GET,HEAD,POST,PUT,DELETE,OPTIONS", func(w http.ResponseWriter, r *http.Request) { catSvc.NamedAsset(catalog.ProcessAssets, w, r) })
	register("/systemuser", "GET,HEAD,POST,PUT,DELETE,OPTIONS", func(w http.ResponseWriter, r *http.Request) { catSvc.NamedAsset(catalog.UserAssets, w, r) })
	register("/systemuserhost", "GET,HEAD,POST,PUT,DELETE,OPTIONS", catSvc.UserHost)
}

// SeedAssetCatalog idempotently seeds built-in CMDB asset models, columns,
// groups, associations, topology, table headers, and idle group for an
// environment inside the caller's transaction (K01).
func SeedAssetCatalog(ctx context.Context, tx *sql.Tx, envID, appID, actor string) (bool, error) {
	if strings.TrimSpace(appID) == "" {
		appID = envID
	}
	if strings.TrimSpace(actor) == "" {
		actor = "system"
	}
	return host.SeedAssetCatalog(ctx, tx, envID, appID, actor)
}
