package saltjob

import (
	"hiops/internal/store"
)

// Version 92 is per environment. Receipts retain the identities accepted at
// submission even if the source registration is later revoked.
const saltFileSchema = `CREATE TABLE ` + store.BootstrapTablePrefix + `salt_file_rules (
 app_id text NOT NULL, asset_id text NOT NULL, source text NOT NULL, destination text NOT NULL, sha256 text NOT NULL,
 grant_id uuid NOT NULL, master_revision bigint NOT NULL, rule_version uuid NOT NULL DEFAULT gen_random_uuid(),
 actor text NOT NULL, updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(app_id,asset_id,source,destination), UNIQUE(rule_version),
 FOREIGN KEY(app_id,asset_id) REFERENCES ` + store.BootstrapTablePrefix + `salt_minion_bindings(app_id,asset_id) ON DELETE CASCADE
);
CREATE TABLE ` + store.BootstrapTablePrefix + `salt_file_jobs (
 id text PRIMARY KEY, app_id text NOT NULL, actor text NOT NULL, source text NOT NULL, destination text NOT NULL,
 request_key text, fingerprint text NOT NULL, created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 deadline timestamptz NOT NULL DEFAULT (clock_timestamp() + interval '10 minutes'), UNIQUE(app_id,actor,request_key)
);
CREATE TABLE ` + store.BootstrapTablePrefix + `salt_file_targets (
 job text NOT NULL REFERENCES ` + store.BootstrapTablePrefix + `salt_file_jobs(id) ON DELETE CASCADE, ordinal integer NOT NULL,
 asset_id text NOT NULL, host_name text NOT NULL, host_ip text NOT NULL, master_id bigint NOT NULL,
 grant_id uuid NOT NULL, master_revision bigint NOT NULL, minion_id text NOT NULL, sha256 text NOT NULL, rule_version uuid NOT NULL,
 state text NOT NULL DEFAULT 'ready' CHECK(state IN ('ready','submitting','accepted','checking','succeeded','failed','unknown')),
 upstream_jid text, upstream_proof text, claim_id text, reason text NOT NULL DEFAULT '',
 next_attempt timestamptz NOT NULL DEFAULT clock_timestamp(), updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(job,ordinal), UNIQUE(job,asset_id), UNIQUE(job,host_name)
);
CREATE INDEX ` + store.BootstrapTablePrefix + `salt_file_due ON ` + store.BootstrapTablePrefix + `salt_file_targets(next_attempt,job,ordinal)
 WHERE state IN ('ready','submitting','accepted','checking');
CREATE INDEX ` + store.BootstrapTablePrefix + `salt_file_asset_pending ON ` + store.BootstrapTablePrefix + `salt_file_targets(asset_id,job)
 WHERE state IN ('ready','submitting','accepted','checking');
CREATE INDEX ` + store.BootstrapTablePrefix + `salt_file_target_history ON ` + store.BootstrapTablePrefix + `salt_file_targets(asset_id,grant_id,master_revision,updated_at DESC,job DESC);`

const saltFileCreateParentsSchema = `ALTER TABLE ` + store.BootstrapTablePrefix + `salt_file_jobs ADD COLUMN make_dirs boolean NOT NULL DEFAULT false;
CREATE TABLE ` + store.BootstrapTablePrefix + `salt_file_backups (
 app_id text NOT NULL, asset_id text NOT NULL, version_path text NOT NULL, original_path text NOT NULL,
 grant_id uuid NOT NULL, master_revision bigint NOT NULL, rule_version uuid NOT NULL, actor text NOT NULL,
 source_sha256 text NOT NULL CHECK (source_sha256 ~ '^[a-f0-9]{64}$'), claim_id text NOT NULL,
 state text NOT NULL CHECK(state IN ('copying','succeeded','failed','unknown')),
 deadline timestamptz NOT NULL DEFAULT clock_timestamp() + interval '45 seconds',
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY (app_id,asset_id,version_path));
CREATE INDEX ` + store.BootstrapTablePrefix + `salt_file_backup_active ON ` + store.BootstrapTablePrefix + `salt_file_backups(app_id,asset_id,original_path,deadline) WHERE state='copying';
CREATE INDEX ` + store.BootstrapTablePrefix + `salt_file_backup_history ON ` + store.BootstrapTablePrefix + `salt_file_backups(app_id,asset_id,grant_id,master_revision,updated_at DESC,version_path);`

// NULL identifies pre-console jobs, including Foundation and compatibility
// requests. A console job must explicitly choose whether to back up each file.
// Keep its immutable backup name even if the rule is later replaced.
const ManagedFileJobSchema = `ALTER TABLE node_salt_file_jobs ADD COLUMN managed_backup boolean;
ALTER TABLE node_salt_file_targets ADD COLUMN backup_path text;`
