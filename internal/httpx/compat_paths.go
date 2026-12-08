package httpx

import (
	"net/http"

	"hiops/internal/store"
)

// 规范运行请求头与响应头名称。
const (
	CanonicalEnvHeader             = "X-HiOPS-Environment"
	CanonicalRoleHeader            = "X-HiOPS-Role"
	CanonicalCallIDHeader          = "X-HiOPS-Call-ID"
	CanonicalSoftwareInstallHeader = "X-HiOPS-Software-Install"
)

// 过渡期旧地址前缀、旧请求头、旧节点兼容头与原版契约/加密兼容常量，随对应阶段（P3-04 / P3-08 / P3-10 / P4-14 / P6-16 / P8-01）清理并最终于 P8-01 删除本文件。
const (
	// 旧地址前缀与旧请求头（P8-01 删除）
	LegacyPrefix                    = store.LegacyURLPrefix
	LegacyPathSegment               = "liveops"
	LegacyDevPrefix                 = "/liveops-dev"
	LegacyEnvHeader                 = "X-LiveOps-Environment"
	LegacyHeaderPrefix              = "x-liveops-"
	LegacyRoleHeader                = "liveops-role"
	LegacySoftwareInstallHeader     = "X-LiveOps-Software-Install"
	LegacyFileReceiptHeader         = "X-LiveOps-File-Receipt"
	LegacyModelFileHeader           = "X-LiveOps-Model-File"
	LegacyScriptReceiptHeader       = "X-LiveOps-Script-Receipt"
	LegacyStackStatusHeader         = "X-LiveOps-Stack-Status"
	LegacyProvisionClaimLeaseHeader = "X-LiveOps-Provision-Claim-Lease"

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

	// 原版接口/门户/组件/升级契约兼容值（P3-04 / P6-16 / P8-01 删除）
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
	LegacyDeleteStoreSuccessMsg  = "delete obs config sucess"
	LegacyRegistryAuthSigned     = "swr"
	LegacyDeployTypeContainer    = "CCE"
	LegacyStorageTypeMount       = "sfs"
	LegacyStorageTypeMountUpper  = "SFS"
	LegacyInstallKindPing        = "pingE4x"
	LegacyFnRandomDBPwd          = "randomGaussPwd"
	LegacyStepDBOp               = "gaussOp"
	LegacyStepDBOpLower          = "gaussop"
)

// HeaderOrCompat returns the canonical header value if present, otherwise falls back to the legacy compat header.
func HeaderOrCompat(h http.Header, canonical, compat string) string {
	if v := h.Get(canonical); v != "" {
		return v
	}
	return h.Get(compat)
}

// EnvironmentHeaderValues returns explicit environment header values from either CanonicalEnvHeader or LegacyEnvHeader.
// If both headers are sent with conflicting values, it returns multiple entries so callers reject the request.
func EnvironmentHeaderValues(h http.Header) []string {
	canon := h.Values(CanonicalEnvHeader)
	legacy := h.Values(LegacyEnvHeader)
	switch {
	case len(canon) == 0:
		return legacy
	case len(legacy) == 0:
		return canon
	case len(canon) == 1 && len(legacy) == 1 && canon[0] == legacy[0]:
		return canon
	default:
		out := make([]string, 0, len(canon)+len(legacy))
		out = append(out, canon...)
		out = append(out, legacy...)
		return out
	}
}
