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

-- 一次派发对应一份作业。执行内核派发时，run_id 指向所属运行。
CREATE TABLE ops_jobs (
 id text PRIMARY KEY,
 app_id text NOT NULL,
 name text NOT NULL,
 kind text NOT NULL CHECK (kind IN ('sendfile','pushfile','runscript')),
 status text NOT NULL DEFAULT 'running' CHECK (status IN ('running','success','fail')),
 run_id text CHECK (run_id <> ''),
 requester text NOT NULL,
 request_key text,
 fingerprint text NOT NULL,
 parameters jsonb NOT NULL,
 payload bytea,
 digest text,
 size_bytes bigint,
 started_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 deadline timestamptz NOT NULL,
 finished_at timestamptz,
 UNIQUE (requester, request_key)
);
CREATE INDEX ON ops_jobs (run_id) WHERE run_id IS NOT NULL;
CREATE INDEX ON ops_jobs (started_at DESC) WHERE run_id IS NULL;
CREATE INDEX ON ops_jobs (deadline, id) WHERE status='running';

-- 作业的日志。
CREATE TABLE ops_job_logs (
 id text PRIMARY KEY,
 job text NOT NULL REFERENCES ops_jobs ON DELETE CASCADE,
 running_log text,
 created_date timestamp,
 created_by text
);
CREATE INDEX ON ops_job_logs (created_date, id);
CREATE INDEX ON ops_job_logs (job, created_date, id);

CREATE TABLE ops_job_targets (
 id text PRIMARY KEY,
 job text NOT NULL REFERENCES ops_jobs ON DELETE CASCADE,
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
CREATE INDEX ON ops_job_targets (node_id, status, id);
CREATE INDEX ON ops_job_targets (job) WHERE status IN ('queued','running');
