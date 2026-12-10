package host

import (
	"context"
	"database/sql"
	"net/http"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/collect"
)

const (
	HostListPath        = catalog.HostListPath
	HeaderCatalog       = headerCatalog
	AssetMigrationFlag  = assetMigrationFlag
	AssetScanJobCatalog = assetScanJobCatalog
	masterDataKind      = catalog.MasterDataKind
	fieldSourcesKey     = catalog.FieldSourcesKey

	Prefix                   = catalog.Prefix
	hostKind                 = catalog.HostKind
	systemUser               = catalog.SystemUserKind
	systemUserHost           = catalog.SystemUserHost
	searchLimit              = catalog.SearchLimit
	groups                   = catalog.GroupsKind
	models                   = catalog.ModelsKind
	columns                  = catalog.ColumnsKind
	types                    = catalog.TypesKind
	associations             = catalog.AssociationsKind
	topology                 = catalog.TopologyKind
	systemApp                = catalog.SystemApp
	processCatalog           = catalog.ProcessCatalog
	hostProcessCatalog       = catalog.HostProcessCatalog
	bizCatalog               = catalog.BizCatalog
	tableViewCatalog         = catalog.TableViewCatalog
	HostLifecyclePlanned     = catalog.HostLifecyclePlanned
	HostLifecycleActive      = catalog.HostLifecycleActive
	HostLifecycleMaintenance = catalog.HostLifecycleMaintenance
	HostLifecycleRetired     = catalog.HostLifecycleRetired
	HostChannelAgent         = catalog.HostChannelAgent
	HostChannelSalt          = catalog.HostChannelSalt
	HostChannelNone          = catalog.HostChannelNone
	FieldSourceManual        = catalog.FieldSourceManual
	FieldSourceCollected     = catalog.FieldSourceCollected
	FieldSourceImported      = catalog.FieldSourceImported
	nodeAssetInventory       = collect.NodeAssetInventory
)

var (
	DefaultHostHeaders       = defaultHostHeaders
	WorkbookColumns          = workbookColumns
	CompoundMagic            = compoundMagic
	cmdbHostName             = catalog.HostNamePattern
	processAssets            = catalog.ProcessAssets
	userAssets               = catalog.UserAssets
	userHostAssets           = catalog.UserHostAssets
	hostProcessAssets        = catalog.HostProcessAssets
	businessAssets           = catalog.BusinessAssets
	builtinInstanceNames     = catalog.BuiltinInstanceNames
	NormalizeHostLifecycle   = catalog.NormalizeHostLifecycle
	IsHostDocRetired         = catalog.IsHostDocRetired
	RecordHostFieldSources   = catalog.RecordHostFieldSources
	ApplyRegionRulesToHostTx = catalog.ApplyRegionRulesToHostTx
	HostFieldSources         = catalog.HostFieldSources
	ListRegionRulesQuery     = catalog.ListRegionRulesQuery
	MatchRegionRules         = catalog.MatchRegionRules
	IsBusinessError          = catalog.IsBusinessError
	NewRejected              = catalog.NewRejected
	ErrHostEnrollmentAsset   = collect.ErrHostEnrollmentAsset
)

type (
	doc                   = catalog.Doc
	reader                = catalog.Reader
	predicate             = catalog.Predicate
	result                = catalog.Result
	pageInfo              = catalog.PageInfo
	assetCatalog          = catalog.AssetCatalog
	MasterDataNode        = catalog.MasterDataNode
	invField              = catalog.InvField
	HostTransferTarget    = collect.HostTransferTarget
	transferredAssetBatch = collect.TransferredAssetBatch
	Service               = service
)

type NativeService struct {
	*catalog.NativeConfig
}

func RegisterHostAssetRoutes(cfg *catalog.NativeConfig, mux *http.ServeMux) {
	(&NativeService{NativeConfig: cfg}).registerHostAssetRoutes(mux)
}

type service struct {
	DB             *sql.DB
	Collector      collect.Service
	TransferTarget HostTransferTarget
}

func (s service) refreshSaltHosts(r *http.Request, names []string) {
	s.Collector.RefreshSaltHosts(r, names)
}
func (s service) refreshTransferredSaltHosts(r *http.Request, sourceProject, sourceApp string, batch transferredAssetBatch) {
	s.Collector.RefreshTransferredSaltHosts(r, sourceProject, sourceApp, batch)
}

// Exported HTTP handlers & cross-package service functions.
func (s service) HostList(w http.ResponseWriter, r *http.Request)       { s.hostList(w, r) }
func (s service) HostHeaderView(w http.ResponseWriter, r *http.Request) { s.hostHeaderView(w, r) }
func (s service) HostWorkbook(w http.ResponseWriter, r *http.Request)   { s.hostWorkbook(w, r) }
func (s service) ImportHostWorkbook(w http.ResponseWriter, r *http.Request) {
	s.importHostWorkbook(w, r)
}
func (s service) ManagedHost(w http.ResponseWriter, r *http.Request)       { s.managedHost(w, r) }
func (s service) BatchManagedHosts(w http.ResponseWriter, r *http.Request) { s.batchManagedHosts(w, r) }
func (s service) RemoveHostByIdentity(w http.ResponseWriter, r *http.Request) {
	s.removeHostByIdentity(w, r)
}
func (s service) ReportHosts(w http.ResponseWriter, r *http.Request)      { s.reportHosts(w, r) }
func (s service) TransferHosts(w http.ResponseWriter, r *http.Request)    { s.transferHosts(w, r) }
func (s service) InitializeAssets(w http.ResponseWriter, r *http.Request) { s.initializeAssets(w, r) }
func (s service) ResetAssetInitialization(w http.ResponseWriter, r *http.Request) {
	s.resetAssetInitialization(w, r)
}
func (s service) SourceManager(w http.ResponseWriter, r *http.Request)    { s.sourceManager(w, r) }
func (s service) BusinessManager(w http.ResponseWriter, r *http.Request)  { s.businessManager(w, r) }
func (s service) BusinessModel(w http.ResponseWriter, r *http.Request)    { s.businessModel(w, r) }
func (s service) BusinessModelAdd(w http.ResponseWriter, r *http.Request) { s.businessModelAdd(w, r) }
func (s service) ModelTopology(w http.ResponseWriter, r *http.Request)    { s.modelTopology(w, r) }
func (s service) ProcessFind(w http.ResponseWriter, r *http.Request)      { s.processFind(w, r) }
func (s service) ProcessBinding(w http.ResponseWriter, r *http.Request)   { s.processBinding(w, r) }
func (s service) ProcessHosts(w http.ResponseWriter, r *http.Request)     { s.processHosts(w, r) }
func (s service) TableView(w http.ResponseWriter, r *http.Request)        { s.tableView(w, r) }
func (s service) BizGroup(w http.ResponseWriter, r *http.Request)         { s.bizGroup(w, r) }
func (s service) DynamicGroup(w http.ResponseWriter, r *http.Request)     { s.dynamicGroup(w, r) }
func (s service) GroupPreview(w http.ResponseWriter, r *http.Request)     { s.groupPreview(w, r) }
func (s service) MachineView(w http.ResponseWriter, r *http.Request)      { s.machineView(w, r) }

func FindHostMatch(ctx context.Context, q reader, app, hostname, address string) (doc, error) {
	return findHostMatch(ctx, q, app, hostname, address)
}
func SaveManagedHost(ctx context.Context, tx *sql.Tx, app, actor string, in doc) (doc, error) {
	return saveManagedHost(ctx, tx, app, actor, in)
}
func SaveManagedHostWithSource(ctx context.Context, tx *sql.Tx, project, app, actor string, in doc, source string) (doc, error) {
	return saveManagedHostWithSource(ctx, tx, project, app, actor, in, source)
}
func UpdateManagedHost(ctx context.Context, tx *sql.Tx, app, actor string, change doc, binding bool) (doc, error) {
	return updateManagedHost(ctx, tx, app, actor, change, binding)
}
func ReadHosts(ctx context.Context, q reader, app string, input doc, page *pageInfo) ([]doc, error) {
	return readHosts(ctx, q, app, input, page)
}
func HostRecord(ctx context.Context, q reader, app, id string) (doc, error) {
	return hostRecord(ctx, q, app, id)
}

// Shims to cmdb/catalog & cmdb/collect.
func where(kind string) predicate { return catalog.Where(kind) }
func countRows(ctx context.Context, q reader, p predicate) (int64, error) {
	return catalog.Count(ctx, q, p)
}
func many(ctx context.Context, q reader, p predicate, sort string, limit, offset int) ([]doc, error) {
	return catalog.Many(ctx, q, p, sort, limit, offset)
}
func first(ctx context.Context, q reader, p predicate) (doc, error) { return catalog.First(ctx, q, p) }
func scanDocument(row interface{ Scan(...any) error }) (doc, error) { return catalog.ScanDocument(row) }
func inventoryError(w http.ResponseWriter, e error)                 { catalog.InventoryError(w, e) }
func byID(ctx context.Context, q reader, kind, id string) (doc, error) {
	return catalog.ByID(ctx, q, kind, id)
}
func persist(ctx context.Context, tx *sql.Tx, kind string, d doc, replace bool) error {
	return catalog.Persist(ctx, tx, kind, d, replace)
}
func remove(ctx context.Context, tx *sql.Tx, kind, id string) error {
	return catalog.Remove(ctx, tx, kind, id)
}
func newID(compact bool) string                                    { return catalog.NewID(compact) }
func instanceKind(model string) string                             { return catalog.InstanceKind(model) }
func invalid(msg string) error                                     { return catalog.Invalid(msg) }
func failure(err error) result                                     { return catalog.Failure(err) }
func success(data any) result                                      { return catalog.Success(data) }
func writeJSON(w http.ResponseWriter, r *http.Request, out result) { catalog.WriteJSON(w, r, out) }
func decodeJSON(w http.ResponseWriter, r *http.Request, out any) error {
	return catalog.DecodeJSON(w, r, out)
}
func hasText(v string) bool                         { return catalog.HasText(v) }
func javaLength(v string) int                       { return catalog.JavaLength(v) }
func javaValue(v any) string                        { return catalog.JavaValue(v) }
func requestApp(r *http.Request) string             { return catalog.RequestApp(r) }
func stamp() string                                 { return catalog.Stamp() }
func assetPage(r *http.Request, input doc) pageInfo { return catalog.AssetPage(r, input) }
func assetQuery(r *http.Request) doc                { return catalog.AssetQuery(r) }
func assetPredicate(c assetCatalog, app string, params doc) predicate {
	return catalog.AssetPredicate(c, app, params)
}
func assetList(ctx context.Context, q reader, p predicate, order string, pg *pageInfo) (result, error) {
	return catalog.AssetList(ctx, q, p, order, pg)
}
func catalogRow(ctx context.Context, q reader, c assetCatalog, app, id string) (doc, error) {
	return catalog.CatalogRow(ctx, q, c, app, id)
}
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
func addCoordinates(ctx context.Context, tx *sql.Tx, app, model string) error {
	return catalog.AddCoordinates(ctx, tx, app, model)
}
func create(ctx context.Context, tx *sql.Tx, kind string, d doc, app, actor string) error {
	return catalog.CreateModel(ctx, tx, kind, d, app, actor)
}
func wildcard(v string) string { return catalog.Wildcard(v) }
func computeHostChannelType(host doc) string {
	return catalog.ComputeHostChannelType(host)
}
func hostInt64(v any) int64 { return catalog.HostInt64(v) }
func tableExistsIn(ctx context.Context, q reader, name string) bool {
	return catalog.TableExistsIn(ctx, q, name)
}
func findMasterDataNode(ctx context.Context, q reader, model, app, identity, parentID string) (doc, error) {
	return catalog.FindMasterDataNode(ctx, q, model, app, identity, parentID)
}
func isMasterDataModel(model string) bool { return catalog.IsMasterDataModel(model) }
func readMasterDataLevels(ctx context.Context, q reader, app string) (map[string][]doc, error) {
	return catalog.ReadMasterDataLevels(ctx, q, app)
}
func masterDataDescendantIDs(ctx context.Context, q reader, app, id, model string) ([]string, error) {
	return catalog.MasterDataDescendantIDs(ctx, q, app, id, model)
}
func normalizeHostMasterDataRefs(ctx context.Context, q reader, app string, host doc) error {
	return catalog.NormalizeHostMasterDataRefs(ctx, q, app, host)
}
func seedIdleMasterDataGroup(ctx context.Context, tx *sql.Tx) error {
	return catalog.SeedIdleMasterDataGroup(ctx, tx)
}
func updateMasterDataNodeProps(ctx context.Context, tx *sql.Tx, app, sourceID string, props map[string]any) error {
	return catalog.UpdateMasterDataNodeProps(ctx, tx, app, sourceID, props)
}
func hasMasterDataLevel(ctx context.Context, q reader, app, level string) (bool, error) {
	return catalog.HasMasterDataLevel(ctx, q, app, level)
}
func masterDataTableExists(ctx context.Context, q reader) bool {
	return catalog.MasterDataTableExists(ctx, q)
}
func readMasterDataNodes(ctx context.Context, q reader, app string) ([]MasterDataNode, error) {
	return catalog.ReadMasterDataNodes(ctx, q, app)
}
func resolveMasterDataNode(ctx context.Context, q reader, app, level, value string) (*MasterDataNode, error) {
	return catalog.ResolveMasterDataNode(ctx, q, app, level, value)
}
func refreshAssetHosts(ctx context.Context, tx *sql.Tx, project, app, actor string, names []string) (int, error) {
	return collect.RefreshAssetHosts(ctx, tx, project, app, actor, names)
}
func exactHostIdentity(ctx context.Context, tx *sql.Tx, app, name, address string) (string, error) {
	return collect.ExactHostIdentity(ctx, tx, app, name, address)
}
func isHostDocRetired(host doc) bool { return catalog.IsHostDocRetired(host) }
