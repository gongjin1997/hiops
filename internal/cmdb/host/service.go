package host

import (
	"database/sql"
	"net/http"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/collect"
)

const (
	HeaderCatalog       = headerCatalog
	AssetMigrationFlag  = assetMigrationFlag
	AssetScanJobCatalog = assetScanJobCatalog
)

var (
	DefaultHostHeaders = defaultHostHeaders
	WorkbookColumns    = workbookColumns
	CompoundMagic      = compoundMagic
)

type Service = service

type NativeService struct {
	*catalog.NativeConfig
}

func RegisterHostAssetRoutes(cfg *catalog.NativeConfig, mux *http.ServeMux) {
	(&NativeService{NativeConfig: cfg}).registerHostAssetRoutes(mux)
}

type service struct {
	DB             *sql.DB
	Collector      collect.Service
	TransferTarget collect.HostTransferTarget
}
