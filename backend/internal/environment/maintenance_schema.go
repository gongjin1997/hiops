package environment

import "hiops/internal/store"

// LegacyMaintenanceSchema is the DDL of migration 70. Nothing writes the table any more.
const LegacyMaintenanceSchema = `CREATE TABLE ` + store.BootstrapTablePrefix + `maintenance_windows (
 environment_id text NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 job text NOT NULL CHECK(job IN ('operation-log','parameter-archives')),
 last_window date NOT NULL,
 removed bigint NOT NULL DEFAULT 0,
 completed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(environment_id,job));`
