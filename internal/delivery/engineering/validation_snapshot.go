package engineering

import (
	"hiops/internal/store"
)

// Older workers claim only queued/running. The constraint also prevents an
// older API from overwriting an accepted snapshot during a rolling upgrade.
const engineeringValidationSnapshotSchema = `
ALTER TABLE ` + store.BootstrapTablePrefix + `engineering_template_work ADD COLUMN IF NOT EXISTS validation_inputs bytea;
ALTER TABLE ` + store.BootstrapTablePrefix + `engineering_template_work DROP CONSTRAINT IF EXISTS ` + store.BootstrapTablePrefix + `engineering_template_work_state_check;
ALTER TABLE ` + store.BootstrapTablePrefix + `engineering_template_work DROP CONSTRAINT IF EXISTS ` + store.BootstrapTablePrefix + `engineering_work_input_state;
ALTER TABLE ` + store.BootstrapTablePrefix + `engineering_template_work ADD CONSTRAINT ` + store.BootstrapTablePrefix + `engineering_work_input_state CHECK (
 (state IN ('queued','running','done','unknown') AND validation_inputs IS NULL)
 OR (operation='validate' AND state IN ('snapshot_queued','snapshot_running') AND validation_inputs IS NOT NULL));
CREATE TABLE IF NOT EXISTS ` + store.BootstrapTablePrefix + `engineering_snapshot_key (
 singleton boolean PRIMARY KEY CHECK(singleton), material bytea NOT NULL CHECK(octet_length(material)=32));
INSERT INTO ` + store.BootstrapTablePrefix + `engineering_snapshot_key(singleton,material) VALUES(true,
 sha256(uuid_send(gen_random_uuid()) || uuid_send(gen_random_uuid()) || uuid_send(gen_random_uuid()))) ON CONFLICT(singleton) DO NOTHING;
`
