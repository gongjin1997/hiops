package legacyappmodel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const iacDirectPackageLimit int64 = 1 << 30

// The environment's package registration names the network source. An upload
// reference alone never authorizes a fetch, even if it looks like a URL.
func validIACDirectSource(raw string) bool {
	if len(raw) == 0 || len(raw) > 4096 || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, "\r\n\\#") {
		return false
	}
	u, err := url.ParseRequestURI(raw)
	if err != nil || u.User != nil || u.Opaque != "" || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return false
	}
	return u.Path != "" && u.Path != "/"
}

// A private reference survives restart without storing the source URL, which
// may contain site-specific parameters, in the public job document.
func (spec saltPackageRegistration) directFingerprint() string {
	return resourceNetworkID("iac-direct-package", spec.DirectURL, spec.SHA256, spec.Name, spec.Type, spec.Target)
}

func (spec saltPackageRegistration) admitsSource(mode, source string) bool {
	switch mode {
	case "http-upload":
		return spec.Path != "" && spec.Reference == source
	case "http-direct":
		return spec.DirectURL != "" && spec.DirectURL == source && validIACDirectSource(source)
	default:
		return false
	}
}

func (spec saltPackageRegistration) sourceFingerprint(mode string) string {
	if mode == "http-direct" {
		return spec.directFingerprint()
	}
	return resourceNetworkID("iac-upload-package", spec.Reference, spec.Path, spec.SHA256, spec.Name, spec.Type, spec.Target)
}

func (spec saltPackageRegistration) validForStoredJob(job document) bool {
	mode := job.string("bootstrapType")
	if mode == "" {
		return job.string("executor") != managedIACPackageExecutor
	}
	return (mode == "http-upload" && spec.Path != "" || mode == "http-direct" && spec.DirectURL != "") && spec.sourceFingerprint(mode) == job.string("packageSourceFingerprint")
}

func stageRegisteredIACPackage(ctx context.Context, sourceRoot, root *os.Root, name string, spec saltPackageRegistration, mode string) error {
	if mode == "http-upload" {
		return stageIACPackageFrom(sourceRoot, root, name, spec)
	}
	if mode != "http-direct" || !validIACDirectSource(spec.DirectURL) {
		return modelError("部署包来源尚未在当前环境登记")
	}
	// No proxy credentials, cookies, redirects or caller-provided headers are
	// forwarded to an artifact store. The standard trust store verifies HTTPS.
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.DisableCompression = true
	defer tr.CloseIdleConnections()
	return fetchIACPackage(ctx, root, name, spec, tr, iacDirectPackageLimit)
}

func fetchIACPackage(ctx context.Context, root *os.Root, name string, spec saltPackageRegistration, transport http.RoundTripper, limit int64) error {
	if !validIACDirectSource(spec.DirectURL) || !validCloudComputeID(name) || limit < 1 || limit > iacDirectPackageLimit {
		return modelError("部署包登记无效")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, spec.DirectURL, nil)
	if err != nil {
		return modelError("部署包来源地址无效")
	}
	req.Header.Set("Accept-Encoding", "identity")
	client := http.Client{Transport: transport, Timeout: 5 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(req)
	if err != nil {
		return modelError("无法从登记来源读取部署包")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.ContentLength > limit {
		return modelError("来源未返回可接受的完整部署包")
	}
	temporary := ".iac-download-" + uuid()
	output, err := root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return modelError("无法暂存部署包")
	}
	defer root.Remove(temporary)
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(output, h), io.LimitReader(response.Body, limit+1))
	if copyErr == nil {
		copyErr = output.Chmod(0640)
	}
	closeErr := output.Close()
	if copyErr != nil || closeErr != nil || n == 0 || n > limit || (response.ContentLength >= 0 && n != response.ContentLength) || hex.EncodeToString(h.Sum(nil)) != spec.SHA256 {
		return modelError("下载的部署包不完整或与登记摘要不符")
	}
	if err := ctx.Err(); err != nil {
		return modelError("部署包下载已取消")
	}
	// The target becomes visible exactly once. A colliding existing file is
	// never removed or replaced when this request fails.
	if err := root.Link(temporary, name); err != nil {
		return modelError("无法发布已核验的部署包")
	}
	return nil
}
