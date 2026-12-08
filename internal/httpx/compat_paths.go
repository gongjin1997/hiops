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

// 过渡期旧地址前缀、旧请求头、旧节点兼容头与原版契约/加密兼容常量，随对应阶段（P3-04 / P4-14 / P6-16 / P8-01）清理并最终于 P8-01 删除本文件。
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
	LegacyFieldIsEnabled      = "isLiveops"
	LegacyComponentType       = "LiveOps"
	LegacyPortalEnvEn         = "Liveops"
	LegacyPortalVersion       = "Liveops2.0"
	LegacyPortalAdminRole     = "liveops_admin"
	LegacyPortalAdminRoleName = "liveops admin"
	LegacySaltEAuth           = "liveops"
	LegacyUpgradeFieldUpdate  = "updateLiveops"
	LegacyUpgradeFieldCSB     = "updateCsb"
	LegacyUpgradeFieldApps    = "liveopsApps"
	LegacyUpgradeAppValue     = "liveops"
	LegacyUpgradeStageCheck   = "deployLiveopsCheck"
	LegacyUpgradeStageStart   = "liveopsStart"
	LegacyWatchProvider       = "liveops"

	// 原版审计与高危审批方法契约前缀（P6-16 / P8-01 删除）
	LegacyAuditServicePrefix    = "com.huawei.it.roma.liveops.app.service.admin.impl."
	LegacyAuditControllerPrefix = "com.huawei.it.roma.liveops.app.controller."
	LegacyRiskFileMethod        = "com.huawei.it.roma.liveops.operateFile"
	LegacyRiskScriptMethod      = "com.huawei.it.roma.liveops.operateScript"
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
