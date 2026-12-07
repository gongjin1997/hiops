package platform

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"liveops/internal/legacyagent"
	"liveops/internal/legacyappmodel"
	"liveops/internal/legacycmdb"
	"liveops/internal/legacyconfig"
	"liveops/internal/legacyconfigcenter"
	"liveops/internal/legacydelivery"
	"liveops/internal/legacyruntime"
	"liveops/internal/legacysoftware"
	"liveops/internal/legacysystem"
	"liveops/internal/legacytransfer"
)

type schemaMigration struct {
	version        int
	name, ddl      string
	perEnvironment bool
}

const integritySchema = `
CREATE UNIQUE INDEX IF NOT EXISTS immutable_config_head ON config_sets(project_id,id);
INSERT INTO config_sets(id,project_id,name,environment,current_version)
 SELECT DISTINCT ON (v.project_id,v.config_id) v.config_id,v.project_id,v.name,v.environment,v.version FROM config_versions v
 WHERE NOT EXISTS(SELECT 1 FROM config_sets h WHERE h.id=v.config_id) ORDER BY v.project_id,v.config_id,v.version DESC ON CONFLICT DO NOTHING;
ALTER TABLE config_versions ADD CONSTRAINT config_revision_head FOREIGN KEY(project_id,config_id) REFERENCES config_sets(project_id,id);
ALTER TABLE config_sets ADD CONSTRAINT config_head_environment FOREIGN KEY(project_id,environment) REFERENCES project_environments(project_id,slug);
ALTER TABLE nodes ADD CONSTRAINT catalog_node_environment FOREIGN KEY(project_id,environment) REFERENCES project_environments(project_id,slug);
CREATE UNIQUE INDEX IF NOT EXISTS node_project_identity ON nodes(project_id,id);
ALTER TABLE inventory_assets ADD CONSTRAINT asset_node_project FOREIGN KEY(project_id,node_id) REFERENCES nodes(project_id,id);
ALTER TABLE inventory_assets ADD CONSTRAINT asset_environment FOREIGN KEY(project_id,environment) REFERENCES project_environments(project_id,slug);
CREATE UNIQUE INDEX IF NOT EXISTS config_project_version_identity ON config_versions(project_id,id);
CREATE UNIQUE INDEX IF NOT EXISTS artifact_project_identity ON artifacts(project_id,id);
ALTER TABLE relay_releases ADD CONSTRAINT release_project_config FOREIGN KEY(project_id,config_version_id) REFERENCES config_versions(project_id,id);
ALTER TABLE relay_releases ADD CONSTRAINT release_project_artifact FOREIGN KEY(project_id,artifact_id) REFERENCES artifacts(project_id,id);
CREATE UNIQUE INDEX IF NOT EXISTS release_project_identity ON relay_releases(project_id,id);
ALTER TABLE flow_steps ADD CONSTRAINT flow_release_project FOREIGN KEY(project_id,release_id) REFERENCES relay_releases(project_id,id);
CREATE UNIQUE INDEX IF NOT EXISTS change_project_identity ON change_plans(project_id,id);
ALTER TABLE flow_steps ADD CONSTRAINT flow_change_project FOREIGN KEY(project_id,change_id) REFERENCES change_plans(project_id,id);
CREATE OR REPLACE FUNCTION deny_frozen_overwrite() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
 RAISE EXCEPTION '已固定的版本或决策记录不可覆盖' USING ERRCODE='23514',CONSTRAINT='relay_immutable_revision';
 END $$;
CREATE TRIGGER config_versions_frozen BEFORE UPDATE OR DELETE ON config_versions FOR EACH ROW EXECUTE FUNCTION deny_frozen_overwrite();
CREATE TRIGGER artifact_versions_frozen BEFORE UPDATE OR DELETE ON artifacts FOR EACH ROW EXECUTE FUNCTION deny_frozen_overwrite();
CREATE TRIGGER workflow_versions_frozen BEFORE UPDATE OR DELETE ON flow_versions FOR EACH ROW EXECUTE FUNCTION deny_frozen_overwrite();
CREATE TRIGGER parameter_versions_frozen BEFORE UPDATE OR DELETE ON parameter_history FOR EACH ROW EXECUTE FUNCTION deny_frozen_overwrite();
CREATE TRIGGER approval_history_frozen BEFORE UPDATE OR DELETE ON change_decisions FOR EACH ROW EXECUTE FUNCTION deny_frozen_overwrite();
CREATE TRIGGER audit_history_frozen BEFORE UPDATE OR DELETE ON audit_events FOR EACH ROW EXECUTE FUNCTION deny_frozen_overwrite();
CREATE TRIGGER inventory_history_frozen BEFORE UPDATE OR DELETE ON inventory_history FOR EACH ROW EXECUTE FUNCTION deny_frozen_overwrite();
`

func applySchema(ctx context.Context, tx *sql.Tx) error {
	if _, e := tx.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS relay_schema_versions(version integer PRIMARY KEY,name text NOT NULL,checksum text NOT NULL,applied_at timestamptz NOT NULL DEFAULT now())"); e != nil {
		return e
	}
	migrations := schemaMigrations()
	var newest int
	if e := tx.QueryRowContext(ctx, "SELECT COALESCE(max(version),0) FROM relay_schema_versions").Scan(&newest); e != nil {
		return e
	}
	if newest > migrations[len(migrations)-1].version {
		return fmt.Errorf("数据库版本 %d 高于程序支持的版本", newest)
	}
	for _, m := range migrations {
		sum := tokenDigest(m.ddl)
		var previous string
		e := tx.QueryRowContext(ctx, "SELECT checksum FROM relay_schema_versions WHERE version=$1", m.version).Scan(&previous)
		if e == nil {
			if previous != sum {
				return fmt.Errorf("数据库迁移 %d 的校验值与已应用记录不符", m.version)
			}
			continue
		}
		if !errors.Is(e, sql.ErrNoRows) {
			return e
		}
		if _, e = tx.ExecContext(ctx, m.ddl); e != nil {
			return fmt.Errorf("迁移 %d %s: %w", m.version, m.name, e)
		}
		if _, e = tx.ExecContext(ctx, "INSERT INTO relay_schema_versions(version,name,checksum) VALUES($1,$2,$3)", m.version, m.name, sum); e != nil {
			return e
		}
	}
	return nil
}

func schemaMigrations() []schemaMigration {
	return []schemaMigration{
		{1, "项目与身份", baseSchema, false},
		{2, "资源目录与软件库", catalogSchema, false},
		{3, "发布任务与回执", releaseSchema, false},
		{4, "应用环境与参数", environmentSchema, false},
		{5, "生产变更", changeSchema, false},
		{6, "资产拓扑与分配", inventorySchema, false},
		{7, "工作流", flowSchema, false},
		{8, "接口观测与告警", telemetrySchema, false},
		{9, "企业身份", ssoSchema, false},
		{10, "跨项目外键与快照不可变", integritySchema, false},
		{11, "计划调度", scheduleSchema, false},
		{12, "应用发布授权", appAccessSchema, false},
		{13, "接口规则与调用记录", gatewaySchema, false},
		{14, "LiveOps 配置与环境的历史协议", legacyconfig.Schema, true},
		{15, "LiveOps 运行时规则与调用记录", legacyruntime.Schema, true},
		{16, "LiveOps 交付工程与进度", legacydelivery.Schema, true},
		{17, "LiveOps CMDB 建模", legacycmdb.Schema, true},
		{18, "LiveOps 配置中心与元数据", legacyconfigcenter.Schema, true},
		{19, "LiveOps 主数据异步投递", legacyconfigcenter.PushSchema, true},
		{20, "LiveOps 交付服务目录", legacydelivery.CatalogSchema, true},
		{21, "LiveOps 软件版本及文件引用", legacysoftware.Schema, true},
		{22, "LiveOps 交付日志层级", legacydelivery.LogSchema, true},
		{23, "LiveOps 软件发布操作记录", legacysoftware.RecordSchema, true},
		{24, "LiveOps 运行时规则及路由登记", legacyruntime.ManageSchema, true},
		{25, "LiveOps 主数据投递目的地", legacyconfigcenter.DestinationSchema, true},
		{26, "LiveOps IAM 登录与应用标识", legacyPortalIdentitySchema, false},
		{27, "LiveOps 门户角色与栏目", legacysystem.MenuSchema + "\nALTER TABLE sessions ADD COLUMN portal_role text;", false},
		{28, "LiveOps 交付准备与服务执行记录", legacydelivery.PreparationSchema, true},
		{29, "LiveOps 门户作业与统计数据", legacysystem.DashboardSchema, true},
		{30, "LiveOps 节点与主节点目录", legacyagent.Schema, true},
		{31, "交付服务规格索引", legacydelivery.SpecificationSchema, true},
		{32, "本地账号生命周期与审计", nativeAccountsSchema, false},
		{33, "LiveOps 专属账号启用", liveOpsIdentitySchema, false},
		{34, "系统环境与环境授权", systemEnvironmentSchema, false},
		{35, "业务环境存储登记", environmentStorageSchema, false},
		{36, "系统设置与部署导航", systemNavigationSchema, false},
		{37, "移除独立部署工作空间入口", retireWorkspaceMenuSchema, false},
		{38, "应用模板索引", legacyappmodel.Schema, true},
		{39, "系统业务字典", legacysystem.DictionarySchema, true},
		{40, "系统操作日志", legacysystem.OperationLogSchema, false},
		{41, "节点路由、主机分组及业务目录", legacyagent.DirectorySchema, true},
		{42, "制品路径规则及分组", legacydelivery.RulesSchema, true},
		{43, "制品仓库与分类", legacydelivery.RepositorySchema, true},
		{44, "基础作业步骤、主机及执行日志", legacysystem.BasicLogSchema, true},
		{45, "产品与应用层级", legacysoftware.ArchitectureSchema, true},
		{46, "配置元数据来源与字段", legacyconfig.MetadataSchema, true},
		{47, "应用配置版本与读取凭证", legacysystem.ConfigSchema, true},
		{48, "本地账号旧协议目录编号", accountDirectorySchema, false},
		{49, "证书参数及有效期", legacydelivery.CertificateSchema, true},
		{50, "配置模型及历史版本", legacyconfig.ModelCatalogSchema, true},
		{51, "运行时路由限流窗口", legacyruntime.DispatchSchema, true},
		{52, "环境文件收发与分片回执", legacytransfer.Schema, true},
		{53, "环境业务权限集、接口规则与成员绑定", accessPoliciesSchema, false},
		{54, "工程版本和制品明细", legacydelivery.PackageSchema, true},
		{55, "制品检查与传送回执队列", legacydelivery.PackageWorkSchema, true},
		{56, "交付工程服务参数文件导入", legacydelivery.ParameterImportSchema, true},
		{57, "环境执行主节点连接登记", legacysystem.MasterConfigSchema, true},
		{58, "Go 平台发行与就绪记录", installationSchema, false},
		{59, "配置模型部署及执行历史", legacyconfig.ModelDeploySchema, true},
		{60, "工程服务执行队列和人工暂停点", engineeringRunSchema, true},
		{61, "登记节点的托管服务动作与回执", nodeLifecycleSchema, false},
		{62, "软件制品上传分片与完成回执", legacydelivery.ManualUploadSchema, true},
		{63, "环境高风险操作审批及一次性凭据", operationRiskSchema, false},
		{64, "平台发行候选、升级审批及安装回执", platformUpgradeSchema, false},
		{65, "基础运维的文件快照及逐节点作业回执", basicNodeOperationsSchema, true},
		{66, "制品解包和镜像任务状态", legacydelivery.KittingWorkSchema, true},
		{67, "工程第八阶段模板导入与校验队列", engineeringTemplateQueueSchema, true},
		{68, "登记节点间的连通性测试和回执", NodePeerProbeSchema, false},
		{69, "节点程序候选、安装请求和启动回执", NodeAgentInstallSchema, false},
		{70, "原操作日志和工程参数归档清理水位", legacyMaintenanceSchema, false},
		{71, "主节点和路由节点角色候选、拓扑关联与回执", NodeRoleProvisionSchema, false},
		{72, "环境镜像仓库及加密凭据", environmentRegistrySchema, false},
		{73, "运行时原路由调用与限流日志", legacyruntime.RequestInfoSchema, true},
		{74, "工程模板校验受理时保存环境参数", engineeringValidationSnapshotSchema, true},
		{75, "工程模板队列有序领取索引", engineeringTemplateQueueIndexesSchema, true},
		{76, "应用部署运行作业输入", legacyappmodel.RuntimeWorkSchema, true},
		{77, "环境内的部署全局参数目标", `ALTER TABLE projects ADD COLUMN IF NOT EXISTS local_deployment_parameters boolean NOT NULL DEFAULT false`, false},
		{78, "部署模板声明的环境参数索引", `CREATE INDEX IF NOT EXISTS liveops_deployment_default_parameter ON legacy_deploy_parameter_version
 (appid,(translate(key_name,'.-','__') COLLATE "C"),(key_name COLLATE "C"),last_updated_time DESC NULLS LAST,id)
 WHERE parameter_type='global' AND version_tag='last' AND key_value IS NOT NULL`, true},
		{79, "节点与路由心跳目录的活跃刷新", `CREATE INDEX IF NOT EXISTS liveops_heartbeat_refresh_active ON ap_operate_log_t(app_id,created_date)
 WHERE operate_type='refresh' AND operate_log='heartbeat-discovery' AND operate_result='dispatched'`, true},
		{80, "节点新增后 CMDB 上报回执", legacyagent.CMDBReportSchema, true},
		{81, "工程第六阶段服务参数导入租约", legacydelivery.ParameterImportWorkSchema, true},
		{82, "原业务栏目入口修复", legacysystem.NodeNavigationSchema + "\n" + legacysystem.ServiceModelNavigationSchema, false},
		{83, "模板资源栈部署回执", legacyappmodel.CSBStackReceiptSchema, true},
		{84, "分步负载均衡资源编号归属", legacyappmodel.ELBCreateReceiptSchema, false},
		{85, "已有主机的软件安装格式", `ALTER TABLE relay_releases ADD COLUMN package_format text NOT NULL DEFAULT '' CHECK (package_format IN ('','executable','elasticsearch-tar'))`, false},
		{86, "已有主机首次接入凭据与回执", nodeEnrollmentSchema, false},
		{87, "已安装主机软件的服务生命周期和回执", installedServicesSchema, false},
		{nodeRoleLifecycleSchemaVersion, "已安装节点角色启停、拓扑和目录回执", nodeRoleLifecycleSchema + "\n" + legacyagent.RoleRuntimeSchema, false},
		{89, "受管 Agent 的节点目录归属", legacyagent.AgentTopologySchema, false},
		{agentMaintenanceSchemaVersion, "受管 Agent 目录维护与操作回执", agentMaintenanceSchema, false},
		{91, "已登记 Salt 主控和 Minion 的授权范围", legacysystem.SaltMinionBindingSchema, true},
		{92, "环境 Salt 文件分发及逐主机作业回执", saltFileSchema, true},
		{93, "环境 Salt 文件分发的目录创建和版本备份回执", saltFileCreateParentsSchema, true},
		{foundationSaltJobSchemaVersion, "基础文件分发的已登记 Salt 目标与原作业关联", foundationSaltJobSchema, true},
		{roleRuntimeMaintenanceSchemaVersion, "旧站点节点角色安装、升级与卸载回执", legacyagent.RoleRuntimeMaintenanceSchema, true},
		{foundationSaltOpsSchemaVersion, "基础运维 Salt 脚本执行、反向收集与原 Salt 作业回执", foundationSaltOpsSchema, true},
		{97, "私有镜像仓库自签证书与局域网 HTTP 开关", environmentRegistryPrivateTLSSchema, false},
		{98, "1.9.13.535 部署规格历史、SQL 版本表与三方齐套配置表", v535BusinessTablesSchema, true},
		{99, "对象存储单仓库协议/区域与通知表 1.9.13.535 字段对齐", v99ProtocolAndNotifySchema, true},
	}
}

const v99ProtocolAndNotifySchema = `
ALTER TABLE ops_obsconfig_t ADD COLUMN IF NOT EXISTS signature_version text NOT NULL DEFAULT '';
ALTER TABLE ops_obsconfig_t ADD COLUMN IF NOT EXISTS region text NOT NULL DEFAULT '';
ALTER TABLE foundation_notify_message ADD COLUMN IF NOT EXISTS notify_title varchar(256) NOT NULL DEFAULT '';
ALTER TABLE foundation_notify_message ADD COLUMN IF NOT EXISTS notify_content varchar(2048) NOT NULL DEFAULT '';
ALTER TABLE foundation_notify_message ADD COLUMN IF NOT EXISTS notify_type varchar(16) NOT NULL DEFAULT '0';
ALTER TABLE foundation_notify_message ADD COLUMN IF NOT EXISTS notify_date timestamp;
ALTER TABLE foundation_notify_message ADD COLUMN IF NOT EXISTS notify_display_day int NOT NULL DEFAULT 0;
ALTER TABLE foundation_notify_message ADD COLUMN IF NOT EXISTS created_date timestamp;
ALTER TABLE foundation_notify_message ADD COLUMN IF NOT EXISTS last_updated_by varchar(32) NOT NULL DEFAULT '';
ALTER TABLE foundation_notify_message ADD COLUMN IF NOT EXISTS last_updated_date timestamp;
`

const v535BusinessTablesSchema = `
ALTER TABLE legacy_deploy_service_specification ADD COLUMN IF NOT EXISTS enable_tag text NOT NULL DEFAULT '1';
ALTER TABLE legacy_deploy_service_specification ADD COLUMN IF NOT EXISTS specification_type text NOT NULL DEFAULT '默认规格';
ALTER TABLE legacy_deploy_service_list ADD COLUMN IF NOT EXISTS cert_replace_template_id text NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS deploy_specification_history (
 id text PRIMARY KEY,
 source_id text NOT NULL DEFAULT '',
 project_id text NOT NULL DEFAULT '',
 history_id text NOT NULL DEFAULT '',
 history_type text NOT NULL DEFAULT '',
 service_name text NOT NULL DEFAULT '',
 app_id text NOT NULL DEFAULT '',
 template_match text NOT NULL DEFAULT '',
 parameter_name text NOT NULL DEFAULT '',
 cpu_apply text NOT NULL DEFAULT '',
 cpu_limit text NOT NULL DEFAULT '',
 memory_apply text NOT NULL DEFAULT '',
 memory_limit text NOT NULL DEFAULT '',
 node_apply bigint NOT NULL DEFAULT 0,
 enable_tag text NOT NULL DEFAULT '1',
 specification_type text NOT NULL DEFAULT '',
 created_by text NOT NULL DEFAULT '',
 created_time timestamp NOT NULL DEFAULT now(),
 last_updated_by text NOT NULL DEFAULT '',
 last_updated_time timestamp NOT NULL DEFAULT now(),
 description text NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS deploy_specification_history_match_idx ON deploy_specification_history(template_match, created_time DESC, id);
CREATE INDEX IF NOT EXISTS deploy_specification_history_project_idx ON deploy_specification_history(project_id, template_match);

CREATE TABLE IF NOT EXISTS liveops_sql_versions (
 sql_version text PRIMARY KEY,
 file_name text NOT NULL DEFAULT '',
 shasum text NOT NULL DEFAULT '',
 execute_type text NOT NULL DEFAULT '',
 execute_date text NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS project_service_config (
 id text PRIMARY KEY,
 code text NOT NULL DEFAULT '',
 name text NOT NULL DEFAULT '',
 description text NOT NULL DEFAULT '',
 created_by text NOT NULL DEFAULT '',
 created_time timestamp NOT NULL DEFAULT now(),
 last_updated_by text NOT NULL DEFAULT '',
 last_updated_time timestamp NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS project_service_config_history (
 id text PRIMARY KEY,
 cid text NOT NULL DEFAULT '',
 tag text NOT NULL DEFAULT '',
 version text NOT NULL DEFAULT '',
 config text NOT NULL DEFAULT '',
 created_by text NOT NULL DEFAULT '',
 created_time timestamp NOT NULL DEFAULT now(),
 last_updated_by text NOT NULL DEFAULT '',
 last_updated_time timestamp NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS project_service_parameter (
 id text PRIMARY KEY,
 cid text NOT NULL DEFAULT '',
 name text NOT NULL DEFAULT '',
 value text NOT NULL DEFAULT '',
 description text NOT NULL DEFAULT '',
 created_by text NOT NULL DEFAULT '',
 created_time timestamp NOT NULL DEFAULT now(),
 last_updated_by text NOT NULL DEFAULT '',
 last_updated_time timestamp NOT NULL DEFAULT now(),
 appid text NOT NULL DEFAULT '',
 mapping text NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS project_third_party (
 id text PRIMARY KEY,
 name text NOT NULL DEFAULT '',
 version text NOT NULL DEFAULT '',
 appid text NOT NULL DEFAULT '',
 path text NOT NULL DEFAULT '',
 description text NOT NULL DEFAULT '',
 created_by text NOT NULL DEFAULT '',
 last_updated_by text NOT NULL DEFAULT '',
 created_time timestamp NOT NULL DEFAULT now(),
 last_updated_time timestamp NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS project_third_party_dltask (
 id text PRIMARY KEY,
 name text NOT NULL DEFAULT '',
 size text NOT NULL DEFAULT '',
 status text NOT NULL DEFAULT '',
 obs_path text NOT NULL DEFAULT '',
 download_link text NOT NULL DEFAULT '',
 created_by text NOT NULL DEFAULT '',
 last_updated_by text NOT NULL DEFAULT '',
 created_time timestamp NOT NULL DEFAULT now(),
 last_updated_time timestamp NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS foundation_notify_message (
 id text PRIMARY KEY,
 title text NOT NULL DEFAULT '',
 content text NOT NULL DEFAULT '',
 level text NOT NULL DEFAULT '',
 status text NOT NULL DEFAULT '',
 created_by text NOT NULL DEFAULT '',
 created_time timestamp NOT NULL DEFAULT now()
);
`

const roleRuntimeMaintenanceSchemaVersion = 95

// Add native settings pages without overwriting administrator-defined menu entries.
const systemNavigationSchema = `
INSERT INTO liveops_menu_item(name,url,url_type,parent_id,permission,enabled,show_order,created_by)
 SELECT 'IaC 部署','workspace/','home',NULL,'common.default.search',1,16,'installation'
 WHERE NOT EXISTS (SELECT 1 FROM liveops_menu_item WHERE parent_id IS NULL AND url='workspace/');
INSERT INTO liveops_menu_item(name,url,url_type,parent_id,permission,enabled,show_order,created_by)
 SELECT '环境设置','/systemcfg/environments','block',3,'common.admin.operate',1,0,'installation'
 WHERE EXISTS(SELECT 1 FROM liveops_menu_item WHERE menu_item_id=3)
 AND NOT EXISTS (SELECT 1 FROM liveops_menu_item WHERE parent_id=3 AND url='/systemcfg/environments');
`

// Keep custom children under the nearest surviving parent. A removed parent's
// restrictions still apply to those children.
const retireWorkspaceMenuSchema = `
WITH RECURSIVE retired AS (
 SELECT menu_item_id,parent_id,enabled,permission FROM liveops_menu_item
 WHERE rtrim(split_part(split_part(btrim(url),'?',1),'#',1),'/') IN
    ('workspace','./workspace','/liveops/workspace','workspace/index.html','./workspace/index.html','/liveops/workspace/index.html')
), inherited(id, surviving_parent, enabled, members_visible) AS (
 SELECT r.menu_item_id, r.parent_id, r.enabled=1, r.permission='common.default.search'
 FROM retired r WHERE NOT EXISTS (SELECT 1 FROM retired p WHERE p.menu_item_id=r.parent_id)
 UNION ALL
 SELECT r.menu_item_id, p.surviving_parent, p.enabled AND r.enabled=1, p.members_visible AND r.permission='common.default.search'
 FROM retired r JOIN inherited p ON p.id=r.parent_id
), kept_children AS (
 UPDATE liveops_menu_item child SET parent_id=p.surviving_parent,
   enabled=CASE WHEN p.enabled THEN child.enabled ELSE 0 END,
   permission=CASE WHEN p.members_visible IS NOT TRUE AND child.permission='common.default.search' THEN 'common.admin.operate' ELSE child.permission END
 FROM retired r LEFT JOIN inherited p ON p.id=r.menu_item_id
 WHERE child.parent_id=r.menu_item_id AND child.menu_item_id NOT IN (SELECT menu_item_id FROM retired)
)
DELETE FROM liveops_menu_item WHERE menu_item_id IN (SELECT menu_item_id FROM retired);
`
