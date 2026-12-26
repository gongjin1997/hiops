package specification

import (
	_ "embed"
)

//go:embed specification_index.sql
var SpecificationSchema string

const Table = "delivery_service_specifications"
