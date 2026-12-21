package httpx

import (
	"hiops/internal/store"
)

// 规范运行请求头与响应头名称。
const (
	CanonicalEnvHeader             = "X-HiOPS-Environment"
	CanonicalRoleHeader            = "X-HiOPS-Role"
	CanonicalCallIDHeader          = "X-HiOPS-Call-ID"
	CanonicalSoftwareInstallHeader = "X-HiOPS-Software-Install"
)

// 保留存量格式、迁移及历史对照所需的标识。旧前缀仅用于识别已退出的流量。
const (
	// 退役前缀与网关禁止转发的身份标识
	LegacyPrefix      = store.LegacyURLPrefix
	LegacyPathSegment = "liveops"
	LegacyDevPrefix   = "/liveops-dev"

	LegacyHeaderPrefix = "x-liveops-"
	LegacyRoleHeader   = "liveops-role"

	// 已持久化密文前缀、附件引用方案与历史签名/AAD 域分离符（P4-14 迁移后删除）
	LegacySecretPrefix           = "liveops:v1:"
	LegacyFileScheme             = "LiveOpsFile:"
	LegacyPackageScheme          = "LiveOpsPackage:"
	LegacyOpLogKeyDomain         = "liveops/oplog/v1\x00"
	LegacyModelFileSigDomain     = "liveops:model-file-signature:v1\x00"
	LegacyRegistryAADPrefix      = "liveops-image-registry-v1"
	LegacySaltFileAcceptedDomain = "liveops/salt/file/accepted/v1"
	LegacySaltPushAcceptedDomain = "liveops/salt/push/accepted/v1"
	LegacySaltScriptAccepted     = "liveops/salt/script/accepted/v1"

	// 历史契约和持久化值
	LegacyFieldIsEnabled        = "isLiveops"
	LegacyComponentType         = "LiveOps"
	LegacyComponentTypeExternal = "XAC"
	LegacyPortalEnvEn           = "Liveops"
	LegacyPortalVersion         = "Liveops2.0"
	LegacyPortalAdminRole       = "liveops_admin"
	LegacyPortalAdminRoleName   = "liveops admin"
	LegacySaltEAuth             = "liveops"
	LegacyUpgradeFieldUpdate    = "updateLiveops"
	LegacyUpgradeFieldExternal  = "updateCsb"
	LegacyUpgradeFieldApps      = "liveopsApps"
	LegacyUpgradeAppValue       = "liveops"
	LegacyUpgradeStageCheck     = "deployLiveopsCheck"
	LegacyUpgradeStageStart     = "liveopsStart"
	LegacyWatchProvider         = "liveops"

	// 原版审计与高危审批方法/路径/Cookie 契约（P6-16 / P8-01 删除）
	LegacyAuditServicePrefix    = "com.huawei.it.roma.liveops.app.service.admin.impl."
	LegacyAuditControllerPrefix = "com.huawei.it.roma.liveops.app.controller."
	LegacyRiskFileMethod        = "com.huawei.it.roma.liveops.operateFile"
	LegacyRiskScriptMethod      = "com.huawei.it.roma.liveops.operateScript"
	LegacyRiskAPISegment        = "orc"
	LegacyRiskCheckSegment      = "orc-number-check"
	LegacyRiskAPICodeCookie     = "orc-api-code"
	LegacyRiskTokenCookie       = "x-orc-token"
	LegacyRiskTokenHeader       = "X-ORC-Token"

	// 原版门户语言 Cookie、敏感词检查路由、已退役单点登录前缀（P8-01 删除）
	LegacyLangCookie       = "_ROMA_LANG"
	LegacyTextCheckSegment = "romaCommon"
	LegacySSOPrefix        = "/roma-web"

	// 原版部署模板/全局参数/对象存储/镜像仓库/挂载目录/外部拨测协议字段（P3-02 / P3-05 / P3-08 / P3-10 / P8-01 删除）
	LegacyTemplateReleaseRoot    = "hcsVmRelease"
	LegacyDisableUploadSetting   = "disableHcsS3Upload"
	LegacyGlobalParamSegment     = "csb"
	LegacyOrderExecutor          = "csb-order-app"
	LegacyOrderDeployTaskID      = "csbDeployTaskId"
	LegacyProbeType              = "GAIA"
	LegacyProbeTypeLower         = "gaia"
	LegacyProbeTestConfigKey     = "gaiaTestConfig"
	LegacyProbeTestKey           = "gaiaTest"
	LegacyExternalArtifactSource = store.LegacyExternalArtifactSource
	LegacyStoreType              = "obs"
	LegacyStoreTypeUpper         = "OBS"
	LegacyStoreConfigSegment     = "obsconfig"
	LegacyFieldSourceStore       = "sourceOBS"
	LegacyFieldTargetStore       = "targetOBS"
	LegacyFieldSourceStoreName   = "sourceOBSName"
	LegacyFieldTargetStoreName   = "targetOBSName"
	LegacyFieldStoreConfigID     = "obsConfigId"
	LegacyFieldStoreRule         = "obsrule"
	LegacyFieldRegistryRule      = "swrrule"
	LegacyFieldJSONPathOnStore   = "jsonPathOnObs"
	LegacyStoreConfigFromKey     = "obs.config.from"
	LegacyGlobalStoreEndpointKey = "Global.obs-endpoint"
	LegacyStoreMinIOKey          = "obs-minio"
	LegacyStoreScheme            = "obs://"
	LegacySameStoreMiddleField   = "_sameOBSMiddle"
	LegacySameStoreCurrentField  = "_sameOBSCurrent"
	LegacyDeleteStoreSuccessMsg  = "delete obs config success"
	LegacyRegistryAuthSigned     = "swr"
	LegacyDeployTypeContainer    = "CCE"
	LegacyStorageTypeMount       = "sfs"
	LegacyStorageTypeMountUpper  = "SFS"
	LegacyInstallKindPing        = "pingE4x"
	LegacyFnRandomDBPwd          = "randomGaussPwd"
	LegacyStepDBOp               = "gaussOp"
	LegacyStepDBOpLower          = "gaussop"
)
