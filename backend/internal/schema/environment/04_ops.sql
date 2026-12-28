-- 运维作业：脚本、作业和分到主机的任务。

-- 保存即登记。停用后编辑保存可重新登记。
CREATE TABLE ops_scripts (
 id varchar(128) PRIMARY KEY,
 script_name varchar(32) NOT NULL,
 script_desc text,
 appid varchar(100) NOT NULL,
 type varchar(32),
 content text,
 script_status varchar(32) NOT NULL CHECK (script_status IN ('approved','revoked')),
 grade varchar(32),
 created_date timestamp(6),
 created_by varchar(32),
 last_updated_by varchar(32),
 last_updated_date timestamp(6),
 sha256 text NOT NULL DEFAULT '',
 execute_user text NOT NULL DEFAULT '',
 param_rules jsonb NOT NULL DEFAULT '{}',
 approved_by text NOT NULL DEFAULT '',
 approved_at timestamptz,
 revoked_by text NOT NULL DEFAULT '',
 revoked_at timestamptz,
 revoke_comment text NOT NULL DEFAULT '',
 registry_revision bigint NOT NULL DEFAULT 1,
 CHECK (script_status <> 'approved' OR lower(sha256) ~ '^[0-9a-f]{64}$')
);
CREATE INDEX ON ops_scripts (appid, script_name, id);
CREATE INDEX ON ops_scripts (appid, lower(sha256)) WHERE script_status='approved';

-- 脚本目录的版本号，节点按它判断要不要同步。
CREATE TABLE ops_script_registry_meta (
 app_id text PRIMARY KEY,
 revision bigint NOT NULL DEFAULT 1,
 updated_at timestamptz NOT NULL DEFAULT now()
);

-- 每台节点同步到了哪个版本。
CREATE TABLE ops_node_script_sync (
 node_id text PRIMARY KEY,
 environment_id text NOT NULL DEFAULT '',
 node_name text NOT NULL DEFAULT '',
 synced_revision bigint NOT NULL DEFAULT 0,
 synced_digests jsonb NOT NULL DEFAULT '[]',
 synced_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON ops_node_script_sync (environment_id, node_name);

-- 作业。
CREATE TABLE ops_jobs (
 job_oid varchar(64) PRIMARY KEY,
 job_name varchar(128),
 appid varchar(100) NOT NULL,
 job_group varchar(64),
 status varchar(32) NOT NULL,
 content text,
 timeout integer NOT NULL,
 start_time timestamp(6),
 created_by varchar(32),
 created_date timestamp(6),
 last_updated_by varchar(50),
 last_updated_date timestamp(6),
 apply_type smallint NOT NULL,
 four_name varchar(50)
);
CREATE INDEX ON ops_jobs (appid, created_date DESC);

-- 作业的日志。
CREATE TABLE ops_job_logs (
 id text PRIMARY KEY,
 job_oid text NOT NULL REFERENCES ops_jobs ON DELETE CASCADE,
 running_log text,
 created_date timestamp,
 created_by text
);
CREATE INDEX ON ops_job_logs (created_date, id);
CREATE INDEX ON ops_job_logs (job_oid, created_date, id);

-- 交给节点执行的一份工作。
CREATE TABLE ops_basic_jobs (
 job text PRIMARY KEY REFERENCES ops_jobs ON DELETE CASCADE,
 kind text NOT NULL CHECK (kind IN ('sendfile','pushfile','runscript')),
 parameters jsonb NOT NULL,
 payload bytea,
 digest text,
 size_bytes bigint,
 requester text NOT NULL,
 request_key text,
 fingerprint text NOT NULL,
 deadline timestamptz NOT NULL,
 UNIQUE (requester, request_key)
);

-- 这份工作在每台节点上的结果。
CREATE TABLE ops_basic_targets (
 id text PRIMARY KEY,
 job text NOT NULL REFERENCES ops_basic_jobs ON DELETE CASCADE,
 node_id text NOT NULL,
 node_name text NOT NULL,
 address text NOT NULL,
 credential_hash text NOT NULL,
 status text NOT NULL CHECK (status IN ('queued','running','success','fail','canceled')),
 lease_hash text,
 receipt jsonb,
 finished_at timestamptz,
 cancel_requested_at timestamptz,
 UNIQUE (job, node_id)
);
CREATE INDEX ON ops_basic_targets (node_id, status, id);
CREATE INDEX ON ops_basic_targets (job) WHERE status IN ('queued','running');
