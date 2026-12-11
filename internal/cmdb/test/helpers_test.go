package cmdb_test

import (
	"database/sql"

	"hiops/internal/cmdb"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/collect"
	"hiops/internal/cmdb/host"
)

const (
	Prefix                   = cmdb.Prefix
	Schema                   = catalog.Schema
	SplitSchema              = catalog.SplitSchema
	InventoryRetentionSchema = collect.InventoryRetentionSchema
	RolePath                 = catalog.RolePath
	HostListPath             = catalog.HostListPath
	groups                   = catalog.GroupsKind
	models                   = catalog.ModelsKind
	columns                  = catalog.ColumnsKind
	types                    = catalog.TypesKind
	associations             = catalog.AssociationsKind
	topology                 = catalog.TopologyKind
	hostKind                 = catalog.HostKind
	systemUser               = catalog.SystemUserKind
	systemUserHost           = catalog.SystemUserHost
	processCatalog           = catalog.ProcessCatalog
	hostProcessCatalog       = catalog.HostProcessCatalog
	bizCatalog               = catalog.BizCatalog
	tableViewCatalog         = catalog.TableViewCatalog
	headerCatalog            = host.HeaderCatalog
	assetMigrationFlag       = host.AssetMigrationFlag
	assetScanJobCatalog      = host.AssetScanJobCatalog
	cmdbAuditCatalog         = cmdb.AuditCatalog
	nodeAssetInventory       = collect.NodeAssetInventory
	deploymentHostAssetKind  = cmdb.DeploymentHostAsset
	deploymentHostJobKind    = cmdb.DeploymentHostJob
)

var (
	Register               = cmdb.Register
	IsRead                 = cmdb.IsRead
	RequiresAdmin          = cmdb.RequiresAdmin
	IsBusinessError        = catalog.IsBusinessError
	defaultHostHeaders     = host.DefaultHostHeaders
	workbookColumns        = host.WorkbookColumns
	compoundMagic          = host.CompoundMagic
	RecordNodeInventory    = collect.RecordNodeInventory
	ProjectNodeInventory   = collect.ProjectNodeInventory
	ReserveDeploymentHosts = cmdb.ReserveDeploymentHosts
	ReleaseDeploymentHosts = cmdb.ReleaseDeploymentHosts
	DeploymentHostBinding  = cmdb.DeploymentHostBinding
	instanceKind           = catalog.InstanceKind
	newID                  = catalog.NewID
	requestApp             = catalog.RequestApp
	invalid                = catalog.Invalid
	javaValue              = catalog.JavaValue
	persist                = catalog.Persist
	where                  = catalog.Where
	first                  = catalog.First
	many                   = catalog.Many
	remove                 = catalog.Remove
	byID                   = catalog.ByID
	tableForKind           = catalog.TableForKind
	readHosts              = host.ReadHosts
	saveManagedHost        = host.SaveManagedHost
)

func countCMDBKind(db *sql.DB, kind string) (int, error) {
	table, hasKind := tableForKind(kind)
	var n int
	if hasKind {
		return n, db.QueryRow("SELECT count(*) FROM "+table+" WHERE kind=$1", kind).Scan(&n)
	}
	return n, db.QueryRow("SELECT count(*) FROM " + table).Scan(&n)
}

func countAllCMDBRows(db *sql.DB) (int, error) {
	var total int
	for _, table := range []string{
		"cmdb_models", "cmdb_model_groups", "cmdb_model_columns",
		"cmdb_association_types", "cmdb_associations", "cmdb_topology_levels",
		"cmdb_topology_nodes", "cmdb_dynamic_groups", "cmdb_processes",
		"cmdb_accounts", "cmdb_account_hosts", "cmdb_instances",
	} {
		var n int
		if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

type (
	Options             = cmdb.Options
	doc                 = catalog.Doc
	pageInfo            = catalog.PageInfo
	HostTransferTarget  = collect.HostTransferTarget
	HostAgentProvision  = collect.HostAgentProvision
	HostAgentEnrollment = collect.HostAgentEnrollment
	HostSaltScanner     = collect.HostSaltScanner
	SaltHostObservation = collect.SaltHostObservation
	DeploymentHost      = cmdb.DeploymentHost
)
