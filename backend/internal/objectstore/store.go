// Package objectstore talks to S3-compatible object storage with path-style
// addresses, signed with Signature Version 4.
package objectstore

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"hiops/internal/outbound"
)

var (
	ErrCapacity             = errors.New("对象存储可用空间不足或已达桶配额，请释放空间或扩容后重试")
	ErrAccess               = errors.New("对象存储拒绝访问，请核对凭据和桶权限")
	ErrConfiguration        = errors.New("对象存储配置缺失或无效")
	ErrNotFound             = errors.New("对象不存在")
	ErrExists               = errors.New("同名对象已存在")
	ErrTooLarge             = errors.New("对象大小超过上限")
	ErrConditionUnsupported = errors.New("对象存储服务不支持此写入条件")
)

// Purpose is what the outbound policy knows these connections by.
var Purpose = outbound.Purpose{Name: "object-store", PlatformPurpose: "object_store"}

// Store is one bucket of an object storage service and the account that uses
// it. Region is us-east-1 when it is empty.
type Store struct{ Endpoint, Bucket, Region, AccessKey, SecretKey string }

var validRegion = regexp.MustCompile(`^[A-Za-z0-9-]{0,64}$`)

// Problem reports the first field of the address that cannot be used.
func (s Store) Problem() (field, message string) {
	u, err := url.Parse(s.Endpoint)
	switch {
	case err != nil || u.Hostname() == "" || u.User != nil || u.Scheme != "https" && u.Scheme != "http" || u.RawQuery != "" || u.Fragment != "":
		return "endpoint", "请填写 http 或 https 开头的端点地址"
	case s.Bucket == "" || len(s.Bucket) > 128 || strings.ContainsAny(s.Bucket, "/\\\r\n\x00 ") || s.Bucket == "." || s.Bucket == "..":
		return "bucket", "请填写有效的桶名"
	case !validRegion.MatchString(s.Region):
		return "region", "区域只能有字母、数字和短横线，最多 64 个字"
	}
	return "", ""
}

// Probe checks the address, the account and the bucket with one signed request.
func (s Store) Probe(ctx context.Context) error {
	resp, err := s.do(ctx, http.MethodGet, "", url.Values{"list-type": {"2"}, "max-keys": {"1"}}, nil, 0)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if denied(resp) {
		return ErrAccess
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return errors.New("对象存储连接测试失败（HTTP " + http.StatusText(resp.StatusCode) + "）")
	}
	return nil
}

// Open reads one object as a stream.
func (s Store) Open(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	resp, err := s.object(ctx, http.MethodGet, key, nil, 0)
	if err != nil {
		return nil, 0, err
	}
	if resp.StatusCode == http.StatusOK {
		return resp.Body, resp.ContentLength, nil
	}
	resp.Body.Close()
	if denied(resp) {
		return nil, 0, ErrAccess
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, 0, ErrNotFound
	}
	return nil, 0, errors.New("对象下载失败")
}

// Read returns one object of at most limit bytes.
func (s Store) Read(ctx context.Context, key string, limit int64) ([]byte, error) {
	body, size, err := s.Open(ctx, key)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	if size > limit {
		return nil, ErrTooLarge
	}
	value, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(value)) > limit {
		return nil, ErrTooLarge
	}
	return value, nil
}

// Create writes an object only when the name is still free. An existing
// object is never replaced and is reported as ErrExists.
func (s Store) Create(ctx context.Context, key string, body io.Reader, size int64) error {
	resp, err := s.object(ctx, http.MethodPut, key, body, size)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusPreconditionFailed || resp.StatusCode == http.StatusConflict:
		return ErrExists
	default:
		return writeError(resp)
	}
}

func denied(resp *http.Response) bool {
	return resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden
}

// Only translate known storage errors. Error bodies may contain request
// details, paths and credentials and must never reach a caller.
func writeError(resp *http.Response) error {
	if resp.StatusCode == http.StatusInsufficientStorage {
		return ErrCapacity
	}
	var reply struct{ Code string }
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8192))
	if err == nil {
		if xml.Unmarshal(body, &reply) != nil && json.Unmarshal(body, &reply) != nil {
			if resp.StatusCode == http.StatusNotImplemented && len(bytes.TrimSpace(body)) == 0 {
				return ErrConditionUnsupported
			}
		} else {
			switch reply.Code {
			case "XMinioStorageFull", "XMinioAdminBucketQuotaExceeded", "QuotaExceeded":
				return ErrCapacity
			case "NotImplemented", "UnsupportedHeader", "NotSupported":
				if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusNotImplemented {
					return ErrConditionUnsupported
				}
			case "AccessDenied", "SignatureDoesNotMatch", "InvalidAccessKeyId":
				return ErrAccess
			}
		}
	}
	if denied(resp) {
		return ErrAccess
	}
	return errors.New("对象存储未确认写入")
}

// Delete removes one object. A missing object counts as removed.
func (s Store) Delete(ctx context.Context, key string) error {
	resp, err := s.object(ctx, http.MethodDelete, key, nil, 0)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound && (resp.StatusCode < 200 || resp.StatusCode >= 300) {
		return errors.New("对象删除失败")
	}
	return nil
}

func (s Store) object(ctx context.Context, method, key string, body io.Reader, size int64) (*http.Response, error) {
	if key == "" {
		return nil, errors.New("缺少对象键")
	}
	return s.do(ctx, method, key, nil, body, size)
}

// do signs and sends one request. A body is stored as plain bytes, and only
// when the name is still free.
func (s Store) do(ctx context.Context, method, key string, query url.Values, body io.Reader, size int64) (*http.Response, error) {
	return s.request(ctx, method, key, query, body, size, "")
}
func (s Store) request(ctx context.Context, method, key string, query url.Values, body io.Reader, size int64, digest string) (*http.Response, error) {
	if field, _ := s.Problem(); field != "" || s.AccessKey == "" || s.SecretKey == "" {
		return nil, ErrConfiguration
	}
	u, err := url.Parse(s.Endpoint)
	if err != nil {
		return nil, err
	}
	if err := outbound.CheckPurposeURL(ctx, nil, Purpose, u.String()); err != nil {
		return nil, err
	}
	// The key is data: slashes, Unicode and literal percent signs stay intact.
	u.Path = strings.TrimRight(u.Path, "/") + "/" + s.Bucket + "/" + key
	u.RawPath = ""
	u.RawQuery = canonicalQuery(query)
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("If-None-Match", "*")
		req.ContentLength = size
	}
	s.sign(req, time.Now(), digest)
	return objectClient.Do(req)
}

// Share a connection pool across blocks and disable transparent decompression.
var objectClient = outbound.NewClient(nil, Purpose, 180*time.Second, outbound.WithDisableCompression(), outbound.WithUseLastResponse())
