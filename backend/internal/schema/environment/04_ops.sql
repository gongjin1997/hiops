-- 运维作业：脚本、作业和分到主机的任务。

-- 保存即登记。停用后编辑保存可重新登记。
CREATE TABLE ops_scripts (
 environment_id text NOT NULL REFERENCES env_environments,
 id varchar(128),
 script_name varchar(32) NOT NULL,
 script_desc text,
 type text NOT NULL CHECK (type IN ('shell','python')),
 file_id text NOT NULL,
 platform_file boolean NOT NULL DEFAULT false,
 file_scope text GENERATED ALWAYS AS (CASE WHEN platform_file THEN '' ELSE environment_id END) STORED,
 FOREIGN KEY (file_scope,file_id) REFERENCES artifact_files(scope,id),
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
 CHECK (script_status <> 'approved' OR lower(sha256) ~ '^[0-9a-f]{64}$'),
 PRIMARY KEY (environment_id, id)
);
CREATE INDEX ON ops_scripts (environment_id, script_name, id);
CREATE INDEX ON ops_scripts (environment_id, lower(sha256)) WHERE script_status='approved';

-- 登记时确认的摘要和当前文件分开核对。列表、计划、签名均不读取正文。
CREATE VIEW ops_script_sources AS
 SELECT s.*, f.size_bytes, f.sha256 AS file_digest, f.text_nonblank
 FROM ops_scripts s JOIN artifact_files f ON f.id=s.file_id AND f.scope=s.file_scope
 WHERE f.published_at IS NOT NULL AND f.retired_at IS NULL;

-- 脚本目录的版本号，节点按它判断要不要同步。
CREATE TABLE ops_script_registry_meta (
 environment_id text NOT NULL REFERENCES env_environments,
 revision bigint NOT NULL DEFAULT 1,
 updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (environment_id)
);

-- 每台节点同步到了哪个版本。
CREATE TABLE ops_node_script_sync (
 environment_id text NOT NULL REFERENCES env_environments,
 node_id text,
 node_name text NOT NULL DEFAULT '',
 synced_revision bigint NOT NULL DEFAULT 0,
 synced_digests jsonb NOT NULL DEFAULT '[]',
 synced_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (environment_id, node_id)
);
CREATE INDEX ON ops_node_script_sync (environment_id, node_name);

-- 一次派发对应一份作业。执行内核派发时，run_id 指向所属运行。
CREATE TABLE ops_jobs (
 environment_id text NOT NULL REFERENCES env_environments,
 id text,
 name text NOT NULL,
 kind text NOT NULL CHECK (kind IN ('sendfile','pushfile','runscript','check')),
 status text NOT NULL DEFAULT 'running' CHECK (status IN ('running','success','fail')),
 run_id text CHECK (run_id <> ''),
 requester text NOT NULL,
 request_key text,
 fingerprint text NOT NULL,
 parameters jsonb NOT NULL CHECK ((kind='check') = (parameters ? 'serviceCheck')),
 file_id text,
 file_scope text,
 CHECK ((file_id IS NULL AND file_scope IS NULL AND kind<>'sendfile') OR
        (file_id IS NOT NULL AND file_scope IS NOT NULL AND file_scope IN ('',environment_id) AND kind='sendfile' AND digest IS NOT NULL AND size_bytes IS NOT NULL)),
 FOREIGN KEY (file_scope,file_id) REFERENCES artifact_files(scope,id),
 digest text,
 size_bytes bigint,
 started_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 deadline timestamptz NOT NULL,
 finished_at timestamptz,
 UNIQUE (environment_id, requester, request_key),
 PRIMARY KEY (environment_id, id)
);
CREATE INDEX ON ops_jobs (environment_id, run_id) WHERE run_id IS NOT NULL;
CREATE INDEX ON ops_jobs (environment_id, started_at DESC) WHERE run_id IS NULL;
CREATE INDEX ON ops_jobs (environment_id, deadline, id) WHERE status='running';

-- 作业的日志。
CREATE TABLE ops_job_logs (
 environment_id text NOT NULL REFERENCES env_environments,
 id text,
 job text NOT NULL,
 running_log text,
 created_date timestamp,
 created_by text,
 PRIMARY KEY (environment_id, id),
 FOREIGN KEY (environment_id, job) REFERENCES ops_jobs ON DELETE CASCADE
);
CREATE INDEX ON ops_job_logs (environment_id, created_date, id);
CREATE INDEX ON ops_job_logs (environment_id, job, created_date, id);

CREATE TABLE ops_job_targets (
 environment_id text NOT NULL REFERENCES env_environments,
 id text,
 job text NOT NULL,
 node_id text NOT NULL,
 node_name text NOT NULL,
 address text NOT NULL,
 credential_hash text NOT NULL,
 status text NOT NULL CHECK (status IN ('queued','running','success','fail','canceled')),
 lease_hash text,
 receipt jsonb,
 finished_at timestamptz,
 cancel_requested_at timestamptz,
 UNIQUE (environment_id, job, node_id),
 PRIMARY KEY (environment_id, id),
 FOREIGN KEY (environment_id, job) REFERENCES ops_jobs ON DELETE CASCADE
);
CREATE INDEX ON ops_job_targets (environment_id, node_id, status, id);
CREATE INDEX ON ops_job_targets (environment_id, job) WHERE status IN ('queued','running');
