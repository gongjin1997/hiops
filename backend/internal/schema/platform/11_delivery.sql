-- 交付：产品版本、现场参数、预检、工程、台账和验收。

-- 产品版本，全平台共用。
CREATE TABLE delivery_product_versions (
 id text PRIMARY KEY,
 product text NOT NULL,
 name text NOT NULL DEFAULT '',
 version text NOT NULL,
 description text NOT NULL DEFAULT '',
 manifest_sha256 text NOT NULL,
 manifest_json jsonb NOT NULL DEFAULT '{}',
 upgrade_from jsonb NOT NULL DEFAULT '[]',
 signature text NOT NULL DEFAULT '',
 signature_alg text NOT NULL DEFAULT '',
 signed_verified boolean NOT NULL DEFAULT false,
 source_dir text NOT NULL DEFAULT '',
 created_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 status text NOT NULL DEFAULT 'ready' CHECK (status IN ('importing','ready')),
 connections jsonb NOT NULL DEFAULT '[]',
 disabled_at timestamptz,
 disabled_by text NOT NULL DEFAULT '',
 UNIQUE (product, version)
);
CREATE INDEX ON delivery_product_versions (product, created_at DESC, id DESC);
CREATE INDEX ON delivery_product_versions (created_at, id) WHERE status='ready';

-- 版本里的服务。
CREATE TABLE delivery_version_services (
 id text PRIMARY KEY,
 version_id text NOT NULL REFERENCES delivery_product_versions ON DELETE CASCADE,
 service_name text NOT NULL,
 app text NOT NULL DEFAULT '',
 tier text NOT NULL DEFAULT 'M3' CHECK (tier IN ('M1','M2','M3')),
 depends_on jsonb NOT NULL DEFAULT '[]',
 deploy_mode text NOT NULL DEFAULT 'template' CHECK (deploy_mode IN ('template','release','container','none')),
 template_ref text NOT NULL DEFAULT '',
 template_doc jsonb NOT NULL DEFAULT '{}',
 artifact_refs jsonb NOT NULL DEFAULT '[]',
 default_replicas integer NOT NULL DEFAULT 1,
 default_spec jsonb NOT NULL DEFAULT '{}',
 deploy_timeout_seconds integer NOT NULL DEFAULT 600,
 failure_policy jsonb NOT NULL DEFAULT '{}',
 checks jsonb NOT NULL DEFAULT '[]',
 sql_file text NOT NULL DEFAULT '',
 sql_version text NOT NULL DEFAULT '',
 container_manifest text NOT NULL DEFAULT '',
 position integer NOT NULL DEFAULT 0,
 sql_rollback_file text NOT NULL DEFAULT '',
 connection_name text NOT NULL DEFAULT '',
 UNIQUE (version_id, service_name)
);
CREATE INDEX ON delivery_version_services (version_id, "position");

-- 版本里的制品。
CREATE TABLE delivery_version_artifacts (
 id text PRIMARY KEY,
 version_id text NOT NULL REFERENCES delivery_product_versions ON DELETE CASCADE,
 artifact_id text NOT NULL,
 artifact_type text NOT NULL DEFAULT 'file',
 name text NOT NULL DEFAULT '',
 service_name text NOT NULL DEFAULT '',
 artifact_version text NOT NULL DEFAULT '',
 rel_path text NOT NULL,
 pathname text NOT NULL DEFAULT '',
 tag_info text NOT NULL DEFAULT '',
 sha256 text NOT NULL,
 size_bytes bigint NOT NULL DEFAULT 0,
 storage_location text NOT NULL DEFAULT '',
 transferred boolean NOT NULL DEFAULT false,
 UNIQUE (version_id, artifact_id)
);

-- 版本声明的参数。
CREATE TABLE delivery_version_params (
 id text PRIMARY KEY,
 version_id text NOT NULL REFERENCES delivery_product_versions ON DELETE CASCADE,
 param_key text NOT NULL,
 scope text NOT NULL DEFAULT 'environment' CHECK (scope IN ('environment','service')),
 service_name text NOT NULL DEFAULT '',
 param_type text NOT NULL DEFAULT 'string',
 required boolean NOT NULL DEFAULT false,
 default_value text NOT NULL DEFAULT '',
 sensitive boolean NOT NULL DEFAULT false,
 description text NOT NULL DEFAULT '',
 UNIQUE (version_id, scope, service_name, param_key)
);

-- 版本带的脚本。
CREATE TABLE delivery_version_scripts (
 id text PRIMARY KEY,
 version_id text NOT NULL REFERENCES delivery_product_versions ON DELETE CASCADE,
 script_name text NOT NULL,
 service_name text NOT NULL DEFAULT '',
 script_type text NOT NULL DEFAULT 'shell',
 script_path text NOT NULL DEFAULT '',
 content text NOT NULL DEFAULT '',
 sha256 text NOT NULL,
 params jsonb NOT NULL DEFAULT '[]',
 action text NOT NULL DEFAULT 'install' CHECK (action IN ('install','upgrade','rollback','uninstall')),
 UNIQUE (version_id, script_name)
);

-- 版本带的 SQL 和容器清单。
CREATE TABLE delivery_version_files (
 id text PRIMARY KEY,
 version_id text NOT NULL REFERENCES delivery_product_versions ON DELETE CASCADE,
 service_name text NOT NULL,
 kind text NOT NULL CHECK (kind IN ('sql','sql_rollback','container_manifest')),
 rel_path text NOT NULL,
 sha256 text NOT NULL,
 content text NOT NULL,
 UNIQUE (version_id, service_name, kind)
);
CREATE INDEX ON delivery_version_files (version_id, service_name);

-- 版本脚本在每个环境的审批。
CREATE TABLE delivery_version_script_approvals (
 environment_id text,
 version_id text REFERENCES delivery_product_versions ON DELETE CASCADE,
 script_name text,
 sha256 text NOT NULL,
 status text NOT NULL CHECK (status IN ('pending_approval','approved','rejected')),
 reused_existing boolean NOT NULL DEFAULT false,
 ops_script_id text NOT NULL DEFAULT '',
 approval_source text NOT NULL DEFAULT '',
 decided_by text NOT NULL DEFAULT '',
 comment text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (environment_id, version_id, script_name)
);

-- 现场每个服务装在哪、装几份。
CREATE TABLE delivery_site_service_bindings (
 id text PRIMARY KEY,
 environment_id text NOT NULL,
 product text NOT NULL DEFAULT '',
 service_name text NOT NULL,
 hosts jsonb NOT NULL DEFAULT '[]',
 dynamic_group_id text NOT NULL DEFAULT '',
 replicas integer NOT NULL DEFAULT 1,
 spec jsonb NOT NULL DEFAULT '{}',
 port integer NOT NULL DEFAULT 0,
 work_path text NOT NULL DEFAULT '',
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE (environment_id, product, service_name)
);
CREATE INDEX ON delivery_site_service_bindings (environment_id, product);

-- 现场填的参数值，敏感值加密。
CREATE TABLE delivery_site_param_values (
 id text PRIMARY KEY,
 environment_id text NOT NULL,
 product text NOT NULL DEFAULT '',
 scope text NOT NULL DEFAULT 'environment' CHECK (scope IN ('environment','service')),
 service_name text NOT NULL DEFAULT '',
 param_key text NOT NULL,
 value_text text NOT NULL DEFAULT '',
 sensitive boolean NOT NULL DEFAULT false,
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE (environment_id, product, scope, service_name, param_key)
);
CREATE INDEX ON delivery_site_param_values (environment_id, product);

-- 现场证书的到期时间。
CREATE TABLE delivery_site_certificates (
 id text PRIMARY KEY,
 environment_id text NOT NULL,
 name text NOT NULL,
 service_name text NOT NULL DEFAULT '',
 subject text NOT NULL DEFAULT '',
 expires_at timestamptz NOT NULL,
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE (environment_id, name)
);

-- 参数的修改经过。
CREATE TABLE delivery_param_history (
 id text PRIMARY KEY,
 environment_id text NOT NULL,
 category text NOT NULL CHECK (category IN ('global','service','spec','site_plan')),
 scope text NOT NULL DEFAULT '',
 service_name text NOT NULL DEFAULT '',
 param_key text NOT NULL,
 action text NOT NULL CHECK (action IN ('create','update','delete','import')),
 old_value text NOT NULL DEFAULT '',
 new_value text NOT NULL DEFAULT '',
 sensitive boolean NOT NULL DEFAULT false,
 description text NOT NULL DEFAULT '',
 actor_id text NOT NULL DEFAULT '',
 actor_name text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON delivery_param_history (environment_id, created_at DESC, id);

-- 一次预检。
CREATE TABLE delivery_precheck_runs (
 id text PRIMARY KEY,
 environment_id text NOT NULL,
 product text NOT NULL DEFAULT '',
 version_id text NOT NULL DEFAULT '',
 status text NOT NULL DEFAULT 'failed' CHECK (status IN ('passed','failed','waived')),
 gate_satisfied boolean NOT NULL DEFAULT false,
 passed_count integer NOT NULL DEFAULT 0,
 warning_count integer NOT NULL DEFAULT 0,
 failed_count integer NOT NULL DEFAULT 0,
 waived_count integer NOT NULL DEFAULT 0,
 actor text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 input_digest text NOT NULL DEFAULT '',
 project_id text NOT NULL DEFAULT '',
 services jsonb NOT NULL DEFAULT '[]'
);
CREATE INDEX ON delivery_precheck_runs (environment_id, version_id, created_at DESC);

-- 预检里的每一项。
CREATE TABLE delivery_precheck_items (
 id text PRIMARY KEY,
 run_id text NOT NULL REFERENCES delivery_precheck_runs ON DELETE CASCADE,
 category text NOT NULL,
 target_host text NOT NULL DEFAULT '',
 service_name text NOT NULL DEFAULT '',
 check_name text NOT NULL,
 status text NOT NULL CHECK (status IN ('passed','warning','failed','waived')),
 message text NOT NULL DEFAULT '',
 details jsonb NOT NULL DEFAULT '{}',
 waived_by text NOT NULL DEFAULT '',
 waive_reason text NOT NULL DEFAULT '',
 waived_at timestamptz,
 checked_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON delivery_precheck_items (run_id, category, target_host);

-- 交付工程。
CREATE TABLE delivery_v2_projects (
 id text PRIMARY KEY,
 environment_id text NOT NULL,
 name text NOT NULL,
 product text NOT NULL,
 scenario text NOT NULL CHECK (scenario IN ('deploy','upgrade','scaleOut','dialingTest','rollback')),
 target_version_id text NOT NULL DEFAULT '',
 target_version text NOT NULL DEFAULT '',
 status text NOT NULL CHECK (status IN ('draft','planned','approved','running','stopped','verifying','verify_failed','pending_acceptance','accepted','failed','abandoned')),
 current_step text NOT NULL DEFAULT 'scene_confirm',
 selected_services text[] NOT NULL DEFAULT '{}' CHECK (array_ndims(selected_services)=1 AND array_position(selected_services,NULL) IS NULL),
 force_reinstall_services text[] NOT NULL DEFAULT '{}' CHECK (array_ndims(force_reinstall_services)=1 AND array_position(force_reinstall_services,NULL) IS NULL),
 CHECK (cardinality(selected_services)=0 OR force_reinstall_services <@ selected_services),
 plan_digest text NOT NULL DEFAULT '',
 plan_frozen boolean NOT NULL DEFAULT false,
 precheck_run_id text NOT NULL DEFAULT '',
 execution_run_id text NOT NULL DEFAULT '',
 description text NOT NULL DEFAULT '',
 created_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 finished_at timestamptz,
 param_snapshot_id text NOT NULL DEFAULT '',
 verify_run_id text NOT NULL DEFAULT '',
 UNIQUE (environment_id, name)
);
CREATE INDEX ON delivery_v2_projects (environment_id, created_at DESC, id);
CREATE INDEX ON delivery_v2_projects (product, target_version, created_at DESC);

-- 工程执行时定下来的参数，加密。
CREATE TABLE delivery_v2_param_snapshots (
 id text PRIMARY KEY,
 project_id text NOT NULL REFERENCES delivery_v2_projects ON DELETE CASCADE,
 created_at timestamptz NOT NULL DEFAULT now(),
 digest text NOT NULL,
 values_enc text NOT NULL,
 redacted_json jsonb NOT NULL DEFAULT '[]'
);
CREATE INDEX ON delivery_v2_param_snapshots (project_id, created_at DESC, id);

-- 工程计划里的每一项。
CREATE TABLE delivery_v2_plan_items (
 id text PRIMARY KEY,
 project_id text NOT NULL REFERENCES delivery_v2_projects ON DELETE CASCADE,
 environment_id text NOT NULL,
 seq integer NOT NULL DEFAULT 0,
 service_name text NOT NULL,
 target_key text NOT NULL,
 target_kind text NOT NULL DEFAULT 'host' CHECK (target_kind IN ('host','container','database','external')),
 action text NOT NULL CHECK (action IN ('install','upgrade','skip','scale_out','check','rollback','remove')),
 from_version text NOT NULL DEFAULT '',
 to_version text NOT NULL DEFAULT '',
 to_version_id text NOT NULL DEFAULT '',
 tier text NOT NULL DEFAULT 'M3',
 depends_on text[] NOT NULL DEFAULT '{}' CHECK (array_ndims(depends_on)=1 AND array_position(depends_on,NULL) IS NULL),
 deploy_mode text NOT NULL DEFAULT 'template',
 template_ref text NOT NULL DEFAULT '',
 artifact_ref text NOT NULL DEFAULT '',
 artifact_digest text NOT NULL DEFAULT '',
 replicas integer NOT NULL DEFAULT 1,
 spec jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(spec)='object' AND NOT jsonb_path_exists(spec, '$.* ? (@.type() != "string")')),
 execution_status text NOT NULL DEFAULT 'pending',
 check_status text NOT NULL DEFAULT 'pending',
 check_details jsonb NOT NULL DEFAULT '{}',
 execution_id text NOT NULL DEFAULT '',
 execution_step_id text NOT NULL DEFAULT '',
 attempt_count integer NOT NULL DEFAULT 0,
 waived boolean NOT NULL DEFAULT false,
 waive_reason text NOT NULL DEFAULT '',
 waived_by text NOT NULL DEFAULT '',
 waived_at timestamptz,
 last_error text NOT NULL DEFAULT '',
 duration_ms bigint NOT NULL DEFAULT 0,
 reason text NOT NULL DEFAULT '',
 started_at timestamptz,
 finished_at timestamptz,
 script_name text NOT NULL DEFAULT '',
 reinstall boolean NOT NULL DEFAULT false,
 diff_categories text[] NOT NULL DEFAULT '{}' CHECK (array_ndims(diff_categories)=1 AND array_position(diff_categories,NULL) IS NULL),
 manifest_revision_id text NOT NULL DEFAULT '',
 render_digest text NOT NULL DEFAULT '',
 template_version text NOT NULL DEFAULT '',
 plan_issue text NOT NULL DEFAULT '',
 rollback_timeout_seconds integer NOT NULL DEFAULT 0 CHECK (rollback_timeout_seconds BETWEEN 0 AND 86400),
 UNIQUE (project_id, service_name, target_key)
);
CREATE INDEX ON delivery_v2_plan_items (project_id, seq, id);

-- 步骤的豁免。
CREATE TABLE delivery_v2_step_waivers (
 id text PRIMARY KEY,
 project_id text NOT NULL REFERENCES delivery_v2_projects ON DELETE CASCADE,
 environment_id text NOT NULL,
 step_key text NOT NULL,
 plan_item_id text NOT NULL DEFAULT '',
 reason text NOT NULL,
 actor_id text NOT NULL,
 actor_name text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON delivery_v2_step_waivers (project_id, created_at);

-- 工程过程的事件。
CREATE TABLE delivery_v2_events (
 seq bigserial PRIMARY KEY,
 project_id text NOT NULL REFERENCES delivery_v2_projects ON DELETE CASCADE,
 environment_id text NOT NULL,
 event_type text NOT NULL,
 step_key text NOT NULL DEFAULT '',
 status text NOT NULL DEFAULT '',
 message text NOT NULL DEFAULT '',
 payload jsonb NOT NULL DEFAULT '{}',
 actor_id text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON delivery_v2_events (project_id, seq);

-- 现网台账：每个目标上跑的是哪个版本。
CREATE TABLE delivery_live_inventory (
 environment_id text,
 service_name text,
 target_key text,
 target_kind text NOT NULL DEFAULT 'host' CHECK (target_kind IN ('host','container')),
 product text NOT NULL DEFAULT '',
 version text NOT NULL DEFAULT '',
 version_id text NOT NULL DEFAULT '',
 previous_version text NOT NULL DEFAULT '',
 previous_version_id text NOT NULL DEFAULT '',
 template_ref text NOT NULL DEFAULT '',
 template_version text NOT NULL DEFAULT '',
 artifact_digest text NOT NULL DEFAULT '',
 param_snapshot_digest text NOT NULL DEFAULT '',
 running_replicas integer NOT NULL DEFAULT 1,
 running_spec jsonb NOT NULL DEFAULT '{}',
 managed_files jsonb NOT NULL DEFAULT '{}',
 expected_process text NOT NULL DEFAULT '',
 last_execution_id text NOT NULL DEFAULT '',
 last_check_status text NOT NULL DEFAULT '',
 last_check_at timestamptz,
 updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (environment_id, service_name, target_key)
);
CREATE INDEX ON delivery_live_inventory (environment_id, product, service_name);
CREATE INDEX ON delivery_live_inventory (environment_id, target_key);

-- 台账外的变化，要人确认。
CREATE TABLE delivery_live_inventory_events (
 id text PRIMARY KEY,
 environment_id text NOT NULL,
 target_key text NOT NULL,
 source_kind text NOT NULL CHECK (source_kind IN ('release','deploy_stack','ops_job','stack_ops','delivery_remove','k8s_drift')),
 run_id text NOT NULL DEFAULT '',
 summary text NOT NULL DEFAULT '',
 actor text NOT NULL DEFAULT '',
 at timestamptz NOT NULL DEFAULT now(),
 acknowledged_by text NOT NULL DEFAULT '',
 acknowledged_at timestamptz
);
CREATE INDEX ON delivery_live_inventory_events (environment_id, target_key, at DESC) WHERE acknowledged_at IS NULL;

-- 容器服务的清单版本。
CREATE TABLE delivery_k8s_manifest_revisions (
 id text PRIMARY KEY,
 environment_id text NOT NULL,
 service_name text NOT NULL,
 revision integer NOT NULL,
 status text NOT NULL CHECK (status IN ('active','pending','superseded','ignored')),
 content text NOT NULL,
 content_sha256 text NOT NULL,
 source_kind text NOT NULL DEFAULT 'manual' CHECK (source_kind IN ('manual','version_baseline','rollback')),
 source_version_id text NOT NULL DEFAULT '',
 source_version text NOT NULL DEFAULT '',
 summary text NOT NULL DEFAULT '',
 created_by text NOT NULL DEFAULT '',
 decided_by text NOT NULL DEFAULT '',
 decided_at timestamptz,
 created_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE (environment_id, service_name, revision)
);
CREATE UNIQUE INDEX ON delivery_k8s_manifest_revisions (environment_id, service_name) WHERE status = 'active';
CREATE INDEX ON delivery_k8s_manifest_revisions (environment_id, service_name, revision DESC);

-- 集群里最后一次应用的清单。
CREATE TABLE delivery_k8s_applied_snapshots (
 environment_id text,
 service_name text,
 revision_id text NOT NULL DEFAULT '',
 render_digest text NOT NULL DEFAULT '',
 namespace text NOT NULL DEFAULT 'default',
 rendered_docs jsonb NOT NULL DEFAULT '[]',
 applied_run_id text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (environment_id, service_name)
);

-- 验收报告，生成后不能改。
CREATE TABLE delivery_acceptance_reports (
 id text PRIMARY KEY,
 project_id text NOT NULL UNIQUE REFERENCES delivery_v2_projects ON DELETE CASCADE,
 environment_id text NOT NULL,
 product text NOT NULL,
 scenario text NOT NULL,
 version_id text NOT NULL DEFAULT '',
 version text NOT NULL DEFAULT '',
 manifest_digest text NOT NULL DEFAULT '',
 plan_digest text NOT NULL DEFAULT '',
 report_digest text NOT NULL,
 snapshot_json jsonb NOT NULL,
 executor text NOT NULL DEFAULT '',
 approver text NOT NULL DEFAULT '',
 accepted_by text NOT NULL DEFAULT '',
 accepted_at timestamptz NOT NULL DEFAULT now(),
 signed_by text NOT NULL DEFAULT '',
 signed_at timestamptz,
 signoff_note text NOT NULL DEFAULT ''
);
CREATE INDEX ON delivery_acceptance_reports (environment_id, accepted_at DESC);
CREATE INDEX ON delivery_acceptance_reports (product, version, accepted_at DESC);

CREATE FUNCTION hiops_delivery_report_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP = 'DELETE' THEN
  RAISE EXCEPTION '验收报告不可删除';
 END IF;
 IF NEW.snapshot_json IS DISTINCT FROM OLD.snapshot_json
  OR NEW.report_digest IS DISTINCT FROM OLD.report_digest
  OR NEW.version_id IS DISTINCT FROM OLD.version_id
  OR NEW.version IS DISTINCT FROM OLD.version
  OR NEW.manifest_digest IS DISTINCT FROM OLD.manifest_digest
  OR NEW.plan_digest IS DISTINCT FROM OLD.plan_digest
  OR NEW.accepted_by IS DISTINCT FROM OLD.accepted_by
  OR NEW.accepted_at IS DISTINCT FROM OLD.accepted_at THEN
  RAISE EXCEPTION '验收报告快照已固化，不可修改';
 END IF;
 IF OLD.signed_by <> '' AND (NEW.signed_by IS DISTINCT FROM OLD.signed_by OR NEW.signoff_note IS DISTINCT FROM OLD.signoff_note) THEN
  RAISE EXCEPTION '验收报告已完成客户签收，不可篡改';
 END IF;
 RETURN NEW;
END;
$$;
CREATE TRIGGER delivery_acceptance_reports_immutable_trg BEFORE DELETE OR UPDATE ON delivery_acceptance_reports FOR EACH ROW EXECUTE FUNCTION hiops_delivery_report_immutable();
