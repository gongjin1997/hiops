package app

import (
	"context"
	"database/sql"
	"hiops/internal/approval"
	auditpkg "hiops/internal/audit"
	"hiops/internal/cmdb"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/collect"
	"hiops/internal/cmdb/host"
	"hiops/internal/cmdb/region"
	"hiops/internal/configcenter"
	"sync"

	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/engineering"
	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/parameter"
	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/specification"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/wire"
	"hiops/internal/delivery/workflow"

	"hiops/internal/deploy/apicall"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/hostaction"
	"hiops/internal/deploy/runconfig"
	"hiops/internal/deploy/stack"
	"hiops/internal/environment"
	"hiops/internal/environment/dbconn"
	"hiops/internal/environment/filestore"
	"hiops/internal/execution"
	"hiops/internal/flow"
	"hiops/internal/gateway"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/menu"
	"hiops/internal/iam/token"
	"hiops/internal/node"
	"hiops/internal/node/enroll"
	"hiops/internal/node/peerprobe"
	"hiops/internal/node/saltschema"
	"hiops/internal/notification"
	"hiops/internal/observe"
	"hiops/internal/ops"
	opscollect "hiops/internal/ops/collect"
	"hiops/internal/ops/jobsapi"
	"hiops/internal/release"
	"hiops/internal/retention"
	"hiops/internal/scheduler"
	"hiops/internal/software"
	"hiops/internal/store"
	"hiops/internal/upgrade"
)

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

// latestSchemaVersion is the newest migration this build knows.
var latestSchemaVersion = sync.OnceValue(func() int {
	migrations := SchemaMigrations()
	if len(migrations) == 0 {
		return 0
	}
	return migrations[len(migrations)-1].Version
})

func ApplySchema(ctx context.Context, tx *sql.Tx) error {
	return store.ApplyMigrations(ctx, tx, SchemaMigrations())
}

func SchemaMigrations() []store.Migration {
	return []store.Migration{
		{Version: 1, Name: "项目与身份", DDL: store.BaseSchema, PerEnvironment: false},
		{Version: 2, Name: "资源目录与软件库", DDL: release.CatalogSchema, PerEnvironment: false},
		{Version: 3, Name: "发布任务与回执", DDL: release.ReleaseSchema, PerEnvironment: false},
		{Version: 4, Name: "应用环境与参数", DDL: environment.EnvironmentSchema, PerEnvironment: false},
		{Version: 5, Name: "生产变更", DDL: release.ChangeSchema, PerEnvironment: false},
		{Version: 6, Name: "资产拓扑与分配", DDL: cmdb.InventorySchema, PerEnvironment: false},
		{Version: 7, Name: "工作流", DDL: flow.FlowSchema, PerEnvironment: false},
		{Version: 8, Name: "接口观测与告警", DDL: observe.TelemetrySchema, PerEnvironment: false},
		{Version: 9, Name: "企业身份", DDL: iam.SSOSchema, PerEnvironment: false},
		{Version: 10, Name: "跨项目外键与快照不可变", DDL: integritySchema, PerEnvironment: false},
		{Version: 11, Name: "计划调度", DDL: flow.ScheduleSchema, PerEnvironment: false},
		{Version: 12, Name: "应用发布授权", DDL: iam.AppAccessSchema, PerEnvironment: false},
		{Version: 13, Name: "接口规则与调用记录", DDL: gateway.NativeSchema, PerEnvironment: false},
		{Version: 15, Name: "运行时规则与调用记录", DDL: gateway.Schema, PerEnvironment: true},
		{Version: 16, Name: "交付工程与进度", DDL: wire.ProjectSchema, PerEnvironment: true},
		{Version: 17, Name: "CMDB 建模", DDL: catalog.Schema, PerEnvironment: true},
		{Version: 18, Name: "配置中心与元数据", DDL: configcenter.Schema, PerEnvironment: true},
		{Version: 19, Name: "主数据异步投递", DDL: configcenter.PushSchema, PerEnvironment: true},
		{Version: 20, Name: "交付服务目录", DDL: preparation.CatalogSchema, PerEnvironment: true},
		{Version: 21, Name: "软件版本及文件引用", DDL: software.Schema, PerEnvironment: true},
		{Version: 22, Name: "交付日志层级", DDL: wire.LogSchema, PerEnvironment: true},
		{Version: 23, Name: "软件发布操作记录", DDL: software.RecordSchema, PerEnvironment: true},
		{Version: 24, Name: "运行时规则及路由登记", DDL: gateway.ManageSchema, PerEnvironment: true},
		{Version: 25, Name: "主数据投递目的地", DDL: configcenter.DestinationSchema, PerEnvironment: true},
		{Version: 26, Name: "IAM 登录与应用标识", DDL: iam.LegacyPortalIdentitySchema, PerEnvironment: false},
		{Version: 27, Name: "门户角色与栏目", DDL: menu.MenuSchema + "\nALTER TABLE sessions ADD COLUMN portal_role text;", PerEnvironment: false},
		{Version: 28, Name: "交付准备与服务执行记录", DDL: preparation.PreparationSchema, PerEnvironment: true},
		{Version: 29, Name: "门户作业与统计数据", DDL: ops.DashboardSchema, PerEnvironment: true},
		{Version: 31, Name: "交付服务规格索引", DDL: specification.SpecificationSchema, PerEnvironment: true},
		{Version: 32, Name: "本地账号生命周期与审计", DDL: iam.NativeAccountsSchema, PerEnvironment: false},
		{Version: 33, Name: "专属账号启用", DDL: iam.IdentityDirectorySchema, PerEnvironment: false},
		{Version: 34, Name: "系统环境与环境授权", DDL: environment.SystemEnvironmentSchema, PerEnvironment: false},
		{Version: 35, Name: "业务环境存储登记", DDL: environmentStorageSchema, PerEnvironment: false},
		{Version: 38, Name: "应用模板索引", DDL: contract.Schema, PerEnvironment: true},
		{Version: 39, Name: "系统业务字典", DDL: configcenter.DictionarySchema, PerEnvironment: true},
		{Version: 40, Name: "系统操作日志", DDL: auditpkg.OperationLogSchema, PerEnvironment: false},
		{Version: 42, Name: "制品路径规则及分组", DDL: artifact.RulesSchema, PerEnvironment: true},
		{Version: 43, Name: "制品仓库与分类", DDL: artifact.RepositorySchema, PerEnvironment: true},
		{Version: 44, Name: "基础作业步骤、主机及执行日志", DDL: ops.BasicLogSchema, PerEnvironment: true},
		{Version: 45, Name: "产品与应用层级", DDL: software.ArchitectureSchema, PerEnvironment: true},
		{Version: 47, Name: "应用配置版本与读取凭证", DDL: configcenter.ConfigSchema, PerEnvironment: true},
		{Version: 48, Name: "本地账号旧协议目录编号", DDL: iam.AccountDirectorySchema, PerEnvironment: false},
		{Version: 49, Name: "证书参数及有效期", DDL: parameter.CertificateSchema, PerEnvironment: true},
		{Version: 51, Name: "运行时路由限流窗口", DDL: gateway.DispatchSchema, PerEnvironment: true},
		{Version: 52, Name: "环境文件收发与分片回执", DDL: software.TransferSchema, PerEnvironment: true},
		{Version: 53, Name: "环境业务权限集、接口规则与成员绑定", DDL: iam.AccessPoliciesSchema(), PerEnvironment: false},
		{Version: 54, Name: "工程版本和制品明细", DDL: artifact.PackageSchema, PerEnvironment: true},
		{Version: 55, Name: "制品检查与传送回执队列", DDL: artifact.PackageWorkSchema, PerEnvironment: true},
		{Version: 56, Name: "交付工程服务参数文件导入", DDL: parameter.ParameterImportSchema, PerEnvironment: true},
		{Version: 57, Name: "环境执行主节点连接登记", DDL: saltschema.MasterConfig, PerEnvironment: true},
		{Version: 58, Name: "Go 平台发行与就绪记录", DDL: upgrade.InstallationSchema, PerEnvironment: false},
		{Version: 60, Name: "工程服务执行队列和人工暂停点", DDL: engineering.RunSchema(), PerEnvironment: true},
		{Version: 61, Name: "登记节点的托管服务动作与回执", DDL: node.NodeLifecycleSchema, PerEnvironment: false},
		{Version: 62, Name: "软件制品上传分片与完成回执", DDL: artifact.ManualUploadSchema, PerEnvironment: true},
		{Version: 63, Name: "环境高风险操作审批及一次性凭据", DDL: approval.Schema, PerEnvironment: false},
		{Version: 64, Name: "平台发行候选、升级审批及安装回执", DDL: upgrade.PlatformUpgradeSchema, PerEnvironment: false},
		{Version: 65, Name: "基础运维的文件快照及逐节点作业回执", DDL: ops.BasicNodeOperationsSchema(), PerEnvironment: true},
		{Version: 66, Name: "制品解包和镜像任务状态", DDL: artifact.KittingWorkSchema, PerEnvironment: true},
		{Version: 67, Name: "工程第八阶段模板导入与校验队列", DDL: engineering.EngineeringTemplateQueueSchema, PerEnvironment: true},
		{Version: 68, Name: "登记节点间的连通性测试和回执", DDL: peerprobe.NodePeerProbeSchema, PerEnvironment: false},
		{Version: 69, Name: "节点程序候选、安装请求和启动回执", DDL: enroll.NodeAgentInstallSchema, PerEnvironment: false},
		{Version: 70, Name: "原操作日志和工程参数归档清理水位", DDL: environment.LegacyMaintenanceSchema, PerEnvironment: false},
		{Version: 72, Name: "环境镜像仓库及加密凭据", DDL: environment.EnvironmentRegistrySchema, PerEnvironment: false},
		{Version: 73, Name: "运行时原路由调用与限流日志", DDL: gateway.RequestInfoSchema, PerEnvironment: true},
		{Version: 74, Name: "工程模板校验受理时保存环境参数", DDL: engineering.ValidationSnapshotSchema, PerEnvironment: true},
		{Version: 75, Name: "工程模板队列有序领取索引", DDL: engineering.TemplateQueueIndexesSchema(), PerEnvironment: true},
		{Version: 76, Name: "应用部署运行作业输入", DDL: runconfig.RuntimeWorkSchema, PerEnvironment: true},
		{Version: 77, Name: "环境内的部署全局参数目标", DDL: `ALTER TABLE projects ADD COLUMN IF NOT EXISTS local_deployment_parameters boolean NOT NULL DEFAULT false`, PerEnvironment: false},
		{Version: 78, Name: "部署模板声明的环境参数索引", DDL: `CREATE INDEX IF NOT EXISTS ` + store.BootstrapTablePrefix + `deployment_default_parameter ON legacy_deploy_parameter_version
 (appid,(translate(key_name,'.-','__') COLLATE "C"),(key_name COLLATE "C"),last_updated_time DESC NULLS LAST,id)
 WHERE parameter_type='global' AND version_tag='last' AND key_value IS NOT NULL`, PerEnvironment: true},
		{Version: 81, Name: "工程第六阶段服务参数导入租约", DDL: parameter.ParameterImportWorkSchema, PerEnvironment: true},
		{Version: 85, Name: "已有主机的软件安装格式", DDL: `ALTER TABLE relay_releases ADD COLUMN package_format text NOT NULL DEFAULT '' CHECK (package_format IN ('','executable','elasticsearch-tar'))`, PerEnvironment: false},
		{Version: 86, Name: "已有主机首次接入凭据与回执", DDL: enroll.NodeEnrollmentSchema, PerEnvironment: false},
		{Version: 87, Name: "已安装主机软件的服务生命周期和回执", DDL: node.InstalledServicesSchema, PerEnvironment: false},
		{Version: 91, Name: "已登记 Salt 主控和 Minion 的授权范围", DDL: saltschema.MinionBinding, PerEnvironment: true},
		{Version: 92, Name: "环境 Salt 文件分发及逐主机作业回执", DDL: saltschema.File, PerEnvironment: true},
		{Version: 93, Name: "环境 Salt 文件分发的目录创建和版本备份回执", DDL: saltschema.FileParents, PerEnvironment: true},
		{Version: 94, Name: "基础文件分发的已登记 Salt 目标与原作业关联", DDL: saltschema.BasicJob, PerEnvironment: true},
		{Version: 96, Name: "基础运维 Salt 脚本执行、反向收集与原 Salt 作业回执", DDL: saltschema.BasicOps, PerEnvironment: true},
		{Version: 97, Name: "私有镜像仓库自签证书与局域网 HTTP 开关", DDL: environment.EnvironmentRegistryPrivateTLSSchema, PerEnvironment: false},
		{Version: 98, Name: "1.9.13.535 部署规格历史、SQL 版本表与三方齐套配置表", DDL: v535BusinessTablesSchema, PerEnvironment: true},
		{Version: 99, Name: "对象存储单仓库协议/区域与通知表 1.9.13.535 字段对齐", DDL: v99ProtocolAndNotifySchema, PerEnvironment: true},
		{Version: 100, Name: "自研服务检查定义、运行与结果", DDL: observe.ServiceCheckSchema, PerEnvironment: false},
		{Version: 101, Name: "主机资产区域规则", DDL: region.Schema, PerEnvironment: false},
		{Version: 102, Name: "部署模板堆栈运维命令与状态检查配置", DDL: stack.StackOpsSchema, PerEnvironment: true},
		{Version: 103, Name: "脚本仓库审批流程与节点签名登记同步状态", DDL: ops.ScriptRegistrySchema, PerEnvironment: true},
		{Version: 104, Name: "环境接口调用规则与加密凭据存储", DDL: apicall.APICallRuleSchema, PerEnvironment: true},
		{Version: 105, Name: "统一 IAM 角色、用户组、绑定、收窄策略与菜单配置", DDL: iam.AuthorizationSchema, PerEnvironment: false},
		{Version: 106, Name: "认证增强（密码历史、失败锁定、TOTP 双因素、会话安全与可选 SSO）", DDL: iam.AuthSecuritySchema, PerEnvironment: false},
		{Version: 107, Name: "个人访问令牌与服务账号", DDL: token.TokensSchema, PerEnvironment: false},
		{Version: 108, Name: "统一审批中心策略与通知渠道", DDL: approval.CenterSchema, PerEnvironment: false},
		{Version: 109, Name: "主机资产唯一身份与节点退役关联", DDL: host.HostAggregationControlSchema, PerEnvironment: false},
		{Version: 110, Name: "删除基础数据至资产推送队列", DDL: host.HostAggregationEnvSchema, PerEnvironment: true},
		{Version: 111, Name: "统一平台操作日志与环境审计表", DDL: auditpkg.UnifiedAuditSchema, PerEnvironment: false},
		{Version: 112, Name: "统一平台与交付数据字典表", DDL: configcenter.UnifiedDictionarySchema, PerEnvironment: true},
		{Version: 113, Name: "配置中心参数历史与统一配置文件版本字段", DDL: configcenter.ConfigConvergenceEnvSchema, PerEnvironment: true},
		{Version: 114, Name: "参数组与配置快照收敛及环境设置显式化", DDL: environment.ConfigConvergenceControlSchema, PerEnvironment: false},
		{Version: 115, Name: "统一交付与运维制品规则表", DDL: artifact.UnifiedArtifactRulesSchema, PerEnvironment: true},
		{Version: 116, Name: "统一软件仓库制品表（手工上传、齐套、模板附件与软件版本）", DDL: software.UnifiedArtifactSchema, PerEnvironment: true},
		{Version: 117, Name: "发布制品迁入统一软件制品表并移除冗余制品表", DDL: software.UnifiedArtifactControlSchema, PerEnvironment: false},
		{Version: 118, Name: "接口网关旧控制面表暂存", DDL: gateway.UnifiedGatewayPreControlSchema, PerEnvironment: false},
		{Version: 119, Name: "接口规则、上游、调用记录与限流合一", DDL: gateway.UnifiedGatewayEnvSchema, PerEnvironment: true},
		{Version: 120, Name: "原生接口规则、调用与限流迁入环境表", DDL: gateway.UnifiedGatewayPostControlSchema, PerEnvironment: false},
		{Version: 121, Name: "平台系统设置表", DDL: environment.SystemSettingsSchema, PerEnvironment: false},
		{Version: 122, Name: "节点脚本登记独立签名密钥与历史导入状态", DDL: ops.NodeScriptSigningKeySchema, PerEnvironment: false},
		{Version: 123, Name: "审批 Webhook 签名密钥与异步投递记录表", DDL: approval.WebhookDeliverySchema, PerEnvironment: false},
		{Version: 124, Name: "双因素认证防重放时间步记录", DDL: iam.MFASecurityHardeningSchema, PerEnvironment: false},
		{Version: 125, Name: "统一审计表按月分区与到期保留清理", DDL: auditpkg.PartitionRetentionSchema, PerEnvironment: false},
		{Version: 126, Name: "已批准脚本修改退回草稿触发器与摘要约束", DDL: ops.ScriptApprovalGuardSchema, PerEnvironment: true},
		{Version: 127, Name: "统一审计表签名密钥编号列", DDL: auditpkg.SignKeyIDSchema, PerEnvironment: false},
		{Version: 128, Name: "加密配置文件版本支持密钥轮换重加密", DDL: configcenter.ConfigRevisionKeyRotateSchema, PerEnvironment: true},
		{Version: 129, Name: "统一调度器任务表、服务检查指标与审批投递待核对状态", DDL: scheduler.Schema + "\n" + observe.CheckMetricsSchema + "\n" + approval.WebhookReconcileSchema, PerEnvironment: false},
		{Version: 130, Name: "资产快照去重表、主机查询索引与环境数据保留清理索引", DDL: collect.InventoryRetentionSchema + "\n" + artifact.ManualUploadRetentionSchema + "\n" + retention.EnvRetentionIndexesSchema, PerEnvironment: true},
		{Version: 131, Name: "控制面数据保留清理索引", DDL: retention.ControlRetentionIndexesSchema, PerEnvironment: false},
		{Version: 132, Name: "对象存储签名版本回填与手工分片上传磁盘暂存列", DDL: artifact.RepositorySignatureBackfillSchema + "\n" + artifact.ManualUploadDiskStageSchema, PerEnvironment: true},
		{Version: 133, Name: "平台与环境连接集成配置表", DDL: environment.EnvIntegrationsSchema, PerEnvironment: false},
		{Version: 134, Name: "迁移并删除旧审计表、旧外部身份与无用控制面历史表", DDL: dropLegacyControlAuditAndDeadSchema, PerEnvironment: false},
		{Version: 135, Name: "迁移旧软件发布记录并删除无用环境历史表", DDL: dropLegacyEnvDeadTablesSchema, PerEnvironment: true},
		{Version: 136, Name: "配置中心多类 JSONB 共表拆分为五张独立表", DDL: configcenter.SplitSchema, PerEnvironment: true},
		{Version: 137, Name: "资产管理多类 JSONB 共表拆分为十二张独立表", DDL: catalog.SplitSchema, PerEnvironment: true},
		{Version: 138, Name: "应用部署多类 JSONB 共表拆分为十一张独立表", DDL: contract.SplitSchema, PerEnvironment: true},
		{Version: 139, Name: "环境表、对象存储列、触发器与索引统一改名", DDL: store.EnvTableRenamesDDL, PerEnvironment: true},
		{Version: 140, Name: "控制面表、视图、触发器与索引统一改名并收敛遗留表", DDL: store.ControlTableRenamesDDL, PerEnvironment: false},
		{Version: 141, Name: "环境 schema 统一为 env_ 前缀并迁出安装环境业务表", DDL: store.UnifyEnvSchemasDDL, PerEnvironment: false},
		{Version: 142, Name: "交付工程部署超时可配、待核对状态与逐条错误隔离列", DDL: engineering.ReliabilitySchema, PerEnvironment: true},
		{Version: 143, Name: "授权收口至 iam_bindings 单源、创建升级遗留表并将 iam_memberships 转为只读视图", DDL: iam.SingleSourceAuthzSchema, PerEnvironment: false},
		{Version: 144, Name: "升级遗留扩展与断点表", DDL: upgrade.UpgradeLeftoversSchema, PerEnvironment: false},
		{Version: 145, Name: "接口幂等键存储表", DDL: httpx.IdempotencySchema, PerEnvironment: false},
		{Version: 146, Name: "统一执行内核（执行、步骤、目标、尝试、事件流与服务实例目标锁）", DDL: execution.Schema, PerEnvironment: false},
		{Version: 147, Name: "产品版本库（清单第2版、服务、参数定义、脚本与版本审批、制品）", DDL: version.Schema, PerEnvironment: false},
		{Version: 148, Name: "现场部署规划、证书提醒、部署前预检与现网台账", DDL: site.Schema, PerEnvironment: false},
		{Version: 149, Name: "第 2 轨交付工程工作流、计划项、豁免记录、不可变验收报告与跨现场回传包", DDL: workflow.Schema, PerEnvironment: false},
		{Version: 150, Name: "变更计划摘要审批外壳与发布并发下载安装上限", DDL: release.PlanApprovalSchema, PerEnvironment: false},
		{Version: 151, Name: "运维作业执行账号表（凭据加密只写不读）", DDL: jobsapi.Schema, PerEnvironment: false},
		{Version: 152, Name: "集成配置扩展支持平台直控 Kubernetes 集群（k8s_cluster）", DDL: k8s.Schema, PerEnvironment: false},
		{Version: 153, Name: "产品版本服务部署方式支持显式声明无需部署（none）", DDL: version.DeployModeNoneSchema, PerEnvironment: false},
		{Version: 154, Name: "交付工程参数冻结快照表与历史步骤明文参数清理", DDL: workflow.ParamSnapshotSchema, PerEnvironment: false},
		{Version: 155, Name: "产品版本脚本增加参数键声明列（params）", DDL: version.ScriptParamsSchema, PerEnvironment: false},
		{Version: 156, Name: "环境成员权限简化为三级（manage/operate/read）并迁移历史绑定与审计丢弃记录", DDL: iam.SimplifyMembershipsSchema, PerEnvironment: false},
		{Version: 157, Name: "移除生产发布强制变更单触发器（改为显式环境名称确认）", DDL: release.DropProductionChangeTriggerSchema, PerEnvironment: false},
		{Version: 158, Name: "移除脚本修改重置草稿触发器（保存即登记为可执行并保留摘要约束）", DDL: ops.DropScriptResetApprovalTriggerSchema, PerEnvironment: true},
		{Version: 159, Name: "新增工程参数统一历史表并登记孤儿全局参数至升级遗留（G04/K02）", DDL: parameter.ParamHistoryAndOrphanCheckSchema, PerEnvironment: false},
		{Version: 160, Name: "按决策 D2 删除跨现场交付回传包表", DDL: workflow.DropReturnPackagesSchema, PerEnvironment: false},
		{Version: 161, Name: "环境表增加制品暂存根目录列 stage_root（B02 第 2 步）", DDL: environment.StageRootSchema, PerEnvironment: false},
		{Version: 162, Name: "版本脚本增加动作分类 action 且计划项记录选定脚本 script_name（B03）", DDL: version.ScriptActionSchema, PerEnvironment: false},
		{Version: 163, Name: "现网台账外部操作留痕表 delivery_live_inventory_events（B09）", DDL: site.ExternalEventsSchema, PerEnvironment: false},
		{Version: 164, Name: "产品版本数据库服务增加回退脚本列 sql_rollback_file（B12）", DDL: version.SQLRollbackSchema, PerEnvironment: false},
		{Version: 165, Name: "交付计划项支持重装标记与下线动作并扩展台账下线历史事件（B13）", DDL: workflow.ReinstallAndRemoveSchema, PerEnvironment: false},
		{Version: 166, Name: "产品版本两段原子引入状态与版本库文件表 delivery_version_files（B16）", DDL: version.TwoPhaseAndFilesSchema, PerEnvironment: false},
		{Version: 167, Name: "交付计划项记录版本差异类别列 diff_categories（B14）", DDL: workflow.DiffCategoriesSchema, PerEnvironment: false},
		{Version: 168, Name: "预检记录输入摘要并支持清单数据库连接声明（B15）", DDL: site.PrecheckInputAndConnectionsSchema, PerEnvironment: false},
		{Version: 169, Name: "交付工程支持内核异步验证状态与 verify_run_id（B17）", DDL: workflow.VerifyRunSchema, PerEnvironment: false},
		{Version: 170, Name: "节点基础作业目标表增加取消请求时间戳 cancel_requested_at（B20）", DDL: ops.BasicTargetCancelSchema, PerEnvironment: true},
		{Version: 171, Name: "交付工程下线暂停状态并迁移历史 paused 至 running/stopped（B18）", DDL: workflow.StopExecutionSchema, PerEnvironment: false},
		{Version: 172, Name: "账号改用临时密码：去掉激活码，待激活账号列入升级遗留（P5-20 第 2 项）", DDL: iam.TempPasswordSchema, PerEnvironment: false},
		{Version: 173, Name: "容器服务按环境清单修订、渲染快照与计划绑定摘要（P5-20 第 4 项 / B24）", DDL: k8s.ManifestRevisionsSchema, PerEnvironment: false},
		{Version: 174, Name: "删除交付工程已停用的暂停点服务列（D29）", DDL: workflow.DropPausePointsSchema, PerEnvironment: false},
		{Version: 175, Name: "定时任务支持每周执行", DDL: flow.WeeklyScheduleSchema, PerEnvironment: false},
		{Version: 176, Name: "平台通知渠道、环境绑定与异步投递", DDL: notification.Schema, PerEnvironment: false},
		{Version: 177, Name: "环境数据库连接登记与已保存版本测试", DDL: dbconn.Schema, PerEnvironment: false},
		{Version: 178, Name: "按环境与功能选用对象存储并冻结收集文件位置", DDL: filestore.Schema, PerEnvironment: false},
		{Version: 179, Name: "按环境登记和撤销文件收集目录授权", DDL: opscollect.DirectorySchema, PerEnvironment: false},
		{Version: 180, Name: "通知事件快照与群机器人投递", DDL: notification.SnapshotSchema, PerEnvironment: false},
		{Version: 181, Name: "交付计划逐项保存模板版本快照", DDL: workflow.PlanTemplateVersionSchema, PerEnvironment: false},
		{Version: 182, Name: "发布配置文件的可选应用归属", DDL: release.ReleaseApplicationSchema, PerEnvironment: true},
		{Version: 183, Name: "环境接口规则显式标签", DDL: gateway.RuleTagsSchema, PerEnvironment: true},
		{Version: 184, Name: "文件收集目录不限位置，根目录和一级目录也能登记", DDL: opscollect.DirectoryAnywhereSchema, PerEnvironment: false},
		{Version: 185, Name: "平台通知渠道支持邮件（SMTP）方式", DDL: notification.SMTPSchema, PerEnvironment: false},
		{Version: 186, Name: "定时批量部署暂停时记下原因", DDL: wire.SchedulePauseReasonSchema, PerEnvironment: true},
		{Version: 187, Name: "迁移可无损确定的旧 fileOps 与 userOps 模板步骤为 5.15 具体步骤", DDL: hostaction.LegacyAggregateStepsSchema, PerEnvironment: true},
		{Version: 188, Name: "定时任务可以取消：取消后不再触发、从列表移除，名称可再用", DDL: flow.ScheduleCancelSchema, PerEnvironment: false},
		{Version: 189, Name: "清理没有产品或主机的推断存量台账", DDL: site.InferredCleanupSchema, PerEnvironment: false},
		{Version: 190, Name: "环境可以删除：标记删除时间，数据保留，名称可再用", DDL: environment.SoftDeleteSchema, PerEnvironment: false},
		{Version: 191, Name: "部署前预检可只检查一个交付工程涉及的服务", DDL: site.PrecheckScopeSchema, PerEnvironment: false},
		{Version: 192, Name: "修改后的定时任务记下前身，防重叠也看前身还在跑的运行", DDL: flow.ScheduleLineageSchema, PerEnvironment: false},
		{Version: 193, Name: "接口调用规则删除只打标记：记下删除时间和删除人，清掉凭据，名称可再用", DDL: apicall.APICallRuleSoftDeleteSchema, PerEnvironment: true},
		{Version: 194, Name: "执行账号删除只打标记：记下删除时间和删除人，清掉凭据，名称可再用", DDL: jobsapi.SoftDeleteSchema, PerEnvironment: false},
		{Version: 195, Name: "节点在线趋势按环境和分钟记录在线数与总数", DDL: observe.NodeTrendSchema, PerEnvironment: false},
		{Version: 196, Name: "受管文件分发记录备份选择和逐机备份路径", DDL: saltschema.ManagedFileJob, PerEnvironment: true},
		{Version: 197, Name: "记录节点正常轮询时报告的构建标识和实际协议", DDL: release.AgentReportSchema, PerEnvironment: false},
		{Version: 198, Name: "交付计划项记录不能执行的原因，其余计划项照常生成", DDL: workflow.PlanIssueSchema, PerEnvironment: false},
		{Version: 199, Name: "交付版本可以停用，停用后不出现在新建交付工程里", DDL: version.VersionDisableSchema, PerEnvironment: false},
		{Version: 200, Name: "删掉已下线的 Salt 留下的表和列", DDL: saltschema.Drop, PerEnvironment: true},
		{Version: 201, Name: "去掉 Salt 的权限和升级待办", DDL: saltschema.DropShared, PerEnvironment: false},
		{Version: 202, Name: "删掉控制库里没有程序在用的表和列，旧资产清单的退役状态记到节点上", DDL: store.DropUnusedControl, PerEnvironment: false},
		{Version: 203, Name: "删掉环境库里没有程序在用的表和列", DDL: store.DropUnusedEnvironment, PerEnvironment: true},
		{Version: 204, Name: "现网台账按环境和目标查找服务实例", DDL: site.InventoryTargetIndex, PerEnvironment: false},
		{Version: 205, Name: "交付计划记录数据库回退链的累计超时", DDL: workflow.RollbackTimeoutSchema, PerEnvironment: false},
		{Version: 206, Name: "平台记录区分主动放弃和安装失败", DDL: upgrade.UpgradeCancelStatusSchema, PerEnvironment: false},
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

CREATE TABLE IF NOT EXISTS hiops_sql_versions (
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
 ` + store.BootstrapStorePath + ` text NOT NULL DEFAULT '',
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

// dropLegacyControlAuditAndDeadSchema migrates any remaining rows out of legacy audit and
// external identity tables into the unified tables before dropping all retired control-plane
// tables (P4-12, Migration v134). Fully idempotent on fresh, replay, and upgraded databases.
const dropLegacyControlAuditAndDeadSchema = `
DO $$
DECLARE
 m_ts timestamptz;
BEGIN
 IF to_regclass('audit_events') IS NOT NULL THEN
  FOR m_ts IN SELECT DISTINCT (date_trunc('month', COALESCE(created_at, now()) AT TIME ZONE 'UTC') AT TIME ZONE 'UTC') FROM audit_events LOOP
   PERFORM hiops_ensure_audit_month_partition('audit_env_events', m_ts);
  END LOOP;
  INSERT INTO audit_env_events(project_id, occurred_at, actor_type, actor_id, actor_name, action, resource_type, resource_id, outcome, detail, legacy_ref)
  SELECT e.project_id, COALESCE(e.created_at, now()), 'user', COALESCE(e.actor,''), COALESCE(u.username, COALESCE(e.actor,'')), e.action,
   split_part(e.action, '.', 1), COALESCE(e.target,''), 'success', '{}'::jsonb, 'audit_event:' || e.id::text
  FROM audit_events e LEFT JOIN users u ON u.id=e.actor
  WHERE NOT EXISTS (
   SELECT 1 FROM audit_env_events a WHERE a.project_id=e.project_id AND a.legacy_ref='audit_event:' || e.id::text
  )
  ON CONFLICT (project_id, legacy_ref, occurred_at) WHERE legacy_ref <> '' DO NOTHING;
  DROP TABLE audit_events CASCADE;
 END IF;

 IF to_regclass('sys_operationlog_t') IS NOT NULL THEN
  FOR m_ts IN SELECT DISTINCT (date_trunc('month', COALESCE(created_date, now()) AT TIME ZONE 'UTC') AT TIME ZONE 'UTC') FROM sys_operationlog_t LOOP
   PERFORM hiops_ensure_audit_month_partition('audit_platform_logs', m_ts);
  END LOOP;
  INSERT INTO audit_platform_logs(occurred_at, actor_type, actor_id, actor_name, action, resource_type, resource_id, outcome, source_ip, detail, legacy_ref)
  SELECT COALESCE(created_date, now()), 'user', COALESCE(NULLIF(created_by,''), COALESCE(username,'')), COALESCE(NULLIF(username,''), COALESCE(created_by,'')),
   'oplog.' || COALESCE(NULLIF(operation,''), 'op'), 'oplog', COALESCE(method,''), 'success', COALESCE(ip,''),
   jsonb_build_object('method', COALESCE(method,''), 'params', COALESCE(params,''), 'createdBy', COALESCE(created_by,'')),
   'sys_oplog:' || id::text
  FROM sys_operationlog_t o
  WHERE NOT EXISTS (
   SELECT 1 FROM audit_platform_logs a WHERE a.legacy_ref='sys_oplog:' || o.id::text
  )
  ON CONFLICT (legacy_ref, occurred_at) WHERE legacy_ref <> '' DO NOTHING;
  DROP TABLE sys_operationlog_t CASCADE;
 END IF;

 IF to_regclass('account_events') IS NOT NULL THEN
  FOR m_ts IN SELECT DISTINCT (date_trunc('month', COALESCE(at, now()) AT TIME ZONE 'UTC') AT TIME ZONE 'UTC') FROM account_events LOOP
   PERFORM hiops_ensure_audit_month_partition('audit_platform_logs', m_ts);
  END LOOP;
  INSERT INTO audit_platform_logs(occurred_at, actor_type, actor_id, actor_name, action, resource_type, resource_id, outcome, detail, legacy_ref)
  SELECT COALESCE(e.at, now()), 'user', COALESCE(e.actor,''), COALESCE(u.username, COALESCE(e.actor,'')), e.action,
   'user', COALESCE(e.subject,''), 'success', '{}'::jsonb, 'account_event:' || e.id::text
  FROM account_events e LEFT JOIN users u ON u.id=e.actor
  WHERE NOT EXISTS (
   SELECT 1 FROM audit_platform_logs a WHERE a.legacy_ref='account_event:' || e.id::text
  )
  ON CONFLICT (legacy_ref, occurred_at) WHERE legacy_ref <> '' DO NOTHING;
  DROP TABLE account_events CASCADE;
 END IF;

 IF to_regclass('inventory_history') IS NOT NULL THEN
  FOR m_ts IN SELECT DISTINCT (date_trunc('month', COALESCE(at, now()) AT TIME ZONE 'UTC') AT TIME ZONE 'UTC') FROM inventory_history LOOP
   PERFORM hiops_ensure_audit_month_partition('audit_env_events', m_ts);
  END LOOP;
  INSERT INTO audit_env_events(project_id, occurred_at, actor_type, actor_id, actor_name, action, resource_type, resource_id, outcome, detail, legacy_ref)
  SELECT h.project_id, COALESCE(h.at, now()), 'user', COALESCE(h.actor,''), COALESCE(u.username, COALESCE(h.actor,'')), h.action,
   'cmdb', COALESCE(h.object_id,''), 'success', jsonb_build_object('reason', h.reason, 'revision', h.revision, 'seq', h.seq),
   'inventory_history:' || h.seq::text
  FROM inventory_history h LEFT JOIN users u ON u.id=h.actor
  WHERE NOT EXISTS (
   SELECT 1 FROM audit_env_events a WHERE a.project_id=h.project_id AND a.legacy_ref='inventory_history:' || h.seq::text
  )
  ON CONFLICT (project_id, legacy_ref, occurred_at) WHERE legacy_ref <> '' DO NOTHING;
  DROP TABLE inventory_history CASCADE;
 END IF;

 IF to_regclass('external_identities') IS NOT NULL THEN
  INSERT INTO iam_user_identities(provider_id, external_subject, user_id)
  SELECT issuer, subject, user_id FROM external_identities
  ON CONFLICT DO NOTHING;
  DROP TABLE external_identities CASCADE;
 END IF;
END $$;

DROP TABLE IF EXISTS legacy_portal_identity_key CASCADE;
DROP TABLE IF EXISTS ` + store.BootstrapTablePrefix + `menu_i18n CASCADE;
`

// dropLegacyEnvDeadTablesSchema migrates any remaining ops_softversion_release_operarecord_t rows
// into audit_env_events (when reachable) and drops all retired/unused per-environment tables
// including P3-08 retained application_architecture_t (P4-12, Migration v135).
const dropLegacyEnvDeadTablesSchema = `
DO $$
DECLARE
 m_ts timestamptz;
BEGIN
 IF to_regclass('ops_softversion_release_operarecord_t') IS NOT NULL AND to_regclass('audit_env_events') IS NOT NULL THEN
  FOR m_ts IN SELECT DISTINCT (date_trunc('month', COALESCE(status_update_time, now()) AT TIME ZONE 'UTC') AT TIME ZONE 'UTC') FROM ops_softversion_release_operarecord_t LOOP
   PERFORM hiops_ensure_audit_month_partition('audit_env_events', m_ts);
  END LOOP;
  INSERT INTO audit_env_events(project_id, occurred_at, actor_type, actor_id, actor_name, action, resource_type, resource_id, outcome, detail, legacy_ref)
  SELECT COALESCE(NULLIF(appid,''), 'main'), COALESCE(status_update_time, now()), 'user',
   COALESCE(implementor,''), COALESCE(implementor,''), 'software.release.record', 'software',
   COALESCE(NULLIF(micro_service,''), COALESCE(app_name,'')) || CASE WHEN COALESCE(version_no,'') <> '' THEN ':' || version_no ELSE '' END,
   CASE WHEN release_status = 2 THEN 'failure' ELSE 'success' END,
   jsonb_build_object('appId', COALESCE(appid,''), 'microService', COALESCE(micro_service,''), 'versionNo', COALESCE(version_no,''), 'changeContent', COALESCE(change_content,'')),
   'software_record:' || id
  FROM ops_softversion_release_operarecord_t r
  WHERE NOT EXISTS (
   SELECT 1 FROM audit_env_events a WHERE a.project_id=COALESCE(NULLIF(r.appid,''), 'main') AND a.legacy_ref='software_record:' || r.id
  )
  ON CONFLICT (project_id, legacy_ref, occurred_at) WHERE legacy_ref <> '' DO NOTHING;
 END IF;
END $$;

DROP TABLE IF EXISTS ops_softversion_release_operarecord_t CASCADE;
DROP TABLE IF EXISTS application_architecture_t CASCADE;
DROP TABLE IF EXISTS foundation_notify_message CASCADE;
DROP TABLE IF EXISTS project_service_config CASCADE;
DROP TABLE IF EXISTS project_service_config_history CASCADE;
DROP TABLE IF EXISTS project_service_parameter CASCADE;
DROP TABLE IF EXISTS project_third_party_dltask CASCADE;
DROP TABLE IF EXISTS hiops_sql_versions CASCADE;
`
