package preparation

import (
	_ "embed"
)

//go:embed service_list.sql
var CatalogSchema string
