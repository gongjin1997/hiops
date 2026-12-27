package store

// EnvTableRenamesDDL renames all per-environment tables, legacy object-store columns,
// trigger functions, indexes, and sequences to their canonical hiops names (P4-12, Migration v139).
// It is idempotent and safe to run on fresh installs, replays, step-upgrades, and partial test schemas.
const EnvTableRenamesDDL = `
DO $$
DECLARE
 pairs text[][] := ARRAY[
  ARRAY['deploy_api_call_rules', 'env_api_call_rules'],
  ARRAY['deploy_cert_parameter', 'delivery_cert_parameters'],
  ARRAY['deploy_specification_history', 'delivery_specification_histories'],
  ARRAY['legacy_deploy_parameter_version', 'delivery_parameter_versions'],
  ARRAY['legacy_deploy_progress', 'delivery_project_progresses'],
  ARRAY['legacy_deploy_project', 'delivery_projects'],
  ARRAY['legacy_deploy_schedule', 'delivery_project_schedules'],
  ARRAY['legacy_deploy_service_history', 'delivery_service_histories'],
  ARRAY['legacy_deploy_service_list', 'delivery_services'],
  ARRAY['legacy_deploy_service_log', 'delivery_service_logs'],
  ARRAY['legacy_deploy_service_specification', 'delivery_service_specifications'],
  ARRAY['` + BootstrapTablePrefix + `appmodel_runtime_work', 'deploy_runtime_works'],
  ARRAY['` + BootstrapTablePrefix + `basic_jobs', 'ops_basic_jobs'],
  ARRAY['` + BootstrapTablePrefix + `basic_salt_ops', 'node_basic_salt_ops'],
  ARRAY['` + BootstrapTablePrefix + `basic_salt_targets', 'node_basic_salt_targets'],
  ARRAY['` + BootstrapTablePrefix + `basic_targets', 'ops_basic_targets'],
  ARRAY['` + BootstrapTablePrefix + `config_client', 'config_client_keys'],
  ARRAY['` + BootstrapTablePrefix + `config_credit', 'config_client_credits'],
  ARRAY['` + BootstrapTablePrefix + `config_file', 'config_files'],
  ARRAY['` + BootstrapTablePrefix + `config_revision', 'config_file_revisions'],
  ARRAY['` + BootstrapTablePrefix + `engineering_items', 'delivery_engineering_items'],
  ARRAY['` + BootstrapTablePrefix + `engineering_runs', 'delivery_engineering_runs'],
  ARRAY['` + BootstrapTablePrefix + `engineering_schedules', 'delivery_engineering_schedules'],
  ARRAY['` + BootstrapTablePrefix + `engineering_snapshot_key', 'delivery_snapshot_keys'],
  ARRAY['` + BootstrapTablePrefix + `engineering_template_work', 'delivery_template_works'],
  ARRAY['` + BootstrapTablePrefix + `manual_part', 'delivery_manual_parts'],
  ARRAY['` + BootstrapTablePrefix + `manual_upload', 'delivery_manual_uploads'],
  ARRAY['` + BootstrapTablePrefix + `master_configs', 'node_salt_masters'],
  ARRAY['` + BootstrapTablePrefix + `package_items', 'delivery_package_items'],
  ARRAY['` + BootstrapTablePrefix + `package_versions', 'delivery_package_versions'],
  ARRAY['` + BootstrapTablePrefix + `package_work', 'delivery_package_works'],
  ARRAY['` + BootstrapTablePrefix + `salt_file_backups', 'node_salt_file_backups'],
  ARRAY['` + BootstrapTablePrefix + `salt_file_jobs', 'node_salt_file_jobs'],
  ARRAY['` + BootstrapTablePrefix + `salt_file_rules', 'node_salt_file_rules'],
  ARRAY['` + BootstrapTablePrefix + `salt_file_targets', 'node_salt_file_targets'],
  ARRAY['` + BootstrapTablePrefix + `salt_minion_bindings', 'node_salt_minion_bindings'],
  ARRAY['` + BootstrapTablePrefix + `salt_op_jobs', 'node_salt_op_jobs'],
  ARRAY['` + BootstrapTablePrefix + `salt_op_targets', 'node_salt_op_targets'],
  ARRAY['` + BootstrapTablePrefix + `service_parameter_import', 'delivery_parameter_imports'],
  ARRAY['` + BootstrapTablePrefix + `service_parameter_import_work', 'delivery_parameter_import_works'],
  ARRAY['` + BootstrapTablePrefix + `transfer_batch', 'software_transfer_batches'],
  ARRAY['` + BootstrapTablePrefix + `transfer_chunk', 'software_transfer_chunks'],
  ARRAY['` + BootstrapTablePrefix + `transfer_file', 'software_transfer_files'],
  ARRAY['ops_job_log_t', 'ops_job_logs'],
  ARRAY['ops_job_t', 'ops_jobs'],
  ARRAY['` + BootstrapObjectStoreTable + `', 'delivery_object_stores'],
  ARRAY['ops_project_category_t', 'delivery_project_categories'],
  ARRAY['ops_script_t', 'ops_scripts'],
  ARRAY['ops_task_host_t', 'ops_task_hosts'],
  ARRAY['ops_task_log_t', 'ops_task_logs'],
  ARRAY['ops_task_t', 'ops_tasks'],
  ARRAY['project_third_party', 'delivery_third_party_packages']
 ];
 pair text[];
 cur_schema text := current_schema();
 has_old boolean;
 has_new boolean;
 obj record;
 new_name text;
BEGIN
 FOREACH pair SLICE 1 IN ARRAY pairs LOOP
  SELECT EXISTS(
   SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
   WHERE n.nspname=cur_schema AND c.relname=pair[1] AND c.relkind IN ('r','p')
  ), EXISTS(
   SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
   WHERE n.nspname=cur_schema AND c.relname=pair[2] AND c.relkind IN ('r','p')
  ) INTO has_old, has_new;
  IF has_old AND NOT has_new THEN
   EXECUTE format('ALTER TABLE %I.%I RENAME TO %I', cur_schema, pair[1], pair[2]);
  END IF;
 END LOOP;

 -- Rename legacy object-store column names on delivery_project_categories.
 IF EXISTS(
  SELECT 1 FROM information_schema.columns
  WHERE table_schema=cur_schema AND table_name='delivery_project_categories' AND column_name='` + BootstrapSourceStore + `'
 ) AND NOT EXISTS(
  SELECT 1 FROM information_schema.columns
  WHERE table_schema=cur_schema AND table_name='delivery_project_categories' AND column_name='source_store'
 ) THEN
  EXECUTE format('ALTER TABLE %I.delivery_project_categories RENAME COLUMN %I TO source_store', cur_schema, '` + BootstrapSourceStore + `');
 END IF;
 IF EXISTS(
  SELECT 1 FROM information_schema.columns
  WHERE table_schema=cur_schema AND table_name='delivery_project_categories' AND column_name='` + BootstrapTargetStore + `'
 ) AND NOT EXISTS(
  SELECT 1 FROM information_schema.columns
  WHERE table_schema=cur_schema AND table_name='delivery_project_categories' AND column_name='target_store'
 ) THEN
  EXECUTE format('ALTER TABLE %I.delivery_project_categories RENAME COLUMN %I TO target_store', cur_schema, '` + BootstrapTargetStore + `');
 END IF;

 -- Recreate manual-artifact cleanup trigger function against renamed tables.
 IF EXISTS(
  SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname=cur_schema AND c.relname='software_artifacts' AND c.relkind='r'
 ) THEN
  EXECUTE $fn$
CREATE OR REPLACE FUNCTION clean_manual_artifact_upload() RETURNS trigger LANGUAGE plpgsql AS $body$
BEGIN
 IF OLD.source = 'ManualUpload' THEN
  IF to_regclass('delivery_manual_uploads') IS NOT NULL THEN
   EXECUTE 'DELETE FROM delivery_manual_uploads WHERE record_id = $1' USING OLD.id;
  END IF;
  IF NOT EXISTS (
   SELECT 1 FROM software_artifacts
   WHERE artifact_type <> 'software_version' AND app_id = OLD.app_id AND storage_location = OLD.storage_location
  ) AND to_regclass('software_transfer_files') IS NOT NULL THEN
   EXECUTE 'DELETE FROM software_transfer_files WHERE appid = $1 AND pathname = $2'
    USING OLD.app_id, '/' || OLD.storage_location;
  END IF;
 END IF;
 RETURN OLD;
END $body$;
CREATE OR REPLACE FUNCTION deny_immutable_release_artifact() RETURNS trigger LANGUAGE plpgsql AS $body$
BEGIN
 IF OLD.artifact_type = 'release' THEN
  RAISE EXCEPTION '已固定的版本或决策记录不可覆盖' USING ERRCODE='23514', CONSTRAINT='hiops_immutable_revision';
 END IF;
 IF TG_OP = 'DELETE' THEN
  RETURN OLD;
 END IF;
 RETURN NEW;
END $body$;
  $fn$;
 END IF;

 -- Recreate service parameter import bridge and head-refresh triggers against renamed tables.
 IF EXISTS(
  SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname=cur_schema AND c.relname='delivery_parameter_import_works' AND c.relkind='r'
 ) THEN
  EXECUTE format('DROP TRIGGER IF EXISTS %I ON %I.delivery_parameter_import_works', '` + BootstrapTablePrefix + `refresh_service_parameter_import_after_insert', cur_schema);
  EXECUTE format('DROP TRIGGER IF EXISTS %I ON %I.delivery_parameter_import_works', '` + BootstrapTablePrefix + `refresh_service_parameter_import_after_delete', cur_schema);
  EXECUTE format('DROP TRIGGER IF EXISTS hiops_refresh_parameter_import_after_insert ON %I.delivery_parameter_import_works', cur_schema);
  EXECUTE format('DROP TRIGGER IF EXISTS hiops_refresh_parameter_import_after_delete ON %I.delivery_parameter_import_works', cur_schema);
  EXECUTE $fn$
CREATE OR REPLACE FUNCTION hiops_refresh_parameter_import_heads() RETURNS trigger
 LANGUAGE plpgsql SET search_path FROM CURRENT AS $body$
DECLARE
 changed record;
 earliest bigint;
 current_head bigint;
BEGIN
 FOR changed IN
  SELECT project, min(id) AS first_id FROM changed_parameter_import_rows
  WHERE TG_OP = 'INSERT' OR is_head GROUP BY project ORDER BY project
 LOOP
  PERFORM pg_advisory_xact_lock(hashtextextended('hiops:parameter-import-head:' || TG_TABLE_SCHEMA || ':' || changed.project, 0));
  SELECT id INTO current_head FROM delivery_parameter_import_works
  WHERE project=changed.project AND is_head;
  IF TG_OP = 'INSERT' THEN
   earliest := changed.first_id;
   IF current_head <= earliest THEN
    CONTINUE;
   END IF;
  ELSE
   SELECT id INTO earliest FROM delivery_parameter_import_works
   WHERE project=changed.project ORDER BY id LIMIT 1 FOR UPDATE;
   IF current_head IS NOT DISTINCT FROM earliest THEN
    CONTINUE;
   END IF;
  END IF;
  IF current_head IS NOT NULL THEN
   UPDATE delivery_parameter_import_works SET is_head=false WHERE id=current_head;
  END IF;
  UPDATE delivery_parameter_import_works SET is_head=true WHERE id=earliest;
 END LOOP;
 RETURN NULL;
END $body$;
  $fn$;
  EXECUTE format('CREATE TRIGGER hiops_refresh_parameter_import_after_insert AFTER INSERT ON %I.delivery_parameter_import_works REFERENCING NEW TABLE AS changed_parameter_import_rows FOR EACH STATEMENT EXECUTE FUNCTION %I.hiops_refresh_parameter_import_heads()', cur_schema, cur_schema);
  EXECUTE format('CREATE TRIGGER hiops_refresh_parameter_import_after_delete AFTER DELETE ON %I.delivery_parameter_import_works REFERENCING OLD TABLE AS changed_parameter_import_rows FOR EACH STATEMENT EXECUTE FUNCTION %I.hiops_refresh_parameter_import_heads()', cur_schema, cur_schema);
  EXECUTE format('DROP FUNCTION IF EXISTS %I.%I()', cur_schema, '` + BootstrapTablePrefix + `refresh_service_parameter_import_heads');
 END IF;

 IF EXISTS(
  SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname=cur_schema AND c.relname='delivery_parameter_imports' AND c.relkind='r'
 ) AND EXISTS(
  SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname=cur_schema AND c.relname='delivery_parameter_import_works' AND c.relkind='r'
 ) THEN
  EXECUTE format('DROP TRIGGER IF EXISTS %I ON %I.delivery_parameter_imports', '` + BootstrapTablePrefix + `bridge_service_parameter_import_accept', cur_schema);
  EXECUTE format('DROP TRIGGER IF EXISTS %I ON %I.delivery_parameter_imports', '` + BootstrapTablePrefix + `bridge_service_parameter_import_hide', cur_schema);
  EXECUTE format('DROP TRIGGER IF EXISTS hiops_bridge_parameter_import_accept ON %I.delivery_parameter_imports', cur_schema);
  EXECUTE format('DROP TRIGGER IF EXISTS hiops_bridge_parameter_import_hide ON %I.delivery_parameter_imports', cur_schema);
  EXECUTE $fn$
CREATE OR REPLACE FUNCTION hiops_bridge_parameter_import() RETURNS trigger
 LANGUAGE plpgsql SET search_path FROM CURRENT AS $body$
BEGIN
 IF TG_WHEN = 'BEFORE' THEN
  INSERT INTO delivery_parameter_import_works(project,file_path,version,actor)
  VALUES(NEW.project,NEW.file_path,NEW.version,NEW.actor)
  ON CONFLICT(project,file_path) DO NOTHING;
  IF NOT FOUND THEN
   RETURN NULL;
  END IF;
  RETURN NEW;
 END IF;
 DELETE FROM delivery_parameter_imports WHERE id=NEW.id;
 RETURN NULL;
END $body$;
  $fn$;
  EXECUTE format('CREATE TRIGGER hiops_bridge_parameter_import_accept BEFORE INSERT ON %I.delivery_parameter_imports FOR EACH ROW EXECUTE FUNCTION %I.hiops_bridge_parameter_import()', cur_schema, cur_schema);
  EXECUTE format('CREATE TRIGGER hiops_bridge_parameter_import_hide AFTER INSERT ON %I.delivery_parameter_imports FOR EACH ROW EXECUTE FUNCTION %I.hiops_bridge_parameter_import()', cur_schema, cur_schema);
  EXECUTE format('DROP FUNCTION IF EXISTS %I.%I()', cur_schema, '` + BootstrapTablePrefix + `bridge_service_parameter_import');
 END IF;

 -- Recreate engineering active-run deletion guard triggers against renamed tables.
 IF EXISTS(
  SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname=cur_schema AND c.relname='delivery_projects' AND c.relkind='r'
 ) AND EXISTS(
  SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname=cur_schema AND c.relname='delivery_engineering_runs' AND c.relkind='r'
 ) THEN
  EXECUTE format('DROP TRIGGER IF EXISTS %I ON %I.delivery_projects', '` + BootstrapTablePrefix + `keep_active_engineering', cur_schema);
  EXECUTE format('DROP TRIGGER IF EXISTS hiops_keep_active_engineering ON %I.delivery_projects', cur_schema);
  IF EXISTS(
   SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
   WHERE n.nspname=cur_schema AND c.relname='delivery_service_logs' AND c.relkind='r'
  ) THEN
   EXECUTE format('DROP TRIGGER IF EXISTS %I ON %I.delivery_service_logs', '` + BootstrapTablePrefix + `keep_active_service', cur_schema);
   EXECUTE format('DROP TRIGGER IF EXISTS hiops_keep_active_service ON %I.delivery_service_logs', cur_schema);
  END IF;
  EXECUTE $fn$
CREATE OR REPLACE FUNCTION hiops_engineering_keep_active() RETURNS trigger LANGUAGE plpgsql AS $body$
BEGIN
 IF TG_TABLE_NAME='delivery_projects' THEN
  IF EXISTS(SELECT 1 FROM delivery_engineering_runs WHERE project=OLD.id AND ended IS NULL) THEN
   RAISE EXCEPTION '交付工程还有未终结的任务' USING ERRCODE='23503';
  END IF;
 ELSE
  IF EXISTS(SELECT 1 FROM delivery_engineering_items i JOIN delivery_engineering_runs r ON r.id=i.run_id WHERE i.service=OLD.id AND r.ended IS NULL) THEN
   RAISE EXCEPTION '服务仍属于执行中的交付任务' USING ERRCODE='23503';
  END IF;
 END IF;
 RETURN OLD;
END $body$;
  $fn$;
  EXECUTE format('CREATE TRIGGER hiops_keep_active_engineering BEFORE DELETE ON %I.delivery_projects FOR EACH ROW EXECUTE FUNCTION %I.hiops_engineering_keep_active()', cur_schema, cur_schema);
  IF EXISTS(
   SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
   WHERE n.nspname=cur_schema AND c.relname='delivery_service_logs' AND c.relkind='r'
  ) THEN
   EXECUTE format('CREATE TRIGGER hiops_keep_active_service BEFORE DELETE ON %I.delivery_service_logs FOR EACH ROW EXECUTE FUNCTION %I.hiops_engineering_keep_active()', cur_schema, cur_schema);
  END IF;
  EXECUTE format('DROP FUNCTION IF EXISTS %I.%I()', cur_schema, '` + BootstrapTablePrefix + `engineering_keep_active');
 END IF;

 -- Rename remaining per-environment indexes and sequences carrying old prefixes.
 FOR obj IN
  SELECT c.relname, c.relkind
  FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname=cur_schema AND c.relkind IN ('i','S')
    AND (c.relname LIKE '` + BootstrapTablePrefix + `%' OR c.relname LIKE 'legacy_%' OR c.relname LIKE 'relay_%' OR c.relname LIKE 'deploy_api_call_rules_%' OR c.relname LIKE '` + BootstrapObjectStoreTable + `%' OR c.relname LIKE 'ops_project_category_t%' OR c.relname LIKE 'ops_script_t%' OR c.relname LIKE 'ops_job_t%' OR c.relname LIKE 'ops_job_log_t%' OR c.relname LIKE 'ops_task_t%' OR c.relname LIKE 'ops_task_host_t%' OR c.relname LIKE 'ops_task_log_t%')
  ORDER BY c.relname
 LOOP
  new_name := regexp_replace(obj.relname, '^(` + BootstrapTablePrefix + `|legacy_|relay_)', 'hiops_');
  new_name := replace(new_name, 'deploy_api_call_rules_', 'env_api_call_rules_');
  new_name := replace(new_name, '` + BootstrapObjectStoreTable + `', 'delivery_object_stores');
  new_name := replace(new_name, 'ops_project_category_t', 'delivery_project_categories');
  new_name := replace(new_name, 'ops_script_t', 'ops_scripts');
  new_name := replace(new_name, 'ops_job_log_t', 'ops_job_logs');
  new_name := replace(new_name, 'ops_job_t', 'ops_jobs');
  new_name := replace(new_name, 'ops_task_host_t', 'ops_task_hosts');
  new_name := replace(new_name, 'ops_task_log_t', 'ops_task_logs');
  new_name := replace(new_name, 'ops_task_t', 'ops_tasks');
  IF new_name <> obj.relname AND NOT EXISTS(
   SELECT 1 FROM pg_class c2 JOIN pg_namespace n2 ON n2.oid=c2.relnamespace
   WHERE n2.nspname=cur_schema AND c2.relname=new_name
  ) THEN
   IF obj.relkind = 'i' THEN
    EXECUTE format('ALTER INDEX %I.%I RENAME TO %I', cur_schema, obj.relname, new_name);
   ELSE
    EXECUTE format('ALTER SEQUENCE %I.%I RENAME TO %I', cur_schema, obj.relname, new_name);
   END IF;
  END IF;
 END LOOP;
END $$;
`

// ControlTableRenamesDDL merges retired control-plane tables into their unified targets,
// renames all remaining control-plane tables/views/functions/triggers/indexes/sequences
// to their canonical hiops names (P4-12, Migration v140).
const ControlTableRenamesDDL = `
DO $$
DECLARE
 pairs text[][] := ARRAY[
  ARRAY['account_credentials', 'iam_account_credentials'],
  ARRAY['api_minute_stats', 'observe_api_minute_stats'],
  ARRAY['change_batches', 'release_change_batches'],
  ARRAY['change_command_keys', 'release_change_command_keys'],
  ARRAY['change_decisions', 'release_change_decisions'],
  ARRAY['change_plans', 'release_change_plans'],
  ARRAY['incident_history', 'observe_incident_histories'],
  ARRAY['inventory_assets', 'cmdb_inventory_assets'],
  ARRAY['inventory_commands', 'cmdb_command_keys'],
  ARRAY['inventory_groups', 'cmdb_inventory_groups'],
  ARRAY['inventory_models', 'cmdb_inventory_models'],
  ARRAY['inventory_requests', 'approval_resource_requests'],
  ARRAY['legacy_portal_project_apps', 'env_portal_app_oids'],
  ARRAY['` + BootstrapTablePrefix + `access_members', 'iam_policy_members'],
  ARRAY['` + BootstrapTablePrefix + `access_permissions', 'iam_policy_permissions'],
  ARRAY['` + BootstrapTablePrefix + `access_role_permissions', 'iam_policy_role_permissions'],
  ARRAY['` + BootstrapTablePrefix + `access_roles', 'iam_policy_roles'],
  ARRAY['` + BootstrapTablePrefix + `access_rules', 'iam_policy_rules'],
  ARRAY['` + BootstrapTablePrefix + `environment_bindings', 'iam_policy_env_bindings'],
  ARRAY['` + BootstrapTablePrefix + `environment_registry', 'env_registries'],
  ARRAY['` + BootstrapTablePrefix + `environment_storage', 'env_storages'],
  ARRAY['` + BootstrapTablePrefix + `maintenance_windows', 'env_maintenance_windows'],
  ARRAY['` + BootstrapTablePrefix + `menu_item', 'iam_menu_overrides'],
  ARRAY['` + BootstrapTablePrefix + `operation_risk_grants', 'approval_risk_grants'],
  ARRAY['` + BootstrapTablePrefix + `operation_risk_orders', 'approval_risk_orders'],
  ARRAY['` + BootstrapTablePrefix + `platform_installs', 'upgrade_platform_installs'],
  ARRAY['` + BootstrapTablePrefix + `platform_upgrade_events', 'upgrade_events'],
  ARRAY['` + BootstrapTablePrefix + `platform_upgrades', 'upgrade_records'],
  ARRAY['memberships', 'iam_memberships'],
  ARRAY['nodes', 'node_agents'],
  ARRAY['oidc_pending', 'iam_oidc_states'],
  ARRAY['ops_incidents', 'observe_incidents'],
  ARRAY['project_apps', 'env_apps'],
  ARRAY['project_environments', 'env_targets'],
  ARRAY['project_schedules', 'flow_schedules'],
  ARRAY['projects', 'env_environments'],
  ARRAY['relay_node_agent_boot_observations', 'node_agent_boot_observations'],
  ARRAY['relay_node_agent_candidates', 'node_agent_candidates'],
  ARRAY['relay_node_agent_installs', 'node_agent_installs'],
  ARRAY['relay_node_enrollments', 'node_enrollments'],
  ARRAY['relay_node_lifecycle', 'node_service_operations'],
  ARRAY['relay_node_peer_permits', 'node_peer_permits'],
  ARRAY['relay_node_peer_probes', 'node_peer_probes'],
  ARRAY['relay_release_events', 'release_events'],
  ARRAY['relay_release_installations', 'release_installations'],
  ARRAY['relay_release_receipts', 'release_receipts'],
  ARRAY['relay_release_tasks', 'release_tasks'],
  ARRAY['relay_releases', 'release_records'],
  ARRAY['relay_schema_versions', 'store_schema_versions'],
  ARRAY['schedule_occurrences', 'flow_schedule_occurrences'],
  ARRAY['sessions', 'iam_sessions'],
  ARRAY['users', 'iam_users']
 ];
 pair text[];
 cur_schema text := current_schema();
 has_old boolean;
 has_new boolean;
 op_role_id text;
 max_num bigint;
 obj record;
 new_name text;
BEGIN
 -- 1. Merge legacy operation risk policies into unified approval_policies and drop legacy table.
 IF EXISTS(
  SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname=cur_schema AND c.relname='` + BootstrapTablePrefix + `operation_risk_policies' AND c.relkind='r'
 ) THEN
  IF EXISTS(
   SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
   WHERE n.nspname=cur_schema AND c.relname='approval_policies' AND c.relkind='r'
  ) THEN
   EXECUTE format($sql$
    INSERT INTO %I.approval_policies(project_id, operation, enabled, ttl_hours, updated_by, updated_at)
    SELECT project_id,
     CASE operation
      WHEN 'ops.basic.sendfile' THEN 'file.dispatch'
      WHEN 'ops.basic.pushfile' THEN 'file.collect'
      WHEN 'ops.basic.runscript' THEN 'command.run'
      ELSE operation
     END,
     enabled, 24, updated_by, updated_at
    FROM %I.%I
    ON CONFLICT (project_id, operation) DO NOTHING
   $sql$, cur_schema, cur_schema, '` + BootstrapTablePrefix + `operation_risk_policies');
  END IF;
  EXECUTE format('DROP TABLE %I.%I CASCADE', cur_schema, '` + BootstrapTablePrefix + `operation_risk_policies');
 END IF;

 -- 2. Merge account directory extension fields into users (renamed to iam_users below).
 IF EXISTS(
  SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname=cur_schema AND c.relname='users' AND c.relkind='r'
 ) THEN
  EXECUTE format('ALTER TABLE %I.users ADD COLUMN IF NOT EXISTS account_number bigint GENERATED BY DEFAULT AS IDENTITY', cur_schema);
  EXECUTE format('ALTER TABLE %I.users ADD COLUMN IF NOT EXISTS department text NOT NULL DEFAULT ''''', cur_schema);
  EXECUTE format('ALTER TABLE %I.users ADD COLUMN IF NOT EXISTS description text NOT NULL DEFAULT ''''', cur_schema);
  EXECUTE format('ALTER TABLE %I.users ADD COLUMN IF NOT EXISTS created_at timestamptz NOT NULL DEFAULT now()', cur_schema);
  EXECUTE format('ALTER TABLE %I.users ADD COLUMN IF NOT EXISTS updated_at timestamptz NOT NULL DEFAULT now()', cur_schema);
  EXECUTE format('DROP TRIGGER IF EXISTS %I ON %I.users', 'give_` + BootstrapTablePrefix + `account_number', cur_schema);
  EXECUTE format('DROP FUNCTION IF EXISTS %I.%I()', cur_schema, '` + BootstrapTablePrefix + `account_number');
  IF EXISTS(
   SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
   WHERE n.nspname=cur_schema AND c.relname='` + BootstrapTablePrefix + `account_directory' AND c.relkind='r'
  ) THEN
   EXECUTE format('SELECT COALESCE(max(number), 0) FROM %I.%I', cur_schema, '` + BootstrapTablePrefix + `account_directory') INTO max_num;
   -- Move any auto-assigned numbers out of the way before copying exact legacy directory numbers.
   EXECUTE format('UPDATE %I.users SET account_number = -(abs(account_number) + $1 + 1000) WHERE account_number IS NOT NULL', cur_schema) USING max_num;
   EXECUTE format($sql$
    UPDATE %I.users u
    SET account_number = d.number,
        department = d.department,
        description = d.description,
        created_at = d.created_at,
        updated_at = d.updated_at
    FROM %I.%I d
    WHERE u.id = d.user_id
   $sql$, cur_schema, cur_schema, '` + BootstrapTablePrefix + `account_directory');
   EXECUTE format('SELECT COALESCE(max(account_number), 0) FROM %I.users WHERE account_number > 0', cur_schema) INTO max_num;
   IF max_num > 0 THEN
    EXECUTE format('SELECT setval(pg_get_serial_sequence(''%I.users'', ''account_number''), $1, true)', cur_schema) USING max_num;
   END IF;
   EXECUTE format('UPDATE %I.users SET account_number = nextval(pg_get_serial_sequence(''%I.users'', ''account_number'')) WHERE account_number IS NULL OR account_number <= 0', cur_schema, cur_schema);
   EXECUTE format('DROP TABLE %I.%I CASCADE', cur_schema, '` + BootstrapTablePrefix + `account_directory');
  END IF;
  EXECUTE format('CREATE UNIQUE INDEX IF NOT EXISTS iam_users_account_number_uidx ON %I.users(account_number)', cur_schema);
 END IF;

 -- 3. Merge app_deploy_grants into iam_bindings (application scope) and drop legacy table.
 IF EXISTS(
  SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname=cur_schema AND c.relname='app_deploy_grants' AND c.relkind='r'
 ) THEN
  IF EXISTS(
   SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
   WHERE n.nspname=cur_schema AND c.relname='iam_bindings' AND c.relkind='r'
  ) AND EXISTS(
   SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
   WHERE n.nspname=cur_schema AND c.relname='iam_roles' AND c.relkind='r'
  ) THEN
   EXECUTE format($sql$
    INSERT INTO %I.iam_roles(id,code,name,scope_type,builtin,description,created_by,updated_by)
    VALUES('role-env_operator','env_operator','环境运维','environment',true,'环境日常发布与运维操作','system','system')
    ON CONFLICT(code) DO NOTHING
   $sql$, cur_schema);
   EXECUTE format('SELECT id FROM %I.iam_roles WHERE code=''env_operator''', cur_schema) INTO op_role_id;
   IF op_role_id IS NOT NULL THEN
    EXECUTE format($sql$
     INSERT INTO %I.iam_bindings(id,subject_type,subject_id,role_id,scope_type,scope_env_id,scope_id,created_by)
     SELECT 'bind-app-' || g.project_id || '-' || g.application || '-' || g.user_id,
            'user', g.user_id, $1, 'application', g.project_id, g.application, 'migration'
     FROM %I.app_deploy_grants g
     ON CONFLICT (subject_type,subject_id,role_id,scope_type,scope_env_id,scope_id) DO NOTHING
    $sql$, cur_schema, cur_schema) USING op_role_id;
   END IF;
  END IF;
  EXECUTE format('DROP TABLE %I.app_deploy_grants CASCADE', cur_schema);
 END IF;

 -- 4. Drop legacy effective permissions view before renaming its backing tables.
 EXECUTE format('DROP VIEW IF EXISTS %I.%I', cur_schema, '` + BootstrapTablePrefix + `effective_permissions');

 -- 5. Rename all control-plane tables.
 FOREACH pair SLICE 1 IN ARRAY pairs LOOP
  SELECT EXISTS(
   SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
   WHERE n.nspname=cur_schema AND c.relname=pair[1] AND c.relkind IN ('r','p')
  ), EXISTS(
   SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
   WHERE n.nspname=cur_schema AND c.relname=pair[2] AND c.relkind IN ('r','p')
  ) INTO has_old, has_new;
  IF has_old AND NOT has_new THEN
   EXECUTE format('ALTER TABLE %I.%I RENAME TO %I', cur_schema, pair[1], pair[2]);
  END IF;
 END LOOP;

 -- 6. Recreate policy effective permissions view against renamed tables.
 IF EXISTS(
  SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname=cur_schema AND c.relname='iam_policy_members' AND c.relkind='r'
 ) THEN
  EXECUTE format($view$
   CREATE OR REPLACE VIEW %I.iam_policy_effective_permissions AS
    SELECT DISTINCT m.env, m.user_id, p.id AS perm_id, p.code
    FROM %I.iam_policy_members m
    JOIN %I.iam_policy_roles r ON (r.env, r.id) = (m.env, m.role_id)
    JOIN %I.iam_policy_role_permissions g ON (g.env, g.role_id) = (r.env, r.id)
    JOIN %I.iam_policy_permissions p ON (p.env, p.id) = (g.env, g.perm_id)
    WHERE r.enabled
  $view$, cur_schema, cur_schema, cur_schema, cur_schema, cur_schema);
 END IF;

 -- 7. Recreate control-plane trigger functions against renamed tables and drop old names.
 IF EXISTS(
  SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname=cur_schema AND c.relname='env_environments' AND c.relkind='r'
 ) AND EXISTS(
  SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname=cur_schema AND c.relname='env_targets' AND c.relkind='r'
 ) THEN
  EXECUTE format('DROP TRIGGER IF EXISTS initialize_relay_environments ON %I.env_environments', cur_schema);
  EXECUTE format('DROP TRIGGER IF EXISTS initialize_env_targets ON %I.env_environments', cur_schema);
  EXECUTE $fn$
CREATE OR REPLACE FUNCTION initialize_project_environments() RETURNS trigger LANGUAGE plpgsql AS $body$
BEGIN
 IF NEW.environment_default_target IS NOT NULL THEN
  INSERT INTO env_targets(project_id,slug,name,protected)
  VALUES(NEW.id,NEW.environment_default_target,NEW.name,NEW.environment_class='production');
 ELSE
  INSERT INTO env_targets(project_id,slug,name,protected)
  VALUES(NEW.id,'production','生产环境',true),(NEW.id,'staging','预发布',false),(NEW.id,'development','开发环境',false)
  ON CONFLICT DO NOTHING;
 END IF;
 RETURN NEW;
END $body$;
  $fn$;
  EXECUTE format('CREATE TRIGGER initialize_env_targets AFTER INSERT ON %I.env_environments FOR EACH ROW EXECUTE FUNCTION %I.initialize_project_environments()', cur_schema, cur_schema);
 END IF;

 IF EXISTS(
  SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname=cur_schema AND c.relname='env_environments' AND c.relkind='r'
 ) AND EXISTS(
  SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname=cur_schema AND c.relname='env_portal_app_oids' AND c.relkind='r'
 ) THEN
  EXECUTE format('DROP TRIGGER IF EXISTS legacy_portal_identify_project ON %I.env_environments', cur_schema);
  EXECUTE format('DROP TRIGGER IF EXISTS hiops_portal_identify_environment ON %I.env_environments', cur_schema);
  EXECUTE format('DROP FUNCTION IF EXISTS %I.legacy_portal_identify_project()', cur_schema);
  EXECUTE $fn$
CREATE OR REPLACE FUNCTION hiops_portal_identify_environment() RETURNS trigger LANGUAGE plpgsql AS $body$
BEGIN
 INSERT INTO env_portal_app_oids(project_id) VALUES(NEW.id) ON CONFLICT DO NOTHING;
 RETURN NEW;
END $body$;
  $fn$;
  EXECUTE format('CREATE TRIGGER hiops_portal_identify_environment AFTER INSERT ON %I.env_environments FOR EACH ROW EXECUTE FUNCTION %I.hiops_portal_identify_environment()', cur_schema, cur_schema);
 END IF;

 IF EXISTS(
  SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname=cur_schema AND c.relname='release_records' AND c.relkind='r'
 ) AND EXISTS(
  SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname=cur_schema AND c.relname='release_change_plans' AND c.relkind='r'
 ) AND EXISTS(
  SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname=cur_schema AND c.relname='env_targets' AND c.relkind='r'
 ) THEN
  EXECUTE format('DROP TRIGGER IF EXISTS relay_production_change ON %I.release_records', cur_schema);
  EXECUTE format('DROP TRIGGER IF EXISTS hiops_production_change ON %I.release_records', cur_schema);
  EXECUTE format('DROP FUNCTION IF EXISTS %I.relay_enforce_production_plan()', cur_schema);
  EXECUTE $fn$
CREATE OR REPLACE FUNCTION hiops_enforce_production_plan() RETURNS trigger LANGUAGE plpgsql AS $body$
DECLARE
 p release_change_plans%ROWTYPE;
 plan_id text;
BEGIN
 IF lower(NEW.environment) <> 'production' AND NOT EXISTS(SELECT 1 FROM env_targets WHERE project_id=NEW.project_id AND slug=NEW.environment AND protected) THEN
  RETURN NEW;
 END IF;
 plan_id := coalesce(nullif(current_setting('hiops.change_plan', true), ''), nullif(current_setting('relay.change_plan', true), ''));
 SELECT * INTO p FROM release_change_plans WHERE id=plan_id AND project_id=NEW.project_id FOR UPDATE;
 IF NOT FOUND OR p.state NOT IN ('approved','paused') OR p.spec->>'application' <> NEW.application OR
  p.spec->>'artifactId' <> NEW.artifact_id OR p.spec->>'configVersionId' <> NEW.config_version_id OR p.spec->>'environment' <> NEW.environment THEN
  RAISE EXCEPTION '生产发布必须通过已批准的变更单' USING ERRCODE='23514', CONSTRAINT='hiops_production_change';
 END IF;
 RETURN NEW;
END $body$;
  $fn$;
  EXECUTE format('CREATE TRIGGER hiops_production_change BEFORE INSERT ON %I.release_records FOR EACH ROW EXECUTE FUNCTION %I.hiops_enforce_production_plan()', cur_schema, cur_schema);
 END IF;

 IF EXISTS(
  SELECT 1 FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace
  WHERE n.nspname=cur_schema AND p.proname='deny_frozen_overwrite'
 ) THEN
  EXECUTE $fn$
CREATE OR REPLACE FUNCTION deny_frozen_overwrite() RETURNS trigger LANGUAGE plpgsql AS $body$
BEGIN
 RAISE EXCEPTION '已固定的版本或决策记录不可覆盖' USING ERRCODE='23514', CONSTRAINT='hiops_immutable_revision';
END $body$;
  $fn$;
 END IF;

 -- 8. Rename remaining control-plane indexes and sequences carrying old prefixes.
 FOR obj IN
  SELECT c.relname, c.relkind
  FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname=cur_schema AND c.relkind IN ('i','S')
    AND (c.relname LIKE '` + BootstrapTablePrefix + `%' OR c.relname LIKE 'legacy_%' OR c.relname LIKE 'relay_%')
  ORDER BY c.relname
 LOOP
  new_name := regexp_replace(obj.relname, '^(` + BootstrapTablePrefix + `|legacy_|relay_)', 'hiops_');
  IF new_name <> obj.relname AND NOT EXISTS(
   SELECT 1 FROM pg_class c2 JOIN pg_namespace n2 ON n2.oid=c2.relnamespace
   WHERE n2.nspname=cur_schema AND c2.relname=new_name
  ) THEN
   IF obj.relkind = 'i' THEN
    EXECUTE format('ALTER INDEX %I.%I RENAME TO %I', cur_schema, obj.relname, new_name);
   ELSE
    EXECUTE format('ALTER SEQUENCE %I.%I RENAME TO %I', cur_schema, obj.relname, new_name);
   END IF;
  END IF;
 END LOOP;
END $$;
`

// UnifyEnvSchemasDDL renames legacy-prefixed per-environment schemas to env_*
// and moves all 94 per-environment tables and 8 per-environment trigger functions for
// the installed environment out of the control schema into its own env_<hash> schema
// (or drops empty per-env tables from the control schema on fresh installs so the
// control schema strictly holds only control-plane objects). (P4-12, Migration v141).
const UnifyEnvSchemasDDL = `
DO $$
DECLARE
 env_tables text[] := ARRAY[
  'cmdb_account_hosts','cmdb_accounts','cmdb_association_types','cmdb_associations',
  'cmdb_dynamic_groups','cmdb_instances','cmdb_inventory_snapshots','cmdb_model_columns',
  'cmdb_model_groups','cmdb_models','cmdb_processes','cmdb_topology_levels','cmdb_topology_nodes',
  'config_client_credits','config_client_keys','config_dictionaries','config_file_revisions',
  'config_files','config_item_histories','config_items','config_label_groups','config_labels',
  'config_master_data','config_monitor_views',
  'delivery_artifact_rules','delivery_artifact_rulesets','delivery_cert_parameters',
  'delivery_engineering_items','delivery_engineering_runs','delivery_engineering_schedules',
  'delivery_manual_parts','delivery_manual_uploads','delivery_object_stores',
  'delivery_package_items','delivery_package_versions','delivery_package_works',
  'delivery_parameter_import_works','delivery_parameter_imports','delivery_parameter_versions',
  'delivery_project_categories','delivery_project_progresses','delivery_project_schedules',
  'delivery_projects','delivery_service_histories','delivery_service_logs',
  'delivery_service_specifications','delivery_services','delivery_snapshot_keys',
  'delivery_specification_histories','delivery_template_works','delivery_third_party_packages',
  'deploy_run_group_stacks','deploy_run_group_versions','deploy_run_groups','deploy_runtime_works',
  'deploy_stack_config_works','deploy_stack_entries','deploy_stack_groups','deploy_stack_logs',
  'deploy_stack_tasks','deploy_stacks','deploy_template_stack_checks','deploy_template_stack_commands',
  'deploy_template_versions','deploy_templates',
  'env_api_call_rules',
  'gateway_calls','gateway_rate_counters','gateway_rules','gateway_upstreams',
  'node_basic_salt_ops','node_basic_salt_targets','node_salt_file_backups','node_salt_file_jobs',
  'node_salt_file_rules','node_salt_file_targets','node_salt_masters','node_salt_minion_bindings',
  'node_salt_op_jobs','node_salt_op_targets',
  'ops_basic_jobs','ops_basic_targets','ops_job_logs','ops_jobs','ops_node_script_sync',
  'ops_script_registry_meta','ops_scripts','ops_task_hosts','ops_task_logs','ops_tasks',
  'software_artifacts','software_transfer_batches','software_transfer_chunks','software_transfer_files'
 ];
 env_funcs text[] := ARRAY[
  'clean_manual_artifact_upload',
  'deny_immutable_release_artifact',
  'hiops_bridge_parameter_import',
  'hiops_deny_config_history_overwrite',
  'hiops_deny_config_revision_update',
  'hiops_engineering_keep_active',
  'hiops_refresh_parameter_import_heads',
  'ops_script_reset_approval'
 ];
 cur_schema text := current_schema();
 legacy_prefix text := '` + BootstrapEnvSchemaPrefix + `';
 rec record;
 fn_rec record;
 new_ns text;
 inst_env text;
 inst_ns text;
 tbl text;
 fn text;
 has_inst_env boolean;
 has_inst_storage boolean;
BEGIN
 -- 1. Rename existing legacy-prefixed environment schemas registered in env_storages.
 IF EXISTS(
  SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname=cur_schema AND c.relname='env_storages' AND c.relkind='r'
 ) THEN
  FOR rec IN
   EXECUTE format('SELECT environment_id, namespace FROM %I.env_storages WHERE starts_with(namespace, $1) ORDER BY environment_id', cur_schema)
   USING legacy_prefix
  LOOP
   new_ns := '` + EnvSchemaPrefix + `' || substr(rec.namespace, length(legacy_prefix) + 1);
   IF EXISTS(SELECT 1 FROM pg_namespace WHERE nspname = rec.namespace)
      AND NOT EXISTS(SELECT 1 FROM pg_namespace WHERE nspname = new_ns) THEN
    EXECUTE format('ALTER SCHEMA %I RENAME TO %I', rec.namespace, new_ns);
   END IF;
   EXECUTE format('UPDATE %I.env_storages SET namespace = $1 WHERE environment_id = $2', cur_schema)
    USING new_ns, rec.environment_id;
   FOR fn_rec IN
    SELECT p.proname, pg_catalog.pg_get_function_identity_arguments(p.oid) AS args
    FROM pg_catalog.pg_proc p
    JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
    WHERE n.nspname = new_ns AND p.proconfig IS NOT NULL
      AND EXISTS (SELECT 1 FROM unnest(p.proconfig) cfg WHERE cfg LIKE 'search_path=%')
   LOOP
    EXECUTE format('ALTER FUNCTION %I.%I(%s) SET search_path TO %I, pg_catalog', new_ns, fn_rec.proname, fn_rec.args, new_ns);
   END LOOP;
  END LOOP;
 END IF;

 -- 2. Move the installed environment's per-environment tables out of cur_schema into env_<hash>,
 --    or drop empty per-environment tables on a fresh database so cur_schema holds only control tables.
 inst_env := coalesce(nullif(current_setting('hiops.installed_environment', true), ''), 'main');
 inst_ns := '` + EnvSchemaPrefix + `' || substr(encode(sha256(convert_to(cur_schema, 'UTF8') || decode('00', 'hex') || convert_to(inst_env, 'UTF8')), 'hex'), 1, 32);

 SELECT EXISTS(
  SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname=cur_schema AND c.relname='env_environments' AND c.relkind='r'
 ) INTO has_inst_env;
 IF has_inst_env THEN
  EXECUTE format('SELECT EXISTS(SELECT 1 FROM %I.env_environments WHERE id = $1)', cur_schema)
   INTO has_inst_env USING inst_env;
 END IF;

 SELECT EXISTS(
  SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname=cur_schema AND c.relname='env_storages' AND c.relkind='r'
 ) INTO has_inst_storage;
 IF has_inst_storage THEN
  EXECUTE format('SELECT EXISTS(SELECT 1 FROM %I.env_storages WHERE environment_id = $1)', cur_schema)
   INTO has_inst_storage USING inst_env;
 END IF;

 IF has_inst_env AND NOT has_inst_storage THEN
  EXECUTE format('CREATE SCHEMA IF NOT EXISTS %I', inst_ns);
  FOREACH tbl IN ARRAY env_tables LOOP
   IF EXISTS(
    SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
    WHERE n.nspname=cur_schema AND c.relname=tbl AND c.relkind IN ('r','p')
   ) AND NOT EXISTS(
    SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
    WHERE n.nspname=inst_ns AND c.relname=tbl AND c.relkind IN ('r','p')
   ) THEN
    EXECUTE format('ALTER TABLE %I.%I SET SCHEMA %I', cur_schema, tbl, inst_ns);
   END IF;
  END LOOP;
  FOREACH fn IN ARRAY env_funcs LOOP
   IF EXISTS(
    SELECT 1 FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace
    WHERE n.nspname=cur_schema AND p.proname=fn
   ) AND NOT EXISTS(
    SELECT 1 FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace
    WHERE n.nspname=inst_ns AND p.proname=fn
   ) THEN
    EXECUTE format('ALTER FUNCTION %I.%I() SET SCHEMA %I', cur_schema, fn, inst_ns);
   END IF;
  END LOOP;
  FOR fn_rec IN
   SELECT p.proname, pg_catalog.pg_get_function_identity_arguments(p.oid) AS args
   FROM pg_catalog.pg_proc p
   JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
   WHERE n.nspname = inst_ns AND p.proconfig IS NOT NULL
     AND EXISTS (SELECT 1 FROM unnest(p.proconfig) cfg WHERE cfg LIKE 'search_path=%')
  LOOP
   EXECUTE format('ALTER FUNCTION %I.%I(%s) SET search_path TO %I, pg_catalog', inst_ns, fn_rec.proname, fn_rec.args, inst_ns);
  END LOOP;
  EXECUTE format('INSERT INTO %I.env_storages(environment_id, namespace, schema_version) VALUES($1, $2, 141) ON CONFLICT (environment_id) DO UPDATE SET namespace = EXCLUDED.namespace, schema_version = GREATEST(env_storages.schema_version, EXCLUDED.schema_version)', cur_schema)
   USING inst_env, inst_ns;
 ELSE
  -- Fresh DB or already-migrated DB: ensure no per-environment tables or functions remain in cur_schema.
  FOREACH tbl IN ARRAY env_tables LOOP
   IF EXISTS(
    SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
    WHERE n.nspname=cur_schema AND c.relname=tbl AND c.relkind IN ('r','p')
   ) THEN
    EXECUTE format('DROP TABLE %I.%I CASCADE', cur_schema, tbl);
   END IF;
  END LOOP;
  FOREACH fn IN ARRAY env_funcs LOOP
   IF EXISTS(
    SELECT 1 FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace
    WHERE n.nspname=cur_schema AND p.proname=fn
   ) THEN
    EXECUTE format('DROP FUNCTION %I.%I() CASCADE', cur_schema, fn);
   END IF;
  END LOOP;
 END IF;
END $$;
`
