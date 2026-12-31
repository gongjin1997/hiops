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
 source_release_id text,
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
 flow_run_id text,
 UNIQUE (environment_id, id),
 FOREIGN KEY (environment_id, source_release_id) REFERENCES release_records (environment_id, id)
);
CREATE INDEX ON release_records (environment_id, created_at DESC, id DESC);
CREATE INDEX ON release_records (environment_id, started_at DESC, id DESC) WHERE started_at IS NOT NULL;
CREATE INDEX ON release_records (environment_id, application, updated_at DESC, id DESC) WHERE status='succeeded';
CREATE UNIQUE INDEX ON release_records (environment_id, requested_by, idempotency_key) WHERE idempotency_key IS NOT NULL;

-- 发布在每台节点上的任务。
CREATE TABLE release_tasks (
 id text PRIMARY KEY,
 environment_id text NOT NULL,
 release_id text NOT NULL,
 node_id text NOT NULL,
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
 previous_release_id text,
 expected_task_id text,
 result_uncertain boolean NOT NULL DEFAULT false,
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 UNIQUE (release_id, node_id),
 UNIQUE (node_id, id),
 FOREIGN KEY (environment_id, release_id) REFERENCES release_records (environment_id, id),
 FOREIGN KEY (environment_id, node_id) REFERENCES node_agents (environment_id, id),
 FOREIGN KEY (previous_release_id, node_id) REFERENCES release_tasks (release_id, node_id),
 FOREIGN KEY (node_id, expected_task_id) REFERENCES release_tasks (node_id, id)
);
CREATE INDEX ON release_tasks (lease_until) WHERE status = 'running';
CREATE INDEX ON release_tasks (node_id, queue_seq) WHERE status IN ('queued','running');
CREATE UNIQUE INDEX ON release_tasks (node_id) WHERE status = 'running';
CREATE INDEX ON release_tasks (expires_at) WHERE status = 'queued';

CREATE INDEX ON release_tasks (release_id) WHERE result_uncertain;
CREATE INDEX ON release_tasks (node_id, queue_seq) INCLUDE (release_id)
 WHERE status IN ('queued','running','succeeded') OR result_uncertain;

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
 node_id text,
 FOREIGN KEY (release_id, node_id) REFERENCES release_tasks (release_id, node_id),
 kind text NOT NULL,
 status text NOT NULL,
 progress integer NOT NULL DEFAULT 0 CHECK (progress BETWEEN 0 AND 100),
 message text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX ON release_events (release_id, seq DESC);

-- 一个发布在一个节点只有一个任务。发布级事件没有节点，保留空任务编号。
CREATE VIEW release_event_log AS
 SELECT e.seq,e.release_id,t.id AS task_id,e.node_id,e.kind,e.status,e.progress,e.message,e.created_at
 FROM release_events e LEFT JOIN release_tasks t USING (release_id,node_id);

-- 每台节点上现在装的是哪次发布。
CREATE TABLE release_installations (
 node_id text,
 application text,
 task_id text NOT NULL,
 queue_seq bigint NOT NULL,
 PRIMARY KEY (node_id, application),
 FOREIGN KEY (node_id, task_id) REFERENCES release_tasks (node_id, id)
);

-- 新建、重试和回滚共用接入状态。主机维护信息由当前环境补充，维护期间仍允许执行。
CREATE VIEW release_nodes AS
 SELECT id,environment_id,host_asset_id,name,address,disabled_at,retired_at,last_seen,reported_version,
        CASE WHEN disabled_at IS NOT NULL THEN '已停用'
             WHEN retired_at IS NOT NULL THEN '已退役'
             WHEN token_hash='' THEN '未接入' ELSE '' END AS blocked_reason
 FROM node_agents;

-- 台账指针和成功任务必须一致。后续明确失败不改变已装版本，成功或结果不明则不能再认旧登记。
CREATE VIEW release_current_installations AS
 SELECT i.node_id,i.application,t.release_id,i.task_id,i.queue_seq,t.updated_at AS installed_at,
        r.environment_id,r.operation,r.package_format,r.artifact_id,r.artifact_name,r.artifact_version,
        r.artifact_sha256,r.config_version_id,r.config_sha256,
        prev.id AS previous_release_id,prev.artifact_id AS previous_artifact_id,
        prev.artifact_version AS previous_artifact_version
 FROM release_installations i
 JOIN release_tasks t ON t.id=i.task_id AND t.node_id=i.node_id
   AND t.queue_seq=i.queue_seq AND t.status='succeeded' AND NOT t.result_uncertain
 JOIN release_records r ON r.id=t.release_id AND r.environment_id=t.environment_id AND r.application=i.application
 LEFT JOIN release_records prev ON prev.id=t.previous_release_id AND prev.environment_id=r.environment_id
    AND prev.application=i.application AND EXISTS (
      SELECT FROM release_tasks prior WHERE prior.release_id=prev.id AND prior.node_id=i.node_id
        AND prior.status='succeeded' AND NOT prior.result_uncertain AND prior.queue_seq<i.queue_seq
    )
 WHERE NOT EXISTS (
   SELECT FROM release_tasks q JOIN release_records qr ON qr.id=q.release_id
    WHERE q.node_id=i.node_id AND q.queue_seq>i.queue_seq AND qr.environment_id=r.environment_id
      AND qr.application=i.application AND (q.status='succeeded' OR q.result_uncertain)
 );

-- 不改写历史回执。仅在原发布结束后核对是否有更新的同应用任务，以及回滚所需的两次安装凭据。
CREATE VIEW release_task_options AS
 SELECT t.id,t.release_id,t.node_id,t.node_name,t.queue_seq,t.status,t.attempt,t.progress,t.message,
        t.result_uncertain,t.updated_at,i.previous_release_id,r.environment_id,
        CASE WHEN n.retired_at IS NULL THEN n.host_asset_id END AS host_asset_id,
        coalesce(n.name,t.node_name) AS current_name,
        i.previous_artifact_version AS rollback_version,
        CASE WHEN r.status IN ('succeeded','failed','cancelled') THEN
          CASE WHEN t.status IN ('failed','cancelled') THEN 'retry' WHEN t.status='succeeded' THEN 'rollback' END
        END AS operation,
        CASE WHEN n.id IS NULL THEN '节点不存在'
             WHEN n.blocked_reason<>'' THEN n.blocked_reason
             WHEN r.status NOT IN ('succeeded','failed','cancelled') THEN ''
             WHEN t.status='succeeded' AND i.task_id IS NULL THEN '无法确认这是节点当前安装的版本'
             WHEN EXISTS (
               SELECT FROM release_tasks q JOIN release_records qr ON qr.id=q.release_id
               WHERE q.node_id=t.node_id AND q.queue_seq>t.queue_seq
                 AND qr.environment_id=r.environment_id AND qr.application=r.application
                 AND (q.status IN ('queued','running','succeeded') OR q.result_uncertain)
             ) THEN '节点已有更新的同应用发布'
             WHEN t.status='succeeded' AND i.previous_release_id IS NULL THEN '缺少可回滚的上一版本'
             ELSE '' END AS blocked_reason
 FROM release_tasks t
 JOIN release_records r ON r.id=t.release_id
 LEFT JOIN release_nodes n ON n.environment_id=r.environment_id AND n.id=t.node_id
 LEFT JOIN release_current_installations i ON i.node_id=t.node_id AND i.application=r.application
    AND i.release_id=r.id AND i.task_id=t.id AND i.environment_id=r.environment_id;

-- 对节点上已装服务的启动、停止、重载和状态查询。
CREATE TABLE node_service_operations (
 id text PRIMARY KEY,
 environment_id text NOT NULL,
 node_id text NOT NULL,
 FOREIGN KEY (environment_id, node_id) REFERENCES node_agents (environment_id, id),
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
 installed_task_id text,
 installed_release_id text,
 FOREIGN KEY (node_id, installed_task_id) REFERENCES release_tasks (node_id, id),
 FOREIGN KEY (installed_release_id, node_id) REFERENCES release_tasks (release_id, node_id),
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
