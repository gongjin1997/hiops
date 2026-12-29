-- 平台自己的升级。

-- 装过的平台程序。
CREATE TABLE upgrade_platform_installs (
 seq bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 id text NOT NULL UNIQUE,
 digest text NOT NULL CHECK (digest ~ '^[0-9a-f]{64}$'),
 schema_version integer NOT NULL CHECK (schema_version>0),
 product_version text NOT NULL DEFAULT '',
 registered timestamptz NOT NULL DEFAULT clock_timestamp(),
 hidden boolean NOT NULL DEFAULT false
);
CREATE INDEX ON upgrade_platform_installs (digest,schema_version,seq DESC);

-- 一次升级。
CREATE TABLE upgrade_records (
 seq bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 id text NOT NULL UNIQUE,
 version text NOT NULL,
 schema_version integer NOT NULL CHECK (schema_version > 0),
 bundle_digest text NOT NULL CHECK (length(bundle_digest) = 64),
 binary_digest text NOT NULL CHECK (length(binary_digest) = 64),
 requested_by text NOT NULL REFERENCES iam_users,
 confirmed_by text REFERENCES iam_users,
 retry_of text REFERENCES upgrade_records(id),
 status text NOT NULL CHECK (status IN ('waiting','queued','running','success','fail','canceled')),
 stage text NOT NULL CHECK (stage IN ('manualConfirm','install','end')),
 message text NOT NULL,
 installation_id text UNIQUE REFERENCES upgrade_platform_installs(id),
 run_started_at timestamptz,
 run_token text,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 finished_at timestamptz,
 CHECK ((status IN ('success','fail','canceled')) = (finished_at IS NOT NULL)),
 CHECK (status <> 'canceled' OR (stage = 'end' AND run_started_at IS NULL AND confirmed_by IS NULL)),
 CHECK ((status = 'success') = (installation_id IS NOT NULL)),
 CHECK ((status = 'running') = (run_token IS NOT NULL))
);
CREATE UNIQUE INDEX ON upgrade_records ((true)) WHERE status IN ('waiting','queued','running');
CREATE INDEX ON upgrade_records (status, seq DESC);

-- 升级过程的事件。
CREATE TABLE upgrade_events (
 seq bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 upgrade_id text NOT NULL REFERENCES upgrade_records(id) ON DELETE CASCADE,
 stage text NOT NULL,
 status text NOT NULL,
 actor text NOT NULL,
 message text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX ON upgrade_events (upgrade_id, seq);
