-- 软件发布，以及对发布装上的服务做启停。

-- 一次发布。
CREATE TABLE release_records (
 id text PRIMARY KEY,
 environment_id text NOT NULL REFERENCES env_environments,
 name text NOT NULL,
 application text NOT NULL,
 artifact_id text NOT NULL,
 artifact_name text NOT NULL,
 artifact_version text NOT NULL,
 artifact_filename text NOT NULL,
 artifact_sha256 text NOT NULL,
 artifact_size bigint NOT NULL CHECK (artifact_size > 0),
 config_version_id text NOT NULL CHECK (config_version_id <> ''),
 config_sha256 text NOT NULL CHECK (config_sha256 ~ '^[0-9a-f]{64}$'),
 status text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued','running','succeeded','failed','cancelled')),
 operation text NOT NULL DEFAULT 'deploy' CHECK (operation IN ('deploy','retry','rollback')),
 source_release_id text REFERENCES release_records,
 requested_by text NOT NULL,
 idempotency_key text,
 request_hash text NOT NULL DEFAULT '',
 cancel_requested boolean NOT NULL DEFAULT false,
 started_at timestamptz,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 package_format text NOT NULL DEFAULT '' CHECK (package_format IN ('','executable','elasticsearch-tar','generic-tar')),
 max_concurrent_downloads integer NOT NULL DEFAULT 0 CHECK (max_concurrent_downloads >= 0),
 max_concurrent_installs integer NOT NULL DEFAULT 0 CHECK (max_concurrent_installs >= 0),
 flow_run_id text
);
CREATE INDEX ON release_records (environment_id, created_at DESC, id DESC);
CREATE INDEX ON release_records (environment_id, started_at DESC, id DESC) WHERE started_at IS NOT NULL;
CREATE INDEX ON release_records (environment_id, application, updated_at DESC, id DESC) WHERE status='succeeded';
CREATE UNIQUE INDEX ON release_records (environment_id, requested_by, idempotency_key) WHERE idempotency_key IS NOT NULL;
CREATE UNIQUE INDEX ON release_records (environment_id, id);

-- 发布在每台节点上的任务。
CREATE TABLE release_tasks (
 id text PRIMARY KEY,
 release_id text NOT NULL REFERENCES release_records,
 node_id text NOT NULL REFERENCES node_agents,
 node_name text NOT NULL,
 queue_seq bigint GENERATED ALWAYS AS IDENTITY UNIQUE,
 status text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued','running','succeeded','failed','cancelled')),
 attempt integer NOT NULL DEFAULT 0 CHECK (attempt >= 0),
 progress integer NOT NULL DEFAULT 0 CHECK (progress BETWEEN 0 AND 100),
 message text NOT NULL DEFAULT '',
 lease_hash text,
 lease_until timestamptz,
 attempt_deadline timestamptz,
 expires_at timestamptz NOT NULL DEFAULT clock_timestamp() + interval '45 minutes',
 available_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 previous_release_id text REFERENCES release_records,
 expected_task_id text REFERENCES release_tasks,
 result_uncertain boolean NOT NULL DEFAULT false,
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 UNIQUE (release_id, node_id)
);
CREATE INDEX ON release_tasks (lease_until) WHERE status = 'running';
CREATE INDEX ON release_tasks (node_id, queue_seq) WHERE status IN ('queued','running');
CREATE UNIQUE INDEX ON release_tasks (node_id) WHERE status = 'running';
CREATE INDEX ON release_tasks (expires_at) WHERE status = 'queued';

CREATE INDEX ON release_tasks (release_id) WHERE result_uncertain;

-- 共用展示状态，不改写调度状态。仅投影列表、详情和编排需要的发布元数据。
CREATE VIEW release_activity AS
 SELECT r.id,r.environment_id,r.name,r.application,r.artifact_id,r.artifact_name,r.artifact_version,
        r.config_version_id,r.operation,r.source_release_id,r.requested_by,r.cancel_requested,
        r.started_at,r.created_at,r.updated_at,r.package_format,r.max_concurrent_downloads,
        r.max_concurrent_installs,r.flow_run_id,
        CASE WHEN r.status IN ('queued','running') AND EXISTS (
          SELECT FROM release_tasks t WHERE t.release_id=r.id AND t.result_uncertain
        ) THEN 'unconfirmed' ELSE r.status END AS status
 FROM release_records r;

-- 节点交回的回执摘要。
CREATE TABLE release_receipts (
 task_id text REFERENCES release_tasks,
 attempt integer,
 receipt_hash text,
 PRIMARY KEY (task_id, attempt, receipt_hash)
);

-- 发布过程的事件。
CREATE TABLE release_events (
 seq bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 release_id text NOT NULL REFERENCES release_records,
 task_id text REFERENCES release_tasks,
 node_id text,
 kind text NOT NULL,
 status text NOT NULL,
 progress integer NOT NULL DEFAULT 0 CHECK (progress BETWEEN 0 AND 100),
 message text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX ON release_events (release_id, seq DESC);

-- 每台节点上现在装的是哪次发布。
CREATE TABLE release_installations (
 node_id text REFERENCES node_agents,
 application text,
 release_id text NOT NULL REFERENCES release_records,
 task_id text NOT NULL REFERENCES release_tasks,
 queue_seq bigint NOT NULL,
 PRIMARY KEY (node_id, application)
);

-- 对节点上已装服务的启动、停止、重载和状态查询。
CREATE TABLE node_service_operations (
 id text PRIMARY KEY,
 environment_id text NOT NULL REFERENCES env_environments,
 node_id text NOT NULL REFERENCES node_agents,
 application text NOT NULL,
 target_name text NOT NULL,
 target_address text NOT NULL,
 target_token_hash text NOT NULL,
 actor text NOT NULL,
 action text NOT NULL,
 status text NOT NULL CHECK (status IN ('queued','leased','succeeded','failed','unknown','expired')),
 lease_hash text,
 lease_until timestamptz,
 observed_state text,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 finished_at timestamptz,
 installed_task_id text REFERENCES release_tasks,
 installed_release_id text REFERENCES release_records,
 installed_artifact_sha256 text CHECK (installed_artifact_sha256 ~ '^[0-9a-f]{64}$'),
 installed_config_sha256 text CHECK (installed_config_sha256 ~ '^[0-9a-f]{64}$'),
 installed_package_format text CHECK (installed_package_format IN ('executable','elasticsearch-tar')),
 installed_authority text,
 request_key text,
 observed_health text CHECK (observed_health IN ('healthy','unhealthy','not-running','unknown')),
 result_reason text CHECK (result_reason IN ('installation-changed','policy-unavailable','service-unavailable','health-check-failed','action-unconfirmed')),
 receipt_hash text,
 CHECK ((installed_task_id IS NULL AND action IN ('start','stop','reload','status') AND num_nonnulls(installed_release_id,installed_artifact_sha256,installed_config_sha256,installed_package_format,installed_authority,request_key,observed_health,result_reason,receipt_hash) = 0) OR (installed_task_id IS NOT NULL AND action IN ('start','stop','restart','status') AND num_nonnulls(installed_release_id,installed_artifact_sha256,installed_config_sha256,installed_package_format,installed_authority,request_key) = 6))
);
CREATE INDEX ON node_service_operations (environment_id, node_id, application, created_at DESC, id DESC) WHERE installed_task_id IS NOT NULL;
CREATE UNIQUE INDEX ON node_service_operations (environment_id, actor, request_key) WHERE installed_task_id IS NOT NULL;
CREATE UNIQUE INDEX ON node_service_operations (node_id) WHERE status IN ('queued','leased');
CREATE INDEX ON node_service_operations (environment_id, created_at DESC, id);
