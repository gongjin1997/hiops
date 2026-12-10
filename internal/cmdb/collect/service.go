package collect

import (
	"context"
	"database/sql"
	"net/http"

	"hiops/internal/cmdb/catalog"
)

const (
	NodeAssetInventory = nodeAssetInventory

	hostKind                 = catalog.HostKind
	systemUser               = catalog.SystemUserKind
	systemUserHost           = catalog.SystemUserHost
	searchLimit              = catalog.SearchLimit
	processCatalog           = catalog.ProcessCatalog
	hostProcessCatalog       = catalog.HostProcessCatalog
	HostLifecyclePlanned     = catalog.HostLifecyclePlanned
	HostLifecycleActive      = catalog.HostLifecycleActive
	HostLifecycleMaintenance = catalog.HostLifecycleMaintenance
	HostLifecycleRetired     = catalog.HostLifecycleRetired
	FieldSourceCollected     = catalog.FieldSourceCollected
	FieldSourceManual        = catalog.FieldSourceManual
)

var (
	cmdbHostName             = catalog.HostNamePattern
	processAssets            = catalog.ProcessAssets
	userAssets               = catalog.UserAssets
	hostProcessAssets        = catalog.HostProcessAssets
	IsBusinessError          = catalog.IsBusinessError
	MergeCollectedHostFields = catalog.MergeCollectedHostFields
	RecordHostFieldSources   = catalog.RecordHostFieldSources
	ApplyRegionRulesToHostTx = catalog.ApplyRegionRulesToHostTx
	ListRegionRulesQuery     = catalog.ListRegionRulesQuery
	MatchRegionRules         = catalog.MatchRegionRules
	Prefix                   = catalog.Prefix
)

type (
	doc          = catalog.Doc
	reader       = catalog.Reader
	predicate    = catalog.Predicate
	result       = catalog.Result
	assetCatalog = catalog.AssetCatalog
	Service      = service
)

type TransferredAssetBatch struct {
	Destination   string
	TargetProject string
	App           string
	Hosts         []doc
}

type HostTransferTarget func(context.Context, *http.Request, string, func(*sql.Tx, string, string) error) error

type service struct {
	DB             *sql.DB
	TransferTarget HostTransferTarget
	ProvisionAgent HostAgentProvision
	EnrollAgent    HostAgentEnrollment
	SaltScanner    HostSaltScanner
}

func (s service) PrepareHostAgent(w http.ResponseWriter, r *http.Request) { s.prepareHostAgent(w, r) }
func (s service) RescanHosts(w http.ResponseWriter, r *http.Request)      { s.rescanHosts(w, r) }
func (s service) RescanProcesses(w http.ResponseWriter, r *http.Request)  { s.rescanProcesses(w, r) }
func (s service) RescanHostAccounts(w http.ResponseWriter, r *http.Request) {
	s.rescanHostAccounts(w, r)
}
func (s service) RefreshSaltHosts(r *http.Request, names []string) { s.refreshSaltHosts(r, names) }
func (s service) RefreshTransferredSaltHosts(r *http.Request, sourceProject, sourceApp string, batch TransferredAssetBatch) {
	s.refreshTransferredSaltHosts(r, sourceProject, sourceApp, batch)
}

func RefreshAssetHosts(ctx context.Context, tx *sql.Tx, project, app, actor string, names []string) (int, error) {
	return refreshAssetHosts(ctx, tx, project, app, actor, names)
}
func ExactHostIdentity(ctx context.Context, tx *sql.Tx, app, name, address string) (string, error) {
	return exactHostIdentity(ctx, tx, app, name, address)
}
func InventoryText(value string, maximum int) bool { return inventoryText(value, maximum) }

// Shims to cmdb/catalog.
func where(kind string) predicate { return catalog.Where(kind) }
func many(ctx context.Context, q reader, p predicate, sort string, limit, offset int) ([]doc, error) {
	return catalog.Many(ctx, q, p, sort, limit, offset)
}
func first(ctx context.Context, q reader, p predicate) (doc, error) { return catalog.First(ctx, q, p) }
func persist(ctx context.Context, tx *sql.Tx, kind string, d doc, replace bool) error {
	return catalog.Persist(ctx, tx, kind, d, replace)
}
func remove(ctx context.Context, tx *sql.Tx, kind, id string) error {
	return catalog.Remove(ctx, tx, kind, id)
}
func newID(compact bool) string                                    { return catalog.NewID(compact) }
func invalid(msg string) error                                     { return catalog.Invalid(msg) }
func failure(err error) result                                     { return catalog.Failure(err) }
func success(data any) result                                      { return catalog.Success(data) }
func writeJSON(w http.ResponseWriter, r *http.Request, out result) { catalog.WriteJSON(w, r, out) }
func decodeJSON(w http.ResponseWriter, r *http.Request, out any) error {
	return catalog.DecodeJSON(w, r, out)
}
func hasText(v string) bool             { return catalog.HasText(v) }
func javaValue(v any) string            { return catalog.JavaValue(v) }
func requestApp(r *http.Request) string { return catalog.RequestApp(r) }
func stamp() string                     { return catalog.Stamp() }
func catalogLock(ctx context.Context, tx *sql.Tx, app string) error {
	return catalog.CatalogLock(ctx, tx, app)
}
func assetChanges(target doc, actor string, created bool) {
	catalog.AssetChanges(target, actor, created)
}
func assetWrite(s service, r *http.Request, call func(context.Context, *sql.Tx, string, string) (result, error)) (result, error) {
	return catalog.AssetWriteDB(s.DB, r, call)
}
func assetHandler(_ service, w http.ResponseWriter, r *http.Request, call func(doc) (result, error)) {
	catalog.AssetHandler(w, r, call)
}
func isHostDocRetired(host doc) bool { return catalog.IsHostDocRetired(host) }
func computeHostChannelType(host doc) string {
	return catalog.ComputeHostChannelType(host)
}
func hostInt64(v any) int64 { return catalog.HostInt64(v) }
