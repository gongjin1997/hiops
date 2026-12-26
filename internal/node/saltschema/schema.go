// Package saltschema 只有已下线的 Salt 通道的迁移语句：当年怎么建的表，最后怎么删掉。
//
// 建表语句按内容校验，改一个字符新库就装不上，所以原样留着；迁移 200 把它们建的东西删掉。
package saltschema

import "hiops/internal/store"

// MasterConfig 对应迁移 57。
const MasterConfig = `CREATE TABLE ` + store.BootstrapTablePrefix + `master_configs(
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,endpoint text NOT NULL,address inet NOT NULL,username text NOT NULL,secret bytea NOT NULL,
 properties jsonb NOT NULL CHECK(jsonb_typeof(properties)='object'),state text NOT NULL DEFAULT 'fail',running text NOT NULL DEFAULT 'fail',
 revision bigint NOT NULL DEFAULT 1,creator text NOT NULL,updater text NOT NULL,created timestamptz NOT NULL DEFAULT now(),updated timestamptz NOT NULL DEFAULT now(),
 UNIQUE(endpoint,address));
CREATE INDEX ` + store.BootstrapTablePrefix + `master_address ON ` + store.BootstrapTablePrefix + `master_configs(address);`

// MinionBinding 对应迁移 91。
const MinionBinding = `CREATE TABLE ` + store.BootstrapTablePrefix + `salt_minion_bindings (
 app_id text NOT NULL, asset_id text NOT NULL, host_name text NOT NULL, host_ip text NOT NULL,
 master_id bigint NOT NULL REFERENCES ` + store.BootstrapTablePrefix + `master_configs(id) ON DELETE CASCADE, minion_id text NOT NULL,
 grant_id uuid NOT NULL DEFAULT gen_random_uuid(), actor text NOT NULL, updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(app_id,asset_id), UNIQUE(app_id,master_id,minion_id), UNIQUE(grant_id));
CREATE INDEX ` + store.BootstrapTablePrefix + `salt_minion_bindings_master ON ` + store.BootstrapTablePrefix + `salt_minion_bindings(master_id);`

// File 对应迁移 92。
const File = `CREATE TABLE ` + store.BootstrapTablePrefix + `salt_file_rules (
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

// FileParents 对应迁移 93。
const FileParents = `ALTER TABLE ` + store.BootstrapTablePrefix + `salt_file_jobs ADD COLUMN make_dirs boolean NOT NULL DEFAULT false;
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

const BasicJob = `ALTER TABLE ` + store.BootstrapTablePrefix + `basic_targets
 ADD COLUMN transport text NOT NULL DEFAULT 'agent',
 ALTER COLUMN node_id DROP NOT NULL,
 ALTER COLUMN credential_hash DROP NOT NULL,
 ADD CONSTRAINT ` + store.BootstrapTablePrefix + `basic_target_transport_identity CHECK (
  (transport='agent' AND node_id IS NOT NULL AND credential_hash IS NOT NULL) OR
  (transport='salt' AND node_id IS NULL AND credential_hash IS NULL AND lease_hash IS NULL));
CREATE TABLE ` + store.BootstrapTablePrefix + `basic_salt_targets (
 target text PRIMARY KEY REFERENCES ` + store.BootstrapTablePrefix + `basic_targets(id) ON DELETE CASCADE,
 app_id text NOT NULL,
 asset_id text NOT NULL,
 grant_id uuid NOT NULL,
 master_id bigint NOT NULL,
 master_revision bigint NOT NULL,
 minion_id text NOT NULL,
 rule_version uuid NOT NULL,
 source text NOT NULL,
 destination text NOT NULL,
 sha256 text NOT NULL CHECK (sha256 ~ '^[a-f0-9]{64}$'),
 backup_path text,
 salt_job text UNIQUE REFERENCES ` + store.BootstrapTablePrefix + `salt_file_jobs(id),
 phase text NOT NULL DEFAULT 'queued' CHECK (phase IN ('queued','backup','delivery','attributes','finished')),
 attributes_started boolean NOT NULL DEFAULT false,
 attributes_step text NOT NULL DEFAULT 'owner' CHECK (attributes_step IN ('owner','mode')),
 effective_owner text,
 effective_group text,
 claim_id text,
 claim_until timestamptz,
 next_attempt timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE UNIQUE INDEX ` + store.BootstrapTablePrefix + `basic_salt_backup_version ON ` + store.BootstrapTablePrefix + `basic_salt_targets(app_id,asset_id,backup_path)
 WHERE backup_path IS NOT NULL;
CREATE INDEX ` + store.BootstrapTablePrefix + `basic_salt_due ON ` + store.BootstrapTablePrefix + `basic_salt_targets(app_id,next_attempt,target) WHERE phase<>'finished';
INSERT INTO sys_data_dictionary_t(dic_code,dic_name,dic_parent_code,dic_order_num,created_by,last_updated_by)
 SELECT mode,label,'filePermission',100,'installation','installation'
 FROM (VALUES('0600','-rw-------'),('0640','-rw-r-----'),('0644','-rw-r--r--')) AS modes(mode,label)
 WHERE EXISTS(SELECT 1 FROM sys_data_dictionary_t WHERE dic_code='filePermission')
 ON CONFLICT(dic_code) DO NOTHING;`

// BasicOps 对应迁移 96。
const BasicOps = `CREATE TABLE ` + store.BootstrapTablePrefix + `basic_salt_ops (
 target text PRIMARY KEY REFERENCES ` + store.BootstrapTablePrefix + `basic_targets(id) ON DELETE CASCADE,
 app_id text NOT NULL,
 kind text NOT NULL CHECK (kind IN ('runscript','pushfile')),
 asset_id text NOT NULL,
 grant_id uuid NOT NULL,
 master_id bigint NOT NULL,
 master_revision bigint NOT NULL,
 minion_id text NOT NULL,
 script_digest text,
 source_path text,
 phase text NOT NULL DEFAULT 'queued' CHECK (phase IN ('queued','submitting','running','finished')),
 salt_jid text,
 salt_proof text,
 claim_id text,
 claim_until timestamptz,
 next_attempt timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX ` + store.BootstrapTablePrefix + `basic_salt_ops_due ON ` + store.BootstrapTablePrefix + `basic_salt_ops(app_id,next_attempt,target) WHERE phase<>'finished';
CREATE TABLE ` + store.BootstrapTablePrefix + `salt_op_jobs (
 id text PRIMARY KEY CHECK (id ~ '^[a-f0-9]{32}$'),
 app_id text NOT NULL,
 actor text NOT NULL,
 function text NOT NULL CHECK (function IN ('cmd.script','cp.push')),
 source text NOT NULL,
 digest text,
 args text NOT NULL DEFAULT '',
 request_key text,
 fingerprint text NOT NULL CHECK (fingerprint ~ '^[a-f0-9]{64}$'),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 deadline timestamptz NOT NULL DEFAULT clock_timestamp()+interval '10 minutes',
 UNIQUE(app_id,actor,request_key)
);
CREATE TABLE ` + store.BootstrapTablePrefix + `salt_op_targets (
 job text NOT NULL REFERENCES ` + store.BootstrapTablePrefix + `salt_op_jobs(id) ON DELETE CASCADE,
 ordinal integer NOT NULL CHECK (ordinal>=0),
 asset_id text NOT NULL,
 host_name text NOT NULL,
 host_ip text NOT NULL,
 master_id bigint NOT NULL,
 grant_id uuid NOT NULL,
 master_revision bigint NOT NULL,
 minion_id text NOT NULL,
 state text NOT NULL DEFAULT 'ready' CHECK (state IN ('ready','submitting','accepted','succeeded','failed','unknown')),
 salt_jid text,
 salt_proof text,
 pid integer NOT NULL DEFAULT 0,
 retcode integer,
 stdout text NOT NULL DEFAULT '',
 stderr text NOT NULL DEFAULT '',
 reason text NOT NULL DEFAULT '',
 claim_id text,
 next_attempt timestamptz NOT NULL DEFAULT clock_timestamp(),
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(job,ordinal),
 UNIQUE(job,asset_id)
);
CREATE INDEX ` + store.BootstrapTablePrefix + `salt_op_targets_due ON ` + store.BootstrapTablePrefix + `salt_op_targets(next_attempt,job,ordinal)
 WHERE state IN ('ready','submitting','accepted');`

// ManagedFileJob 对应迁移 196。
const ManagedFileJob = `ALTER TABLE node_salt_file_jobs ADD COLUMN managed_backup boolean;
ALTER TABLE node_salt_file_targets ADD COLUMN backup_path text;`

// Drop 对应迁移 200。10 张表只给 Salt 用，连同里面的主控密码一起删掉。作业记录留着：
// 没做完的 Salt 作业没有节点来领，到期后由通用的超时处理记为失败。
// 那些行的节点编号是空的，新的约束只要求节点编号、凭据和租约要么都有要么都没有。
const Drop = `DROP TABLE node_basic_salt_ops,node_basic_salt_targets,node_salt_file_backups,node_salt_file_jobs,node_salt_file_rules,
 node_salt_file_targets,node_salt_masters,node_salt_minion_bindings,node_salt_op_jobs,node_salt_op_targets;
ALTER TABLE ops_basic_targets DROP COLUMN transport,
 ADD CONSTRAINT basic_target_node_identity CHECK((node_id IS NULL)=(credential_hash IS NULL) AND (node_id IS NOT NULL OR lease_hash IS NULL));
ALTER TABLE ops_task_logs DROP COLUMN salt_job_oid;
UPDATE config_dictionaries SET ext_value4='0102' WHERE namespace='platform' AND parent_code='serviceType' AND ext_value4='0103';
DELETE FROM config_dictionaries WHERE namespace='platform' AND parent_code='serviceType' AND code='0103';`

// DropShared 对应迁移 201：各处还存着的 Salt 权限，和“把受管文件迁走”这类做不了的升级待办。
// 令牌的范围只有这一项时不动，清空就等于不限范围。
const DropShared = `DELETE FROM iam_role_permissions WHERE permission='node.salt:write';
UPDATE iam_policies SET deny_permissions=deny_permissions-'node.salt:write' WHERE deny_permissions ? 'node.salt:write';
UPDATE iam_tokens SET scope_permissions=scope_permissions-'node.salt:write'
 WHERE scope_permissions ? 'node.salt:write' AND jsonb_array_length(scope_permissions)>1;
DELETE FROM upgrade_leftovers WHERE category='salt_file_move_required';`
