// Package httpx provides shared HTTP helpers and response formatting.
package httpx

// 规范运行请求头与响应头名称。
const (
	CanonicalEnvHeader = "X-HiOPS-Environment"

	CanonicalCallIDHeader          = "X-HiOPS-Call-ID"
	CanonicalSoftwareInstallHeader = "X-HiOPS-Software-Install"
)
