package oci

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
)

const (
	KittingOCIManifest      = "application/vnd.oci.image.manifest.v1+json"
	KittingDockerV2Manifest = "application/vnd.docker.distribution.manifest.v2+json"
	KittingManifestAccept   = KittingOCIManifest + ", " + KittingDockerV2Manifest
)

var registryRepository = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*(/[a-z0-9]+([._-][a-z0-9]+)*)+$`)
var registryTag = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)

type ImageRegistry struct {
	base              *url.URL
	repo              string
	tag               string
	auth              RegistryAuthentication
	allowInsecureHTTP bool
	bearer            string
	client            *http.Client
}

func (r *ImageRegistry) SetTransport(tr http.RoundTripper) {
	if r.client != nil {
		r.client.Transport = tr
	}
}

func (r *ImageRegistry) Authenticate(credentials, caCert string) error {
	auth, err := RegistryLogin(r.base.Host, credentials)
	if err != nil {
		return err
	}
	r.auth = auth
	if r.auth.AllowInsecureHTTP {
		r.allowInsecureHTTP = true
	}
	if caCert == "" && strings.TrimSpace(r.auth.CACertPEM) != "" {
		client, err := RegistryHTTPClient(r.auth.CACertPEM, r.base.String(), r.auth.TokenRealm)
		if err != nil {
			return err
		}
		r.client = client
	} else if r.auth.TokenRealm != "" {
		client, err := RegistryHTTPClient(caCert, r.base.String(), r.auth.TokenRealm)
		if err != nil {
			return err
		}
		r.client = client
	}
	return nil
}

func OpenImageRegistry(base, organization, reference, credentials string) (*ImageRegistry, error) {
	return OpenImageRegistryWithOptions(base, organization, reference, credentials, "", false)
}

func OpenImageRegistryWithOptions(base, organization, reference, credentials, caCertPEM string, allowInsecureHTTP bool) (*ImageRegistry, error) {
	if !strings.Contains(base, "://") {
		base = "https://" + base
	}
	endpoint, err := url.Parse(base)
	if err != nil || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.RawQuery != "" ||
		endpoint.Fragment != "" || (endpoint.Path != "" && endpoint.Path != "/") {
		return nil, errors.New("镜像仓库登记配置无效")
	}
	auth, err := RegistryLogin(endpoint.Host, credentials)
	if err != nil {
		return nil, err
	}
	allowHTTP := allowInsecureHTTP || auth.AllowInsecureHTTP
	effectiveCA := strings.TrimSpace(caCertPEM)
	if effectiveCA == "" {
		effectiveCA = strings.TrimSpace(auth.CACertPEM)
	}
	ip := net.ParseIP(endpoint.Hostname())
	if endpoint.Scheme != "https" && !(endpoint.Scheme == "http" && (allowHTTP || endpoint.Hostname() == "localhost" || ip.IsLoopback())) {
		return nil, errors.New("镜像仓库需要 HTTPS 或本机 HTTP")
	}
	reference = strings.TrimPrefix(strings.TrimPrefix(reference, "https://"), "http://")
	domain, image, ok := strings.Cut(reference, "/")
	if !ok || !strings.EqualFold(domain, endpoint.Host) || len(image) > 400 {
		return nil, errors.New("镜像目标不属于已登记仓库")
	}
	repo, tag, ok := strings.Cut(image, ":")
	if !ok || !registryRepository.MatchString(repo) || !registryTag.MatchString(tag) ||
		organization == "" || !strings.HasPrefix(repo, organization+"/") {
		return nil, errors.New("镜像目标命名空间或标签无效")
	}
	client, err := RegistryHTTPClient(effectiveCA, endpoint.String(), auth.TokenRealm)
	if err != nil {
		return nil, err
	}
	return &ImageRegistry{
		base: endpoint, repo: repo, tag: tag, auth: auth,
		allowInsecureHTTP: allowHTTP,
		client:            client,
	}, nil
}

func (r *ImageRegistry) api(suffix string) *url.URL {
	return r.base.ResolveReference(&url.URL{Path: "/v2/" + r.repo + "/" + suffix})
}

func (r *ImageRegistry) send(ctx context.Context, method string, target *url.URL, body io.ReadSeeker, size int64, media string) (int, http.Header, error) {
	if target.Scheme != r.base.Scheme || !strings.EqualFold(target.Host, r.base.Host) || target.User != nil {
		return 0, nil, errors.New("仓库回执跳出了登记地址")
	}
	var start int64
	if body != nil {
		var err error
		start, err = body.Seek(0, io.SeekCurrent)
		if err != nil {
			return 0, nil, err
		}
	}
	status, headers, err := r.request(ctx, method, target, body, size, media)
	if err != nil || status != http.StatusUnauthorized || r.auth.Token != "" {
		return status, headers, err
	}
	challenge, ok := bearerChallenge(headers.Values("WWW-Authenticate"))
	if !ok {
		return status, headers, nil
	}
	token, err := r.ExchangeRegistryToken(ctx, challenge)
	if err != nil {
		return status, headers, err
	}
	if body != nil {
		if _, err = body.Seek(start, io.SeekStart); err != nil {
			return status, headers, err
		}
	}
	r.bearer = token
	return r.request(ctx, method, target, body, size, media)
}

func (r *ImageRegistry) request(ctx context.Context, method string, target *url.URL, body io.Reader, size int64, media string) (int, http.Header, error) {
	var payload io.Reader
	if body != nil {
		payload = io.NopCloser(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), payload)
	if err != nil {
		return 0, nil, errors.New("无法建立镜像仓库请求")
	}
	if body != nil {
		req.ContentLength = size
	}
	if media != "" {
		req.Header.Set("Content-Type", media)
	}
	if r.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+r.bearer)
	} else if r.auth.Token != "" {
		req.Header.Set("Authorization", "Bearer "+r.auth.Token)
	} else if r.auth.Username != "" {
		req.SetBasicAuth(r.auth.Username, r.auth.Password)
	}
	if method == http.MethodHead {
		req.Header.Set("Accept", KittingManifestAccept)
	}
	res, err := r.client.Do(req)
	if err != nil {
		return 0, nil, errors.New("无法连接镜像仓库")
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
	return res.StatusCode, res.Header, nil
}

func (r *ImageRegistry) uploadBlob(ctx context.Context, blob Blob) error {
	status, headers, err := r.send(ctx, http.MethodHead, r.api("blobs/"+blob.Digest), nil, 0, "")
	if err != nil {
		return err
	}
	if status == http.StatusOK {
		if digest := headers.Get("Docker-Content-Digest"); digest != "" && digest != blob.Digest {
			return errors.New("仓库中已有内容的摘要与归档不符")
		}
		if length := headers.Get("Content-Length"); length != "" && length != strconv.FormatInt(blob.Size, 10) {
			return errors.New("仓库中已有内容的大小与归档不符")
		}
		return nil
	}
	if status != http.StatusNotFound {
		return errors.New("无法查询镜像仓库内容")
	}
	entry := r.api("blobs/uploads/")
	status, headers, err = r.send(ctx, http.MethodPost, entry, nil, 0, "")
	if err != nil || status != http.StatusAccepted {
		return errors.New("镜像仓库拒绝创建上传会话")
	}
	location := headers.Get("Location")
	if location == "" {
		return errors.New("镜像仓库未返回上传位置")
	}
	pending, err := entry.Parse(location)
	if err != nil || pending.Fragment != "" || pending.RawPath != "" || !strings.HasPrefix(pending.Path, entry.Path) {
		return errors.New("镜像仓库返回了无效的上传位置")
	}
	session := strings.TrimPrefix(pending.Path, entry.Path)
	if session == "" || session == "." || session == ".." || strings.ContainsAny(session, "/\\") {
		return errors.New("镜像仓库返回了无效的上传会话")
	}
	q := pending.Query()
	q.Set("digest", blob.Digest)
	pending.RawQuery = q.Encode()
	f, err := os.Open(blob.File)
	if err != nil {
		return errors.New("镜像内容暂存文件不可读")
	}
	defer f.Close()
	status, headers, err = r.send(ctx, http.MethodPut, pending, f, blob.Size, "application/octet-stream")
	if err != nil || status != http.StatusCreated {
		status, confirmed, queryErr := r.send(ctx, http.MethodHead, r.api("blobs/"+blob.Digest), nil, 0, "")
		if queryErr == nil && status == http.StatusOK && confirmed.Get("Docker-Content-Digest") == blob.Digest &&
			confirmed.Get("Content-Length") == strconv.FormatInt(blob.Size, 10) {
			return nil
		}
		return errors.New("镜像仓库未确认保存内容层")
	}
	if digest := headers.Get("Docker-Content-Digest"); digest != "" && digest != blob.Digest {
		return errors.New("镜像仓库内容摘要不一致")
	}
	return nil
}

func (r *ImageRegistry) Publish(ctx context.Context, image OCIImage) error {
	if err := r.uploadBlob(ctx, image.Config); err != nil {
		return err
	}
	for _, layer := range image.Layers {
		if err := r.uploadBlob(ctx, layer); err != nil {
			return err
		}
	}
	raw := image.manifest
	if len(raw) == 0 {
		var err error
		raw, err = json.Marshal(image)
		if err != nil {
			return err
		}
	}
	target := r.api("manifests/" + r.tag)
	sum := sha256.Sum256(raw)
	expected := "sha256:" + hex.EncodeToString(sum[:])
	status, headers, err := r.send(ctx, http.MethodHead, target, nil, 0, "")
	if err == nil && status == http.StatusOK && headers.Get("Docker-Content-Digest") == expected {
		return nil
	}
	// The provider can commit the manifest before losing the response.
	_, _, _ = r.send(ctx, http.MethodPut, target, bytes.NewReader(raw), int64(len(raw)), KittingOCIManifest)
	status, headers, err = r.send(ctx, http.MethodHead, target, nil, 0, "")
	if err != nil || status != http.StatusOK || headers.Get("Docker-Content-Digest") != expected {
		return errors.New("镜像清单提交后未取得匹配的仓库回执")
	}
	return nil
}

// ProbeRegistry executes a live /v2/ ping (including bearer/basic authentication
// handshake when configured) against the specified OCI registry endpoint.
func ProbeRegistry(ctx context.Context, base, credentials, caCertPEM string, allowInsecureHTTP bool) error {
	if !strings.Contains(base, "://") {
		base = "https://" + base
	}
	endpoint, err := url.Parse(strings.TrimSpace(base))
	if err != nil || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.RawQuery != "" ||
		endpoint.Fragment != "" || (endpoint.Path != "" && endpoint.Path != "/") {
		return errors.New("镜像仓库登记配置无效")
	}
	auth, err := RegistryLogin(endpoint.Host, credentials)
	if err != nil {
		return err
	}
	allowHTTP := allowInsecureHTTP || auth.AllowInsecureHTTP
	effectiveCA := strings.TrimSpace(caCertPEM)
	if effectiveCA == "" {
		effectiveCA = strings.TrimSpace(auth.CACertPEM)
	}
	ip := net.ParseIP(endpoint.Hostname())
	if endpoint.Scheme != "https" && !(endpoint.Scheme == "http" && (allowHTTP || endpoint.Hostname() == "localhost" || (ip != nil && ip.IsLoopback()))) {
		return errors.New("镜像仓库需要 HTTPS 或本机 HTTP")
	}
	client, err := RegistryHTTPClient(effectiveCA, endpoint.String(), auth.TokenRealm)
	if err != nil {
		return err
	}
	reg := &ImageRegistry{
		base:              endpoint,
		auth:              auth,
		allowInsecureHTTP: allowHTTP,
		client:            client,
	}
	target := endpoint.ResolveReference(&url.URL{Path: "/v2/"})
	status, _, err := reg.send(ctx, http.MethodGet, target, nil, 0, "")
	if err != nil {
		return err
	}
	if status == http.StatusOK {
		return nil
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return errors.New("镜像仓库认证失败（HTTP " + strconv.Itoa(status) + "）")
	}
	return errors.New("镜像仓库连通性测试失败（HTTP " + strconv.Itoa(status) + "）")
}
