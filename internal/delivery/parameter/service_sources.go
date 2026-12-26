package parameter

import (
	"hiops/internal/store"
)

const ParameterImportSchema = `CREATE TABLE ` + store.BootstrapTablePrefix + `service_parameter_import (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 project text NOT NULL REFERENCES legacy_deploy_project(id) ON DELETE CASCADE,
 file_path text NOT NULL, version text NOT NULL, actor text NOT NULL, UNIQUE(project,file_path));`
