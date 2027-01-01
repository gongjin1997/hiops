-- 编排流程和定时运行。

-- 编排流程。
CREATE TABLE flow_templates (
 environment_id text REFERENCES env_environments,
 id text,
 name text NOT NULL,
 revision integer NOT NULL,
 PRIMARY KEY (environment_id, id),
 UNIQUE (environment_id, name)
);

-- 流程的每个版本，定下后不能改。
CREATE TABLE flow_versions (
 environment_id text,
 template text,
 revision integer,
 spec jsonb NOT NULL,
 -- 选择修订和查看列表只读摘要，避免为每个候选解压整份部署输入。
 step_count integer GENERATED ALWAYS AS (jsonb_array_length(spec->'steps')) STORED,
 requires_preview boolean GENERATED ALWAYS AS (spec @> '{"steps":[{"kind":"foundation"}]}'::jsonb) STORED,
 waits_for_acceptance boolean GENERATED ALWAYS AS (spec @> '{"steps":[{"kind":"wait_acceptance"}]}'::jsonb) STORED,
 created_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (environment_id, template, revision),
 FOREIGN KEY (environment_id, template) REFERENCES flow_templates
);

-- 流程的一次运行。
CREATE TABLE flow_runs (
 environment_id text,
 id text,
 template text NOT NULL,
 revision integer NOT NULL,
 owner_id text NOT NULL REFERENCES iam_users,
 state text NOT NULL CHECK (state IN ('running','cancelling','succeeded','cancelled','failed')),
 intent_key text NOT NULL,
 fingerprint text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(),
 ended_at timestamptz,
 execution_spec jsonb,
 PRIMARY KEY (environment_id, id),
 UNIQUE (environment_id, owner_id, intent_key),
 FOREIGN KEY (environment_id, template, revision) REFERENCES flow_versions
);
CREATE INDEX ON flow_runs (environment_id, id) WHERE state IN ('running','cancelling');
CREATE INDEX flow_runs_template_created ON flow_runs (environment_id, template, created_at DESC, id DESC);

-- 步骤只记录本次发布，所有重试保留所属编排，不能跨环境挂接。
ALTER TABLE release_records ADD FOREIGN KEY (environment_id,flow_run_id) REFERENCES flow_runs;

-- 运行里每个步骤的状态。
CREATE TABLE flow_steps (
 environment_id text,
 run_id text,
 key text,
 kind text NOT NULL CHECK (kind IN ('deploy','wait_acceptance','checkpoint','foundation')),
 state text NOT NULL CHECK (state IN ('pending','waiting','running','succeeded','failed','skipped')),
 release_id text UNIQUE,
 stack_id text,
 foundation_target jsonb,
 CHECK ((kind='foundation') = (foundation_target IS NOT NULL)),
 CHECK (stack_id IS NULL OR kind='foundation'),
 CHECK (release_id IS NULL OR kind='deploy'),
 UNIQUE (environment_id, stack_id),
 delivery_project_id text CHECK (delivery_project_id <> ''),
 CHECK ((kind = 'wait_acceptance') = (delivery_project_id IS NOT NULL)),
 started_at timestamptz,
 ended_at timestamptz,
 reason text NOT NULL DEFAULT '',
 PRIMARY KEY (environment_id, run_id, key),
 FOREIGN KEY (environment_id, release_id) REFERENCES release_records(environment_id, id),
 FOREIGN KEY (environment_id, run_id) REFERENCES flow_runs
);

-- 运行过程的事件。
CREATE TABLE flow_events (
 seq bigserial PRIMARY KEY,
 environment_id text NOT NULL,
 run_id text NOT NULL,
 step text NOT NULL,
 action text NOT NULL,
 actor text NOT NULL,
 reason text NOT NULL,
 at timestamptz NOT NULL DEFAULT statement_timestamp(),
 FOREIGN KEY (environment_id, run_id) REFERENCES flow_runs
);
CREATE INDEX ON flow_events (environment_id, run_id, seq);

-- 定时计划。
CREATE TABLE flow_schedules (
 environment_id text REFERENCES env_environments,
 id text,
 name text NOT NULL,
 owner_id text NOT NULL REFERENCES iam_users,
 template_id text NOT NULL,
 revision integer NOT NULL,
 bindings jsonb NOT NULL,
 execution_spec jsonb NOT NULL,
 kind text NOT NULL CHECK (kind IN ('once','daily','weekly')),
 timezone text NOT NULL,
 local_start text NOT NULL,
 missed_policy text NOT NULL CHECK (missed_policy IN ('skip','latest')),
 state text NOT NULL CHECK (state IN ('active','paused','completed','cancelled')),
 next_run_at timestamptz,
 request_key text,
 fingerprint text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY (environment_id, id),
 UNIQUE (environment_id, owner_id, request_key),
 FOREIGN KEY (environment_id, template_id, revision) REFERENCES flow_versions,
 CHECK ((state IN ('completed','cancelled')) = (next_run_at IS NULL))
);
CREATE INDEX flow_schedules_environment_created ON flow_schedules (environment_id, created_at DESC, id DESC) WHERE state <> 'cancelled';
CREATE UNIQUE INDEX flow_schedules_live_name ON flow_schedules (environment_id, name) WHERE state <> 'cancelled';
CREATE INDEX ON flow_schedules (next_run_at, environment_id, id) WHERE state = 'active';

-- 计划的每一次触发。
CREATE TABLE flow_schedule_occurrences (
 environment_id text,
 id text,
 schedule_id text NOT NULL,
 requested_by text NOT NULL REFERENCES iam_users,
 trigger_kind text NOT NULL CHECK (trigger_kind IN ('scheduled','manual')),
 scheduled_at timestamptz,
 skipped_through timestamptz,
 request_key text,
 state text NOT NULL CHECK (state IN ('started','skipped','blocked')),
 workflow_run_id text,
 reason text NOT NULL,
 blocked_reason text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY (environment_id, id),
 UNIQUE (environment_id, schedule_id, requested_by, request_key),
 UNIQUE (environment_id, schedule_id, scheduled_at),
 UNIQUE (environment_id, workflow_run_id),
 FOREIGN KEY (environment_id, schedule_id) REFERENCES flow_schedules,
 FOREIGN KEY (environment_id, workflow_run_id) REFERENCES flow_runs,
 CHECK ((trigger_kind = 'scheduled') = (scheduled_at IS NOT NULL)),
 CHECK ((trigger_kind = 'manual') = (request_key IS NOT NULL)),
 CHECK ((state = 'started') = (workflow_run_id IS NOT NULL)),
 CHECK (skipped_through IS NULL OR (state = 'skipped' AND scheduled_at IS NOT NULL AND skipped_through >= scheduled_at))
);
CREATE INDEX ON flow_schedule_occurrences (environment_id, schedule_id, created_at DESC, id DESC);

-- 修改产生的新计划。previous_id 用于逐版回看，lineage_id 用于整条历史的重叠检查。
CREATE TABLE flow_schedule_lineage (
 environment_id text,
 schedule_id text,
 lineage_id text NOT NULL,
 previous_id text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY (environment_id, schedule_id),
 UNIQUE (environment_id, previous_id),
 CHECK (schedule_id <> previous_id AND schedule_id <> lineage_id),
 FOREIGN KEY (environment_id, schedule_id) REFERENCES flow_schedules,
 FOREIGN KEY (environment_id, previous_id) REFERENCES flow_schedules,
 FOREIGN KEY (environment_id, lineage_id) REFERENCES flow_schedules
);
CREATE INDEX ON flow_schedule_lineage (environment_id, lineage_id);
CREATE TRIGGER workflow_versions_frozen BEFORE DELETE OR UPDATE ON flow_versions FOR EACH ROW EXECUTE FUNCTION deny_frozen_overwrite();
CREATE TRIGGER workflow_run_snapshot_frozen BEFORE UPDATE OF template, revision, owner_id, execution_spec ON flow_runs FOR EACH ROW EXECUTE FUNCTION deny_frozen_overwrite();
CREATE TRIGGER project_schedule_definition_frozen BEFORE UPDATE OF environment_id, id, name, owner_id, template_id, revision, bindings, execution_spec, kind, timezone, local_start, missed_policy, request_key, fingerprint ON flow_schedules FOR EACH ROW EXECUTE FUNCTION deny_frozen_overwrite();
