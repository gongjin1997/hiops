package parameter

import (
	_ "embed"
)

//go:embed service_parameter_import_work.sql
var ParameterImportWorkSchema string
