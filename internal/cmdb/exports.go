package cmdb

import (
	"context"
	"database/sql"
	"net/http"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/collect"
	"hiops/internal/cmdb/host"
)

const (
	Schema                       = catalog.Schema
	SplitSchema                  = catalog.SplitSchema
	RolePath                     = catalog.RolePath
	HostListPath                 = catalog.HostListPath
	RegionRuleSchema             = catalog.RegionRuleSchema
	HostAggregationControlSchema = host.HostAggregationControlSchema
	HostAggregationEnvSchema     = host.HostAggregationEnvSchema
	InventoryRetentionSchema     = collect.InventoryRetentionSchema

	HostLifecyclePlanned     = catalog.HostLifecyclePlanned
	HostLifecycleActive      = catalog.HostLifecycleActive
	HostLifecycleMaintenance = catalog.HostLifecycleMaintenance
	HostLifecycleRetired     = catalog.HostLifecycleRetired

	HostChannelAgent = catalog.HostChannelAgent
	HostChannelSalt  = catalog.HostChannelSalt
	HostChannelNone  = catalog.HostChannelNone

	FieldSourceManual    = catalog.FieldSourceManual
	FieldSourceCollected = catalog.FieldSourceCollected
	FieldSourceImported  = catalog.FieldSourceImported

	// Exported constants for black-box tests in internal/cmdb/test.
	AuditCatalog           = cmdbAuditCatalog
	DeploymentHostAsset    = deploymentHostAssetKind
	DeploymentHostJob      = deploymentHostJobKind
	HeaderCatalog          = host.HeaderCatalog
	AssetMigrationFlag     = host.AssetMigrationFlag
	AssetScanJobCatalog    = host.AssetScanJobCatalog
	GroupsKind             = catalog.GroupsKind
	ModelsKind             = catalog.ModelsKind
	ColumnsKind            = catalog.ColumnsKind
	TypesKind              = catalog.TypesKind
	AssociationsKind       = catalog.AssociationsKind
	TopologyKind           = catalog.TopologyKind
	HostKind               = catalog.HostKind
	SystemUserKind         = catalog.SystemUserKind
	SystemUserHostKind     = catalog.SystemUserHost
	ProcessCatalog         = catalog.ProcessCatalog
	HostProcessCatalog     = catalog.HostProcessCatalog
	BizCatalog             = catalog.BizCatalog
	TableViewCatalog       = catalog.TableViewCatalog
	NodeAssetInventoryKind = collect.NodeAssetInventory

	// Package-local shims.
	groups             = catalog.GroupsKind
	models             = catalog.ModelsKind
	columns            = catalog.ColumnsKind
	types              = catalog.TypesKind
	associations       = catalog.AssociationsKind
	topology           = catalog.TopologyKind
	systemApp          = catalog.SystemApp
	hostKind           = catalog.HostKind
	searchLimit        = catalog.SearchLimit
	nodeAssetInventory = collect.NodeAssetInventory
)

var (
	ErrHostEnrollmentAsset = collect.ErrHostEnrollmentAsset
	ErrInvalidInventory    = collect.ErrInvalidInventory

	DefaultHostHeaders = host.DefaultHostHeaders
	WorkbookColumns    = host.WorkbookColumns
	CompoundMagic      = host.CompoundMagic
	cmdbHostName       = catalog.HostNamePattern

	IsBusinessError                             = catalog.IsBusinessError
	NormalizeHostLifecycle                      = catalog.NormalizeHostLifecycle
	IsHostDocRetired                            = catalog.IsHostDocRetired
	NormalizeAndValidateRegionRule              = catalog.NormalizeAndValidateRegionRule
	MatchHostnamePattern                        = catalog.MatchHostnamePattern
	MatchRegionRules                            = catalog.MatchRegionRules
	RecordHostFieldSources                      = catalog.RecordHostFieldSources
	MergeCollectedHostFields                    = catalog.MergeCollectedHostFields
	HostFieldSources                            = catalog.HostFieldSources
	EvaluateReclassify                          = catalog.EvaluateReclassify
	MigrateCMDBMasterDataCopiesToConfigCenterTx = catalog.MigrateCMDBMasterDataCopiesToConfigCenterTx

	RecordNodeInventory                = collect.RecordNodeInventory
	ProjectNodeInventory               = collect.ProjectNodeInventory
	BindHostEnrollmentAsset            = collect.BindHostEnrollmentAsset
	MarkHostEnrollmentObservedWithNode = collect.MarkHostEnrollmentObservedWithNode
	RejectHostEnrollment               = collect.RejectHostEnrollment

	TransitionHostLifecycleTx      = host.TransitionHostLifecycleTx
	SyncHostSaltChannelTx          = host.SyncHostSaltChannelTx
	MigrateNativeInventoryToCMDBTx = host.MigrateNativeInventoryToCMDBTx
	CheckHostRetirableTx           = host.CheckHostRetirableTx
)

type (
	Doc                            = catalog.Doc
	doc                            = catalog.Doc
	reader                         = catalog.Reader
	predicate                      = catalog.Predicate
	result                         = catalog.Result
	pageInfo                       = catalog.PageInfo
	rejected                       = catalog.Rejected
	auditKey                       = catalog.AuditKey
	auditOutcome                   = catalog.AuditOutcome
	invField                       = catalog.InvField
	RegionRule                     = catalog.RegionRule
	HostMatchInput                 = catalog.HostMatchInput
	ReclassifyReport               = catalog.ReclassifyReport
	MasterDataNode                 = catalog.MasterDataNode
	MasterDataMigrationReport      = catalog.MasterDataMigrationReport
	HostTransferTarget             = collect.HostTransferTarget
	HostAgentProvision             = collect.HostAgentProvision
	HostAgentEnrollment            = collect.HostAgentEnrollment
	HostSaltScanner                = collect.HostSaltScanner
	SaltHostObservation            = collect.SaltHostObservation
	HostAssetView                  = host.HostAssetView
	HostReqView                    = host.HostReqView
	NativeInventoryMigrationReport = host.NativeInventoryMigrationReport
)

// Package-local shims for root files (audit_log.go, iac_deployment_hosts.go, model_basement.go, ecs_deployment.go).
func where(kind string) predicate { return catalog.Where(kind) }
func many(ctx context.Context, q reader, p predicate, sort string, limit, offset int) ([]doc, error) {
	return catalog.Many(ctx, q, p, sort, limit, offset)
}
func first(ctx context.Context, q reader, p predicate) (doc, error) { return catalog.First(ctx, q, p) }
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
func invalid(msg string) error                                     { return catalog.Invalid(msg) }
func failure(err error) result                                     { return catalog.Failure(err) }
func success(data any) result                                      { return catalog.Success(data) }
func writeJSON(w http.ResponseWriter, r *http.Request, out result) { catalog.WriteJSON(w, r, out) }
func decodeJSON(w http.ResponseWriter, r *http.Request, out any) error {
	return catalog.DecodeJSON(w, r, out)
}
func hasText(v string) bool                         { return catalog.HasText(v) }
func javaValue(v any) string                        { return catalog.JavaValue(v) }
func requestApp(r *http.Request) string             { return catalog.RequestApp(r) }
func stamp() string                                 { return catalog.Stamp() }
func assetPage(r *http.Request, input doc) pageInfo { return catalog.AssetPage(r, input) }
func assetList(ctx context.Context, q reader, p predicate, order string, pg *pageInfo) (result, error) {
	return catalog.AssetList(ctx, q, p, order, pg)
}
func catalogLock(ctx context.Context, tx *sql.Tx, app string) error {
	return catalog.CatalogLock(ctx, tx, app)
}
func catalogLockKey(app string) string { return catalog.CatalogLockKey(app) }
func assetChanges(target doc, actor string, created bool) {
	catalog.AssetChanges(target, actor, created)
}
func assetWrite(s service, r *http.Request, call func(context.Context, *sql.Tx, string, string) (result, error)) (result, error) {
	return catalog.AssetWriteDB(s.db, r, call)
}
func assetHandler(_ service, w http.ResponseWriter, r *http.Request, call func(doc) (result, error)) {
	catalog.AssetHandler(w, r, call)
}
func inventoryError(w http.ResponseWriter, e error) { catalog.InventoryError(w, e) }
func inventoryText(value string, maximum int) bool  { return collect.InventoryText(value, maximum) }
func saveManagedHost(ctx context.Context, tx *sql.Tx, app, actor string, in doc) (doc, error) {
	return host.SaveManagedHost(ctx, tx, app, actor, in)
}
func updateManagedHost(ctx context.Context, tx *sql.Tx, app, actor string, change doc, binding bool) (doc, error) {
	return host.UpdateManagedHost(ctx, tx, app, actor, change, binding)
}
func tableExistsIn(ctx context.Context, q reader, name string) bool {
	return catalog.TableExistsIn(ctx, q, name)
}
func findHostMatch(ctx context.Context, q reader, app, hostname, address string) (doc, error) {
	return host.FindHostMatch(ctx, q, app, hostname, address)
}
func readHosts(ctx context.Context, q reader, app string, input doc, page *pageInfo) ([]doc, error) {
	return host.ReadHosts(ctx, q, app, input, page)
}
func hostRecord(ctx context.Context, q reader, app, id string) (doc, error) {
	return host.HostRecord(ctx, q, app, id)
}
func instanceKind(model string) string { return catalog.InstanceKind(model) }
func findMasterDataNode(ctx context.Context, q reader, model, app, identity, parentID string) (doc, error) {
	return catalog.FindMasterDataNode(ctx, q, model, app, identity, parentID)
}
func readMasterDataLevels(ctx context.Context, q reader, app string) (map[string][]doc, error) {
	return catalog.ReadMasterDataLevels(ctx, q, app)
}
func scanDocument(row interface{ Scan(...any) error }) (doc, error) { return catalog.ScanDocument(row) }
func TableExistsIn(ctx context.Context, q reader, name string) bool {
	return catalog.TableExistsIn(ctx, q, name)
}
func InstanceKind(model string) string { return catalog.InstanceKind(model) }
