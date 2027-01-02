-- 交付：产品版本、现场参数、预检、工程、台账和验收。

-- 所有版本和工程清单都用一维、从 1 起、元素非空值的文本数组。
CREATE DOMAIN delivery_text_list AS text[] DEFAULT '{}' CHECK (
 cardinality(VALUE)=0 OR (array_ndims(VALUE)=1 AND array_lower(VALUE,1)=1 AND array_position(VALUE,NULL) IS NULL)
);

-- 版本、服务和已校验的制品引用在同一事务内提交。产品版本全平台共用。
CREATE TABLE delivery_product_versions (
 id text PRIMARY KEY,
 product text NOT NULL,
 name text NOT NULL DEFAULT '',
 version text NOT NULL,
 description text NOT NULL DEFAULT '',
 manifest_sha256 text NOT NULL,
 manifest_json jsonb NOT NULL DEFAULT '{}',
 upgrade_from delivery_text_list NOT NULL,
 signature text NOT NULL DEFAULT '',
 signature_alg text NOT NULL DEFAULT '',
 signed_verified boolean NOT NULL DEFAULT false,
 created_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 connections jsonb NOT NULL DEFAULT '[]',
 disabled_at timestamptz,
 disabled_by text NOT NULL DEFAULT '',
 UNIQUE (product, version),
 UNIQUE (id, product)
);
CREATE INDEX ON delivery_product_versions (product, created_at DESC, id DESC);
CREATE INDEX ON delivery_product_versions (created_at, id COLLATE "C");

-- 版本里的服务。
CREATE TABLE delivery_version_services (
 id text PRIMARY KEY,
 version_id text NOT NULL REFERENCES delivery_product_versions ON DELETE CASCADE,
 service_name text NOT NULL,
 app text NOT NULL DEFAULT '',
 tier text NOT NULL DEFAULT 'M3' CHECK (tier IN ('M1','M2','M3')),
 depends_on delivery_text_list NOT NULL,
 deploy_mode text NOT NULL DEFAULT 'host' CHECK (deploy_mode IN ('host','database','container','dual','none')),
 template_ref text NOT NULL DEFAULT '',
 template_doc jsonb NOT NULL DEFAULT '{}',
 artifact_refs delivery_text_list NOT NULL,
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
 image_digest text NOT NULL DEFAULT '' CHECK (
  CASE WHEN artifact_type='image' THEN image_digest ~ '^sha256:[a-f0-9]{64}$'
   ELSE image_digest='' END
 ),
 rel_path text NOT NULL,
 file_id text NOT NULL,
 file_scope text NOT NULL DEFAULT '' CHECK (file_scope=''),
 FOREIGN KEY (file_scope,file_id) REFERENCES artifact_files(scope,id),
 UNIQUE (version_id, artifact_id)
);

-- 版本声明的参数。
CREATE TABLE delivery_version_params (
 id text PRIMARY KEY,
 version_id text NOT NULL REFERENCES delivery_product_versions ON DELETE CASCADE,
 param_key text NOT NULL,
 scope text NOT NULL DEFAULT 'environment' CHECK (scope IN ('environment','service')),
 service_name text NOT NULL DEFAULT '',
 target_kind text NOT NULL DEFAULT '' CHECK (target_kind = '' OR (scope='service' AND target_kind IN ('host','container'))),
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
 file_id text NOT NULL,
 file_scope text NOT NULL DEFAULT '' CHECK (file_scope=''),
 FOREIGN KEY (file_scope,file_id) REFERENCES artifact_files(scope,id),
 referenced_params delivery_text_list NOT NULL,
 sha256 text NOT NULL,
 params delivery_text_list NOT NULL,
 action text NOT NULL DEFAULT 'install' CHECK (action IN ('install','upgrade','rollback','uninstall','prepare')),
 UNIQUE (version_id, script_name)
);

-- 版本带的 SQL 和容器清单。
CREATE TABLE delivery_version_files (
 id text PRIMARY KEY,
 version_id text NOT NULL REFERENCES delivery_product_versions ON DELETE CASCADE,
 service_name text NOT NULL,
 kind text NOT NULL CHECK (kind IN ('sql','sql_rollback','container_manifest')),
 rel_path text NOT NULL,
 file_id text NOT NULL,
 file_scope text NOT NULL DEFAULT '' CHECK (file_scope=''),
 FOREIGN KEY (file_scope,file_id) REFERENCES artifact_files(scope,id),
 UNIQUE (version_id, service_name, kind)
);
CREATE INDEX ON delivery_version_files (version_id, service_name);

-- 版本脚本在环境里的登记关联。可用状态以该环境的脚本库为准。
CREATE TABLE delivery_version_script_links (
 environment_id text NOT NULL REFERENCES env_environments,
 version_id text NOT NULL,
 script_name text NOT NULL,
 sha256 text NOT NULL,
 ops_script_id text NOT NULL CHECK (ops_script_id <> ''),
 execute_user text NOT NULL,
 reused_existing boolean NOT NULL,
 PRIMARY KEY (environment_id, version_id, script_name),
 FOREIGN KEY (version_id, script_name) REFERENCES delivery_version_scripts (version_id, script_name) ON DELETE CASCADE
);

-- 现场每个服务装在哪、装几份。
CREATE TABLE delivery_site_service_bindings (
 id text PRIMARY KEY,
 environment_id text NOT NULL REFERENCES env_environments,
 product text NOT NULL DEFAULT '',
 service_name text NOT NULL,
 target_kind text NOT NULL DEFAULT '' CHECK (target_kind IN ('','host','container')),
 hosts delivery_text_list NOT NULL,
 dynamic_group_id text NOT NULL DEFAULT '',
 replicas integer NOT NULL DEFAULT 1,
 spec jsonb NOT NULL DEFAULT '{}',
 port integer NOT NULL DEFAULT 0,
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE (environment_id, product, service_name)
);
CREATE INDEX ON delivery_site_service_bindings (environment_id, product);

-- 同一产品、同一用途只选一次数据库，未指定时按本环境同名连接解析。
CREATE TABLE delivery_site_databases (
 environment_id text,
 product text,
 name text,
 connection_id text NOT NULL,
 revision bigint NOT NULL DEFAULT 1,
 updated_by text NOT NULL,
 updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (environment_id,product,name),
 FOREIGN KEY (environment_id,connection_id) REFERENCES env_database_connections(environment_id,id) ON DELETE CASCADE
);

-- 现场填的参数值，敏感值加密。
CREATE TABLE delivery_site_param_values (
 id text PRIMARY KEY,
 environment_id text NOT NULL REFERENCES env_environments,
 product text NOT NULL DEFAULT '',
 scope text NOT NULL DEFAULT 'environment' CHECK (scope IN ('environment','service')),
 service_name text NOT NULL DEFAULT '',
 param_key text NOT NULL,
 value_text text NOT NULL DEFAULT '',
 sensitive boolean NOT NULL DEFAULT false,
 foundation_stack_id text,
 foundation_instance_id text,
 CHECK ((foundation_instance_id IS NULL) = (foundation_stack_id IS NULL)),
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE (environment_id, product, scope, service_name, param_key)
);
CREATE INDEX ON delivery_site_param_values (environment_id, product);

-- 参数的修改经过。
CREATE TABLE delivery_param_history (
 id text PRIMARY KEY,
 environment_id text NOT NULL REFERENCES env_environments,
 product text NOT NULL CHECK (btrim(product)<>''),
 category text NOT NULL CHECK (category IN ('spec','site_plan')),
 scope text NOT NULL CHECK (scope IN ('environment','service')),
 service_name text NOT NULL DEFAULT '',
 param_key text NOT NULL,
 action text NOT NULL CHECK (action IN ('create','update')),
 old_value text NOT NULL DEFAULT '',
 new_value text NOT NULL DEFAULT '',
 sensitive boolean NOT NULL DEFAULT false,
 actor_id text NOT NULL DEFAULT '',
 actor_name text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON delivery_param_history (environment_id, created_at DESC, id DESC);
CREATE INDEX ON delivery_param_history (environment_id, product, created_at DESC, id DESC);

-- 一次预检。
CREATE TABLE delivery_precheck_runs (
 id text PRIMARY KEY,
 environment_id text NOT NULL REFERENCES env_environments,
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
 services delivery_text_list NOT NULL
);
CREATE INDEX ON delivery_precheck_runs (environment_id, version_id, created_at DESC, id DESC);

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
 environment_id text NOT NULL REFERENCES env_environments,
 name text NOT NULL,
 product text NOT NULL,
 scenario text NOT NULL CHECK (scenario IN ('deploy','upgrade','scaleOut','dialingTest','rollback')),
 target_version_id text NOT NULL DEFAULT '',
 target_version text NOT NULL DEFAULT '',
 status text NOT NULL CHECK (status IN ('draft','planned','running','stopped','pending_verification','verifying','verify_failed','pending_acceptance','accepted','failed','abandoned')),
 current_step text NOT NULL DEFAULT 'scene_confirm',
 selected_services delivery_text_list NOT NULL,
 force_reinstall_services delivery_text_list NOT NULL,
 CHECK (cardinality(selected_services)=0 OR force_reinstall_services <@ selected_services),
 plan_digest text NOT NULL DEFAULT '',
 planning_digest text NOT NULL DEFAULT '',
 plan_frozen boolean NOT NULL DEFAULT false,
 execution_run_id text NOT NULL DEFAULT '',
 description text NOT NULL DEFAULT '',
 created_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 finished_at timestamptz,
 param_snapshot_id text NOT NULL DEFAULT '',
 verify_run_id text NOT NULL DEFAULT '',
 UNIQUE (environment_id, name),
 UNIQUE (environment_id, id)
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
 redacted_json jsonb NOT NULL DEFAULT '[]',
 UNIQUE (project_id,id)
);
CREATE INDEX ON delivery_v2_param_snapshots (project_id, created_at DESC, id);

-- 工程计划里的每一项。
CREATE TABLE delivery_v2_plan_items (
 id text PRIMARY KEY,
 project_id text NOT NULL,
 environment_id text NOT NULL,
 FOREIGN KEY (environment_id, project_id) REFERENCES delivery_v2_projects (environment_id, id) ON DELETE CASCADE,
 seq integer NOT NULL DEFAULT 0,
 service_name text NOT NULL,
 target_key text NOT NULL,
 target_kind text NOT NULL DEFAULT 'host' CHECK (target_kind IN ('host','container','database','external')),
 action text NOT NULL CHECK (action IN ('install','upgrade','skip','scale_out','check','rollback','remove')),
 from_version text NOT NULL DEFAULT '',
 from_revision text NOT NULL DEFAULT '',
 to_version text NOT NULL DEFAULT '',
 to_version_id text NOT NULL DEFAULT '',
 tier text NOT NULL DEFAULT 'M3',
 depends_on delivery_text_list NOT NULL,
 template_digest text NOT NULL DEFAULT '',
 template_ref text NOT NULL DEFAULT '',
 artifact_ref text NOT NULL DEFAULT '',
 artifact_digest text NOT NULL DEFAULT '',
 port integer NOT NULL DEFAULT 0 CHECK (port = 0 OR (target_kind='host' AND port BETWEEN 1 AND 65535)),
 replicas integer NOT NULL DEFAULT 1,
 spec jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(spec)='object' AND NOT jsonb_path_exists(spec, '$.* ? (@.type() != "string")')),
 execution_status text NOT NULL DEFAULT 'pending',
 check_status text NOT NULL DEFAULT 'pending',
 check_details jsonb NOT NULL DEFAULT '{}',
 execution_id text NOT NULL DEFAULT '',
 execution_step_id text NOT NULL DEFAULT '',
 -- 只随本项下发更新，其他实例重试不改变已部署参数。
 param_snapshot_id text,
 FOREIGN KEY (project_id,param_snapshot_id) REFERENCES delivery_v2_param_snapshots(project_id,id),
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
 diff_categories delivery_text_list NOT NULL,
 manifest_revision_id text NOT NULL DEFAULT '',
 render_digest text NOT NULL DEFAULT '',
 template_version text NOT NULL DEFAULT '',
 plan_issue text NOT NULL DEFAULT '',
 manual_rollback boolean NOT NULL DEFAULT false,
 plan_warning boolean NOT NULL DEFAULT false,
 rollback_timeout_seconds integer NOT NULL DEFAULT 0 CHECK (rollback_timeout_seconds BETWEEN 0 AND 86400),
 UNIQUE (project_id, service_name, target_key)
);
CREATE INDEX ON delivery_v2_plan_items (project_id, seq, id);
-- 按同一实例上次成功交付的目标版本定位清单。只索引已有容器回执的成功计划项。
CREATE INDEX ON delivery_v2_plan_items (environment_id, service_name, target_key, to_version_id, finished_at DESC NULLS LAST, id DESC)
 WHERE target_kind='container' AND execution_status IN ('succeeded','succeeded_with_warnings');

-- 回滚按本工程的历史主机和清单检查。普通工程可共用同一版本的现场规划。
CREATE VIEW delivery_precheck_scopes AS
 SELECT r.*, coalesce(p.id,'') AS rollback_project
 FROM delivery_precheck_runs r LEFT JOIN delivery_v2_projects p
   ON p.id=r.project_id AND p.environment_id=r.environment_id AND p.scenario='rollback';

-- 空清单表示整版，只能由整版预检覆盖。
CREATE FUNCTION delivery_precheck_covers(checked text[], needed text[]) RETURNS boolean
 LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
 SELECT cardinality(checked)=0 OR (cardinality(needed)>0 AND checked @> needed)
$$;

-- 过期和失败待办只保留没有被后续预检完整覆盖的记录。
CREATE VIEW delivery_current_prechecks AS
 SELECT r.* FROM delivery_precheck_scopes r
 WHERE NOT EXISTS (
  SELECT FROM delivery_precheck_scopes n
  WHERE n.environment_id=r.environment_id AND n.version_id=r.version_id
    AND n.rollback_project=r.rollback_project AND (r.version_id<>'' OR n.product=r.product)
    AND (n.created_at,n.id)>(r.created_at,r.id)
    AND delivery_precheck_covers(n.services,r.services)
 );

-- 固定目标只认选定版本。自动回滚则为每个实际回滚版本分别列出服务。
CREATE VIEW delivery_project_precheck_targets AS
 SELECT p.id AS project_id,p.environment_id,p.product,p.status,v.version_id,
        CASE WHEN p.scenario='rollback' THEN p.id ELSE '' END AS rollback_project,
        coalesce(plan.services,CASE WHEN p.scenario='rollback' THEN '{}'::text[] ELSE p.selected_services END) AS services
 FROM delivery_v2_projects p
 CROSS JOIN LATERAL (
  SELECT p.target_version_id AS version_id WHERE p.target_version_id<>''
  UNION ALL
  SELECT DISTINCT i.to_version_id FROM delivery_v2_plan_items i
  WHERE p.scenario='rollback' AND p.target_version_id='' AND i.project_id=p.id
    AND i.environment_id=p.environment_id AND i.action='rollback' AND i.to_version_id<>''
 ) v
 CROSS JOIN LATERAL (
  SELECT array_agg(DISTINCT i.service_name ORDER BY i.service_name) AS services
  FROM delivery_v2_plan_items i WHERE i.project_id=p.id AND i.environment_id=p.environment_id
    AND i.to_version_id=v.version_id AND i.action NOT IN ('skip','check')
 ) plan
 WHERE p.scenario<>'dialingTest';

-- 一个整版预检仍可能适用于部分工程，即使某个服务已经单独重新检查过。
CREATE VIEW delivery_precheck_projects AS
 SELECT r.id AS precheck_id,p.project_id,p.environment_id,p.status
 FROM delivery_precheck_scopes r JOIN delivery_project_precheck_targets p
   ON p.environment_id=r.environment_id AND p.product=r.product AND p.version_id=r.version_id
   AND p.rollback_project=r.rollback_project AND delivery_precheck_covers(r.services,p.services)
 WHERE NOT EXISTS (
  SELECT FROM delivery_precheck_scopes n
  WHERE n.environment_id=r.environment_id AND n.version_id=r.version_id
    AND n.rollback_project=r.rollback_project AND (n.created_at,n.id)>(r.created_at,r.id)
    AND delivery_precheck_covers(n.services,p.services)
 );

-- 步骤的豁免。
CREATE TABLE delivery_v2_step_waivers (
 id text PRIMARY KEY,
 project_id text NOT NULL,
 environment_id text NOT NULL,
 FOREIGN KEY (environment_id, project_id) REFERENCES delivery_v2_projects (environment_id, id) ON DELETE CASCADE,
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
 project_id text NOT NULL,
 environment_id text NOT NULL,
 FOREIGN KEY (environment_id, project_id) REFERENCES delivery_v2_projects (environment_id, id) ON DELETE CASCADE,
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
 environment_id text REFERENCES env_environments,
 service_name text,
 target_key text,
 target_kind text NOT NULL DEFAULT 'host' CHECK (target_kind IN ('host','container','database')),
 product text NOT NULL CHECK (btrim(product) <> ''),
 version text NOT NULL DEFAULT '',
 version_id text NOT NULL DEFAULT '',
 previous_version text NOT NULL DEFAULT '',
 previous_version_id text NOT NULL DEFAULT '',
 template_ref text NOT NULL DEFAULT '',
 template_version text NOT NULL DEFAULT '',
 artifact_digest text NOT NULL DEFAULT '',
 param_snapshot_digest text NOT NULL DEFAULT '',
 port integer NOT NULL DEFAULT 0 CHECK (port = 0 OR (target_kind='host' AND port BETWEEN 1 AND 65535)),
 running_replicas integer NOT NULL DEFAULT 1,
 running_spec jsonb NOT NULL DEFAULT '{}',
 last_execution_id text NOT NULL DEFAULT '',
 last_check_status text NOT NULL DEFAULT '',
 last_check_at timestamptz,
 updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (environment_id, service_name, target_key)
);
CREATE INDEX ON delivery_live_inventory (environment_id, product, service_name);
CREATE INDEX ON delivery_live_inventory (environment_id, target_key);

-- 待办、工程和确认命令都只认仍指向同一台主机、同一版制品的手工下线项。
-- 仅用内连接，确认时可直接 FOR UPDATE 锁住工程、计划项和台账。
CREATE VIEW delivery_pending_removals AS
 SELECT p.environment_id,p.id AS project_id,p.name AS project_name,p.param_snapshot_id,p.updated_at,
        i.id AS item_id,i.service_name,i.target_key,i.started_at
 FROM delivery_v2_projects p
 JOIN delivery_v2_plan_items i ON i.project_id=p.id AND i.environment_id=p.environment_id
 JOIN delivery_live_inventory live ON live.environment_id=p.environment_id AND live.product=p.product
   AND live.service_name=i.service_name AND live.target_key=i.target_key
 WHERE p.status NOT IN ('accepted','abandoned')
   AND i.action='remove' AND i.target_kind='host' AND NOT i.waived
   AND i.execution_status='pending_manual_confirm' AND i.script_name=''
   AND live.target_kind='host' AND live.port=i.port
   AND i.to_version_id<>'' AND live.version_id=i.to_version_id
   AND live.version=i.from_version AND live.version=i.to_version
   AND (live.artifact_digest='' OR live.artifact_digest=i.artifact_digest);

-- 台账外的变化，要人确认。
CREATE TABLE delivery_live_inventory_events (
 id text PRIMARY KEY,
 environment_id text NOT NULL REFERENCES env_environments,
 target_key text NOT NULL,
 -- 空服务名表示整台主机都需要知晓的操作，同一事件只核对一次。
 service_name text NOT NULL DEFAULT '',
 stack_id text NOT NULL DEFAULT '',
 source_kind text NOT NULL CHECK (source_kind IN ('release','deploy_stack','ops_job','stack_ops','delivery_remove','k8s_drift')),
 run_id text NOT NULL DEFAULT '',
 summary text NOT NULL DEFAULT '',
 actor text NOT NULL DEFAULT '',
 at timestamptz NOT NULL DEFAULT now(),
 acknowledged_by text NOT NULL DEFAULT '',
 acknowledged_at timestamptz
);
CREATE INDEX ON delivery_live_inventory_events (environment_id, target_key, service_name) WHERE acknowledged_at IS NULL;
CREATE INDEX ON delivery_live_inventory_events (environment_id, target_key, (acknowledged_at IS NOT NULL), at DESC, id DESC);

-- 容器服务的清单版本。
CREATE TABLE delivery_k8s_manifest_revisions (
 id text PRIMARY KEY,
 environment_id text NOT NULL REFERENCES env_environments,
 product text NOT NULL,
 service_name text NOT NULL,
 revision integer NOT NULL,
 status text NOT NULL CHECK (status IN ('active','pending','superseded','ignored')),
 source_kind text NOT NULL CHECK (source_kind IN ('manual','version_baseline')),
 file_id text NOT NULL,
 file_scope text GENERATED ALWAYS AS (CASE WHEN source_kind='manual' THEN environment_id ELSE '' END) STORED,
 FOREIGN KEY (file_scope,file_id) REFERENCES artifact_files(scope,id),
 source_version_id text NOT NULL CHECK (source_version_id<>''),
 FOREIGN KEY (source_version_id, product) REFERENCES delivery_product_versions(id, product),
 summary text NOT NULL DEFAULT '',
 created_by text NOT NULL DEFAULT '',
 decided_by text NOT NULL DEFAULT '',
 decided_at timestamptz,
 created_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE (environment_id, product, service_name, revision)
);
CREATE UNIQUE INDEX ON delivery_k8s_manifest_revisions (environment_id, product, service_name) WHERE status = 'active';

-- 集群里最后一次应用的清单。
CREATE TABLE delivery_k8s_applied_snapshots (
 environment_id text REFERENCES env_environments,
 product text,
 service_name text,
 revision_id text NOT NULL DEFAULT '',
 render_digest text NOT NULL DEFAULT '',
 namespace text NOT NULL DEFAULT 'default',
 rendered_docs jsonb NOT NULL DEFAULT '[]',
 applied_run_id text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (environment_id, product, service_name)
);

-- 验收报告，生成后不能改。
CREATE TABLE delivery_acceptance_reports (
 id text PRIMARY KEY,
 project_id text NOT NULL UNIQUE,
 environment_id text NOT NULL,
 FOREIGN KEY (environment_id, project_id) REFERENCES delivery_v2_projects (environment_id, id) ON DELETE CASCADE,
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
