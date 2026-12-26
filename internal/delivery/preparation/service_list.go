package preparation

import (
	_ "embed"

	"hiops/internal/httpx"
)

//go:embed service_list.sql
var CatalogSchema string

const CatalogPrefix = httpx.LegacyPrefix + "/model/api/deploy/service/list"
