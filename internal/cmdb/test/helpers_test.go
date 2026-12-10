package cmdb_test

import (
	"hiops/internal/cmdb"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/host"
)

const (
	Prefix                   = cmdb.Prefix
	Schema                   = cmdb.Schema
	InventoryRetentionSchema = cmdb.InventoryRetentionSchema
	RolePath                 = cmdb.RolePath
	HostListPath             = cmdb.HostListPath
	groups                   = cmdb.GroupsKind
	models                   = cmdb.ModelsKind
	columns                  = cmdb.ColumnsKind
	types                    = cmdb.TypesKind
	associations             = cmdb.AssociationsKind
	topology                 = cmdb.TopologyKind
	hostKind                 = cmdb.HostKind
	systemUser               = cmdb.SystemUserKind
	systemUserHost           = cmdb.SystemUserHostKind
	processCatalog           = cmdb.ProcessCatalog
	hostProcessCatalog       = cmdb.HostProcessCatalog
	bizCatalog               = cmdb.BizCatalog
	tableViewCatalog         = cmdb.TableViewCatalog
	headerCatalog            = cmdb.HeaderCatalog
	assetMigrationFlag       = cmdb.AssetMigrationFlag
	assetScanJobCatalog      = cmdb.AssetScanJobCatalog
	cmdbAuditCatalog         = cmdb.AuditCatalog
	nodeAssetInventory       = cmdb.NodeAssetInventoryKind
	deploymentHostAssetKind  = cmdb.DeploymentHostAsset
	deploymentHostJobKind    = cmdb.DeploymentHostJob
)

var (
	Register               = cmdb.Register
	IsRead                 = cmdb.IsRead
	RequiresAdmin          = cmdb.RequiresAdmin
	IsBusinessError        = cmdb.IsBusinessError
	defaultHostHeaders     = cmdb.DefaultHostHeaders
	workbookColumns        = cmdb.WorkbookColumns
	compoundMagic          = cmdb.CompoundMagic
	RecordNodeInventory    = cmdb.RecordNodeInventory
	ProjectNodeInventory   = cmdb.ProjectNodeInventory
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
	readHosts              = host.ReadHosts
	saveManagedHost        = host.SaveManagedHost
)

type (
	Options             = cmdb.Options
	doc                 = catalog.Doc
	pageInfo            = catalog.PageInfo
	HostTransferTarget  = cmdb.HostTransferTarget
	HostAgentProvision  = cmdb.HostAgentProvision
	HostAgentEnrollment = cmdb.HostAgentEnrollment
	HostSaltScanner     = cmdb.HostSaltScanner
	SaltHostObservation = cmdb.SaltHostObservation
	DeploymentHost      = cmdb.DeploymentHost
)
