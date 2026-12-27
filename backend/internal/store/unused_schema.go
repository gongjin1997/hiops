package store

// 下面两条迁移删掉没有程序在用的表和列。旧数据不搬，升级前先备份，见运维手册「升级」。

// DropUnusedControl 对应迁移 202，处理控制库。
//   - 旧资产清单单独记过退役，先写到节点上再删清单；主机台账和使用登记不受影响。
//   - 变更单已经下线：编排里还没做完的变更步骤记为失败，整次运行随后正常结束。
//   - 权限只看成员级别和平台管理员标记，角色、绑定、用户组和收窄策略都不再参与判断。
//   - 只属于某个环境的产品版本是清单第 1 版引入的，引入入口已经下线，删掉；其余版本全平台共用，不再记归属。
//   - 推断出来的现网台账没有人确认过，删掉；部署、对账得到的留着。
const DropUnusedControl = `
UPDATE node_agents n SET retired_at=a.retired_at FROM cmdb_inventory_assets a
 WHERE a.project_id=n.project_id AND a.node_id=n.id AND a.retired_at IS NOT NULL AND n.retired_at IS NULL;
DROP TABLE cmdb_inventory_assets,cmdb_inventory_groups,cmdb_inventory_models;

UPDATE flow_steps SET state='failed',reason='变更单已经下线' WHERE kind='change' AND state IN ('pending','waiting','running');
ALTER TABLE flow_steps DROP COLUMN change_id;
DROP TABLE release_change_plans,release_change_batches,release_change_command_keys,release_change_decisions;
DROP FUNCTION hiops_change_plan_approved_immutable();

DROP VIEW iam_policy_effective_permissions;
DROP TABLE iam_bindings,iam_role_permissions,iam_roles,iam_group_members,iam_groups,iam_policies,
 iam_policy_env_bindings,iam_policy_members,iam_policy_permissions,iam_policy_role_permissions,iam_policy_roles,iam_policy_rules,
 iam_menu_overrides,iam_service_accounts,iam_account_credentials;
DELETE FROM iam_tokens WHERE owner_type='service_account';
ALTER TABLE iam_sso_providers DROP COLUMN group_mapping;
ALTER TABLE env_environments DROP COLUMN change_approval_required;
DELETE FROM delivery_product_versions WHERE scope<>'platform';
ALTER TABLE delivery_product_versions DROP COLUMN scope,DROP COLUMN env_id,DROP COLUMN format_version,ADD UNIQUE (product,version);
ALTER TABLE delivery_v2_projects DROP COLUMN approved_change_id,DROP COLUMN approved_by,DROP COLUMN approved_at,DROP COLUMN plan_json;

DROP TABLE approval_policies,approval_notifications,approval_notification_channels,approval_webhook_deliveries,
 approval_risk_grants,approval_risk_orders;

DROP TRIGGER hiops_portal_identify_environment ON env_environments;
DROP FUNCTION hiops_portal_identify_environment();
DROP TABLE env_portal_app_oids,env_maintenance_windows,upgrade_migration_checkpoints;

DELETE FROM delivery_live_inventory WHERE source_status='inferred';
ALTER TABLE delivery_live_inventory DROP COLUMN source_status,DROP COLUMN confirmed_by,DROP COLUMN confirmed_at;
ALTER TABLE node_agents DROP COLUMN poll_protocol,DROP COLUMN last_legacy_poll_at,DROP COLUMN script_legacy_imported;
DROP TABLE ops_env_script_registry_state;
ALTER TABLE node_enrollments DROP COLUMN cmdb_app,DROP COLUMN cmdb_asset;
DELETE FROM system_settings WHERE key='retention.inventory_snapshot_days';
`

// DropUnusedEnvironment 对应迁移 203，处理每个环境自己的库。
// 软件仓库只剩上传的制品和随产品版本搬来的齐套文件。模板附件、手工登记的仓库文件和软件版本已经没有入口，删掉；
// 手工登记的文件连同它在内置对象存储里的内容一起删。
const DropUnusedEnvironment = `
DROP TABLE delivery_engineering_items,delivery_engineering_runs,delivery_engineering_schedules,
 delivery_projects,delivery_project_categories,delivery_project_progresses,delivery_project_schedules,
 delivery_services,delivery_service_histories,delivery_service_logs,delivery_service_specifications,delivery_specification_histories,
 delivery_package_items,delivery_package_versions,delivery_package_works,delivery_third_party_packages,
 delivery_parameter_import_works,delivery_parameter_imports,delivery_snapshot_keys,delivery_template_works,
 delivery_artifact_rulesets,delivery_artifact_rules,delivery_manual_parts,delivery_manual_uploads,
 deploy_runtime_works,software_transfer_batches,software_transfer_chunks,
 config_client_credits,config_client_keys,config_label_groups,config_monitor_views,
 delivery_cert_parameters,delivery_object_stores,ops_task_logs,cmdb_inventory_snapshots,
 deploy_run_group_stacks,deploy_run_group_versions,deploy_stack_config_works,deploy_stack_entries,deploy_stack_groups,
 deploy_stack_logs,deploy_stack_tasks;
DELETE FROM deploy_stacks WHERE family<>'dp_stack_v1';
DELETE FROM deploy_run_groups WHERE family='dp_appmodelgroup_t';
DROP FUNCTION hiops_engineering_keep_active(),hiops_bridge_parameter_import(),hiops_refresh_parameter_import_heads();
DROP TRIGGER removed_manual_software_artifact ON software_artifacts;
DROP FUNCTION clean_manual_artifact_upload();
DELETE FROM software_transfer_files f USING software_artifacts a
 WHERE a.artifact_type='manual_upload' AND f.appid=a.app_id AND f.pathname='/'||a.storage_location;
DELETE FROM software_artifacts WHERE artifact_type NOT IN ('release','kitting');
ALTER TABLE software_artifacts DROP CONSTRAINT software_artifacts_artifact_type_check,ALTER COLUMN artifact_type SET DEFAULT 'release',
 ADD CHECK (artifact_type IN ('release','kitting'));
ALTER TABLE gateway_rules DROP COLUMN auth_service_accounts;
ALTER TABLE ops_scripts DROP COLUMN outputs,DROP COLUMN script_owner;
ALTER TABLE ops_jobs DROP COLUMN exce_app,DROP COLUMN global_params;
ALTER TABLE ops_tasks DROP COLUMN task_params;
ALTER TABLE delivery_parameter_versions DROP COLUMN batch_id;
`
