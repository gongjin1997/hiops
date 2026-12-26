package engineering

import (
	_ "embed"

	"hiops/internal/store"
)

const EngineeringTemplateQueueSchema = `CREATE TABLE ` + store.BootstrapTablePrefix + `engineering_template_work (
 project text NOT NULL REFERENCES legacy_deploy_progress(id) ON DELETE CASCADE,
 operation text NOT NULL CHECK(operation IN ('import','validate')),
 entry_key text NOT NULL, signature text NOT NULL, requested jsonb NOT NULL, actor text NOT NULL,
 state text NOT NULL CHECK(state IN ('queued','running','done','unknown')),
 lease text, expires timestamptz, result jsonb, created timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(project,operation,entry_key));
CREATE INDEX ` + store.BootstrapTablePrefix + `engineering_template_due ON ` + store.BootstrapTablePrefix + `engineering_template_work(state,expires,created);`

//go:embed template_queue_indexes.sql
var engineeringTemplateQueueIndexesSchema string
