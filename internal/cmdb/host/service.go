package host

import (
	"net/http"

	"hiops/internal/cmdb/catalog"
)

// NativeService serves the /api/v1 host asset routes.
type NativeService struct {
	*catalog.NativeConfig
}

// RegisterHostAssetRoutes mounts the host asset routes.
func RegisterHostAssetRoutes(cfg *catalog.NativeConfig, mux *http.ServeMux) {
	(&NativeService{NativeConfig: cfg}).registerHostAssetRoutes(mux)
}
