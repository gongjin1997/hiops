package upgrade

import (
	"hiops/internal/store"
)

const PlatformUpgradeSchema = `
CREATE TABLE ` + store.BootstrapTablePrefix + `platform_upgrades (
 seq bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 id text NOT NULL UNIQUE,
 version text NOT NULL,
 schema_version integer NOT NULL CHECK(schema_version>0),
 bundle_digest text NOT NULL CHECK(length(bundle_digest)=64),
 binary_digest text NOT NULL CHECK(length(binary_digest)=64),
 requested_by text NOT NULL REFERENCES users(id),
 confirmed_by text REFERENCES users(id),
 retry_of text REFERENCES ` + store.BootstrapTablePrefix + `platform_upgrades(id),
 status text NOT NULL CHECK(status IN ('waiting','queued','running','success','fail')),
 stage text NOT NULL CHECK(stage IN ('manualConfirm','install','end')),
 message text NOT NULL,
 installation_id text REFERENCES ` + store.BootstrapTablePrefix + `platform_installs(id),
 run_started_at timestamptz,
 run_token text,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 finished_at timestamptz,
 CHECK ((status IN ('success','fail'))=(finished_at IS NOT NULL)),
 CHECK ((status='success')=(installation_id IS NOT NULL)),
 CHECK ((status='running')=(run_token IS NOT NULL))
);
CREATE UNIQUE INDEX ` + store.BootstrapTablePrefix + `platform_one_upgrade ON ` + store.BootstrapTablePrefix + `platform_upgrades((true)) WHERE status IN ('waiting','queued','running');
CREATE INDEX ` + store.BootstrapTablePrefix + `platform_upgrades_version ON ` + store.BootstrapTablePrefix + `platform_upgrades(status,seq DESC);
CREATE TABLE ` + store.BootstrapTablePrefix + `platform_upgrade_events (
 seq bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 upgrade_id text NOT NULL REFERENCES ` + store.BootstrapTablePrefix + `platform_upgrades(id) ON DELETE CASCADE,
 stage text NOT NULL,
 status text NOT NULL,
 actor text NOT NULL,
 message text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX ` + store.BootstrapTablePrefix + `platform_upgrade_events_attempt ON ` + store.BootstrapTablePrefix + `platform_upgrade_events(upgrade_id,seq);
`
