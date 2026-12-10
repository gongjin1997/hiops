package migration

import (
	"context"
	"database/sql"
	"net/http"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/collect"
	"hiops/internal/cmdb/host"
)

const (
	hostKind           = catalog.HostKind
	searchLimit        = catalog.SearchLimit
	assetMigrationFlag = host.AssetMigrationFlag
)

type (
	doc          = catalog.Doc
	reader       = catalog.Reader
	predicate    = catalog.Predicate
	result       = catalog.Result
	assetCatalog = catalog.AssetCatalog
	Service      = service
)

type service struct {
	DB        *sql.DB
	Collector collect.Service
}

func (s service) MigrationReceive(w http.ResponseWriter, r *http.Request) { s.migrationReceive(w, r) }
func (s service) MigrationPush(w http.ResponseWriter, r *http.Request)    { s.migrationPush(w, r) }
func (s service) SyncMigratedHostRegions(w http.ResponseWriter, r *http.Request) {
	s.syncMigratedHostRegions(w, r)
}
func (s service) refreshSaltHosts(r *http.Request, names []string) {
	s.Collector.RefreshSaltHosts(r, names)
}

// Shims to cmdb/{catalog,collect,host}.
func where(kind string) predicate { return catalog.Where(kind) }
func many(ctx context.Context, q reader, p predicate, sort string, limit, offset int) ([]doc, error) {
	return catalog.Many(ctx, q, p, sort, limit, offset)
}
func persist(ctx context.Context, tx *sql.Tx, kind string, d doc, replace bool) error {
	return catalog.Persist(ctx, tx, kind, d, replace)
}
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
func assetChanges(target doc, actor string, created bool) {
	catalog.AssetChanges(target, actor, created)
}
func assetWrite(s service, r *http.Request, call func(context.Context, *sql.Tx, string, string) (result, error)) (result, error) {
	return catalog.AssetWriteDB(s.DB, r, call)
}
func assetHandler(_ service, w http.ResponseWriter, r *http.Request, call func(doc) (result, error)) {
	catalog.AssetHandler(w, r, call)
}
func findHostMatch(ctx context.Context, q reader, app, hostname, address string) (doc, error) {
	return host.FindHostMatch(ctx, q, app, hostname, address)
}
func saveManagedHost(ctx context.Context, tx *sql.Tx, app, actor string, in doc) (doc, error) {
	return host.SaveManagedHost(ctx, tx, app, actor, in)
}
func updateManagedHost(ctx context.Context, tx *sql.Tx, app, actor string, change doc, binding bool) (doc, error) {
	return host.UpdateManagedHost(ctx, tx, app, actor, change, binding)
}
func refreshAssetHosts(ctx context.Context, tx *sql.Tx, project, app, actor string, names []string) (int, error) {
	return collect.RefreshAssetHosts(ctx, tx, project, app, actor, names)
}
func isHostDocRetired(d doc) bool                                   { return catalog.IsHostDocRetired(d) }
func IsBusinessError(err error) bool                                { return catalog.IsBusinessError(err) }
func first(ctx context.Context, q reader, p predicate) (doc, error) { return catalog.First(ctx, q, p) }
func instanceKind(model string) string                              { return catalog.InstanceKind(model) }
func isMasterDataModel(model string) bool                           { return catalog.IsMasterDataModel(model) }
func findMasterDataNode(ctx context.Context, q reader, model, app, identity, parentID string) (doc, error) {
	return catalog.FindMasterDataNode(ctx, q, model, app, identity, parentID)
}
func updateMasterDataNodeProps(ctx context.Context, tx *sql.Tx, app, sourceID string, props map[string]any) error {
	return catalog.UpdateMasterDataNodeProps(ctx, tx, app, sourceID, props)
}
