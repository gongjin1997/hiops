// Package objectstore implements path-style S3 (SigV2 / SigV4) and native object storage.
package objectstore

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"hiops/internal/outbound"
)

// ObjectStore uses either the released S3-compatible object storage protocol (SigV2 or AWS SigV4 for
// MinIO and modern S3-compatible stores) or the explicitly selected
// environment-local library.
type ObjectStore struct {
	Endpoint, DefaultBucket, AccessKey, SecretKey string
	Region, SignatureVersion                      string
	native                                        *nativeStore
	tx                                            *sql.Tx
	resolve                                       func(context.Context, *sql.Tx) (ObjectStore, bool)
}

// WithResolver attaches a live lookup function (e.g. reading env_integrations from DB)
// so that configured remote object storage takes effect immediately without restart,
// falling back to o (such as native DB storage) when no external connection is active.
func (o ObjectStore) WithResolver(fn func(context.Context, *sql.Tx) (ObjectStore, bool)) ObjectStore {
	o.resolve = fn
	return o
}

// Resolve returns the live external ObjectStore from the resolver if one is active,
// otherwise returning o unchanged.
func (o ObjectStore) Resolve(ctx context.Context) ObjectStore {
	if o.resolve != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		if live, ok := o.resolve(ctx, o.tx); ok && live.Configured() {
			return live
		}
	}
	return o
}

// Probe performs a live signed S3 connectivity check against the configured bucket.
func (o ObjectStore) Probe(ctx context.Context) error {
	o = o.Resolve(ctx)
	if o.IsNative() {
		_, err := o.nativeBuckets(ctx)
		return err
	}
	if _, err := o.remoteEndpoint(); err != nil {
		return err
	}
	bucket := strings.TrimSpace(o.DefaultBucket)
	if bucket == "" {
		resp, err := o.sendResource(ctx, http.MethodGet, "/", nil)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return errors.New("对象存储连接测试失败（HTTP " + http.StatusText(resp.StatusCode) + "）")
		}
		return nil
	}
	q := url.Values{"list-type": {"2"}, "max-keys": {"1"}}
	resp, err := o.sendRequest(ctx, http.MethodGet, bucket, "", q)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return errors.New("对象存储连接测试失败（HTTP " + http.StatusText(resp.StatusCode) + "）")
	}
	return nil
}

func (o ObjectStore) Configured() bool {
	if o.IsNative() {
		return o.native.db != nil && validNativeApp(o.native.app)
	}
	_, err := o.remoteEndpoint()
	return err == nil
}

// ValidateOptional checks that either all remote object store fields are empty
// or a complete, valid endpoint, bucket, and credential pair are supplied.
func (o ObjectStore) ValidateOptional(name string) error {
	if o.IsNative() {
		return nil
	}
	if o.Endpoint == "" && o.DefaultBucket == "" && o.AccessKey == "" && o.SecretKey == "" {
		if _, err := o.effectiveSignatureVersion(); err != nil {
			return errors.New(name + " " + err.Error())
		}
		if !validS3Region(strings.TrimSpace(o.Region)) {
			return errors.New(name + " 对象存储区域配置无效")
		}
		return nil
	}
	if _, err := o.remoteEndpoint(); err != nil {
		return errors.New(name + " 对象存储配置不完整或地址无效")
	}
	if o.DefaultBucket == "" || strings.ContainsAny(o.DefaultBucket, "/\\") || o.DefaultBucket == "." || o.DefaultBucket == ".." {
		return errors.New(name + " 对象存储默认桶配置无效")
	}
	if _, err := o.effectiveSignatureVersion(); err != nil {
		return errors.New(name + " " + err.Error())
	}
	if !validS3Region(strings.TrimSpace(o.Region)) {
		return errors.New(name + " 对象存储区域配置无效")
	}
	return nil
}

func (o ObjectStore) remoteEndpoint() (*url.URL, error) {
	u, err := url.Parse(o.Endpoint)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || u.RawQuery != "" || u.Fragment != "" || o.AccessKey == "" || o.SecretKey == "" {
		return nil, ErrStoreConfiguration
	}
	return u, nil
}

var ErrStoreConfiguration = errors.New("object store configuration missing or invalid")

func (o ObjectStore) send(ctx context.Context, method, bucket, key string) (*http.Response, error) {
	return o.sendRequest(ctx, method, bucket, key, nil)
}

func (o ObjectStore) sendRequest(ctx context.Context, method, bucket, key string, query url.Values) (*http.Response, error) {
	if bucket == "" {
		bucket = o.DefaultBucket
	}
	if bucket == "" || strings.ContainsAny(bucket, "/\\") || bucket == "." || bucket == ".." {
		return nil, ErrStoreConfiguration
	}
	if key == "" && len(query) == 0 {
		return nil, errors.New("object key missing")
	}
	return o.sendResource(ctx, method, "/"+bucket+"/"+key, query)
}

func (o ObjectStore) sendResource(ctx context.Context, method, path string, query url.Values) (*http.Response, error) {
	return o.sendResourceBody(ctx, method, path, query, nil, "")
}

func (o ObjectStore) sendResourceBody(ctx context.Context, method, path string, query url.Values, body io.Reader, contentType string) (*http.Response, error) {
	return o.sendSizedBody(ctx, method, path, query, body, contentType, -1)
}
func (o ObjectStore) sendSizedBody(ctx context.Context, method, path string, query url.Values, body io.Reader, contentType string, size int64, metadata ...map[string]string) (*http.Response, error) {
	return o.sendConditionalBody(ctx, method, path, query, body, contentType, size, "", "", metadata...)
}
func (o ObjectStore) sendConditionalBody(ctx context.Context, method, path string, query url.Values, body io.Reader, contentType string, size int64, match, none string, metadata ...map[string]string) (*http.Response, error) {
	return o.sendObjectRequest(ctx, method, path, query, body, contentType, size, match, none, "", "", metadata...)
}
func (o ObjectStore) sendObjectRequest(ctx context.Context, method, path string, query url.Values, body io.Reader, contentType string, size int64, match, none, copySource, sourceMatch string, metadata ...map[string]string) (*http.Response, error) {
	u, err := o.remoteEndpoint()
	if err != nil {
		return nil, err
	}
	purpose := outbound.Purpose{Name: "object-store", PlatformPurpose: "object_store"}
	if err := outbound.CheckPurposeURL(ctx, nil, purpose, u.String()); err != nil {
		return nil, err
	}
	// Path is object data. Keep slashes, Unicode and literal percent signs intact under URL escaping.
	resource := (&url.URL{Path: path}).EscapedPath()
	u.Path = strings.TrimRight(u.Path, "/") + path
	u.RawPath = ""
	u.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	if size >= 0 {
		req.ContentLength = size
	}
	date := time.Now().UTC().Format(http.TimeFormat)
	req.Header.Set("Date", date)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if match != "" {
		req.Header.Set("If-Match", match)
	}
	if none != "" {
		req.Header.Set("If-None-Match", none)
	}
	var canonicalHeaders strings.Builder
	if copySource != "" {
		req.Header.Set("x-amz-copy-source", copySource)
		req.Header.Set("x-amz-copy-source-if-match", sourceMatch)
		canonicalHeaders.WriteString("x-amz-copy-source:" + copySource + "\n")
		canonicalHeaders.WriteString("x-amz-copy-source-if-match:" + sourceMatch + "\n")
	}
	if len(metadata) == 1 {
		keys := make([]string, 0, len(metadata[0]))
		for key, value := range metadata[0] {
			if key == "" || strings.ContainsAny(value, "\r\n\x00") {
				return nil, errors.New("object metadata is invalid")
			}
			for _, ch := range key {
				if !(ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-') {
					return nil, errors.New("object metadata key is invalid")
				}
			}
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			header := "x-amz-meta-" + key
			value := strings.TrimSpace(metadata[0][key])
			req.Header.Set(header, value)
			canonicalHeaders.WriteString(header + ":" + value + "\n")
		}
	}
	sigVer, err := o.effectiveSignatureVersion()
	if err != nil {
		return nil, err
	}
	if sigVer == SignatureV4 {
		o.SignV4(req, query, time.Now().UTC())
	} else {
		mac := hmac.New(sha1.New, []byte(o.SecretKey))
		// Listing controls such as list-type and continuation-token are absent from
		// the Signature V2 canonical resource.
		io.WriteString(mac, method+"\n\n"+contentType+"\n"+date+"\n"+canonicalHeaders.String()+resource)
		req.Header.Set("Authorization", "AWS "+o.AccessKey+":"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	}
	client := outbound.NewClient(nil, outbound.Purpose{
		Name:            "object-store",
		PlatformPurpose: "object_store",
	}, 180*time.Second, outbound.WithUseLastResponse())
	return client.Do(req)
}

// OpenStream opens a streaming reader for (bucket, key) without buffering the full object in RAM (问题 28a).
func (o ObjectStore) OpenStream(ctx context.Context, bucket, key string) (io.ReadCloser, int64, error) {
	o = o.Resolve(ctx)
	if o.IsNative() {
		return o.nativeOpen(ctx, bucket, key, 0)
	}
	res, err := o.send(ctx, http.MethodGet, bucket, key)
	if err != nil {
		return nil, 0, err
	}
	if res.StatusCode != http.StatusOK {
		_ = res.Body.Close()
		return nil, 0, fmt.Errorf("对象存储下载失败（HTTP %d）", res.StatusCode)
	}
	return res.Body, res.ContentLength, nil
}

func (o ObjectStore) Get(ctx context.Context, bucket, key string) ([]byte, error) {
	return o.GetWithLimit(ctx, bucket, key, 0)
}

// GetWithLimit rejects responses larger than maxBytes. A zero limit is unlimited.
func (o ObjectStore) GetWithLimit(ctx context.Context, bucket, key string, maxBytes int64) ([]byte, error) {
	o = o.Resolve(ctx)
	if o.IsNative() {
		return o.nativeGet(ctx, bucket, key, maxBytes)
	}
	res, err := o.send(ctx, http.MethodGet, bucket, key)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, errors.New("object download failed")
	}
	if maxBytes <= 0 {
		return io.ReadAll(res.Body)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, errors.New("object exceeds size limit")
	}
	return data, nil
}

// Put uploads an object to the configured path-style bucket with a signed request.
func (o ObjectStore) Put(ctx context.Context, bucket, key, contentType string, contents []byte) error {
	o = o.Resolve(ctx)
	if o.IsNative() {
		if strings.ContainsAny(contentType, "\r\n") {
			return errors.New("object content type invalid")
		}
		return o.nativePut(ctx, bucket, key, bytes.NewReader(contents), int64(len(contents)))
	}
	if bucket == "" {
		bucket = o.DefaultBucket
	}
	if bucket == "" || strings.ContainsAny(bucket, "/\\") || bucket == "." || bucket == ".." {
		return ErrStoreConfiguration
	}
	if key == "" || strings.ContainsAny(contentType, "\r\n") {
		return errors.New("object key or content type invalid")
	}
	res, err := o.sendResourceBody(ctx, http.MethodPut, "/"+bucket+"/"+key, nil, bytes.NewReader(contents), contentType)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return errors.New("object upload failed")
	}
	return nil
}

// Repository limits software version cleanup to the application's configured sources.
type Repository struct {
	Store            ObjectStore
	Sources          []string
	ManualUpload     bool
	ManualUploadFunc func(context.Context) bool
}

func (p Repository) DeleteObject(ctx context.Context, app, key string) error {
	parts := strings.Split(key, "/")
	if len(parts) < 3 || app == "" || parts[0] != app || !strings.Contains(key, ".") {
		return nil
	}
	for _, part := range parts {
		if part == "." || part == ".." || strings.Contains(part, "\\") {
			return errors.New("制品路径无效")
		}
	}
	sources := p.Sources
	if len(sources) == 0 {
		sources = []string{"ops", "tfs", "ManualUpload", "Local", "S3File"}
	}
	allowManual := p.ManualUpload
	if p.ManualUploadFunc != nil {
		allowManual = p.ManualUploadFunc(ctx)
	}
	eligible := false
	for _, source := range sources {
		if strings.TrimSpace(source) == parts[1] && (allowManual || !strings.EqualFold(parts[1], "ManualUpload")) {
			eligible = true
			break
		}
	}
	if !eligible {
		return nil
	}
	if p.Store.IsNative() {
		if app != p.Store.native.app {
			return errors.New("执行删除的所属应用与环境制品库不一致")
		}
		_, err := p.Store.DeleteObject(ctx, "", key)
		return err
	}
	head, err := p.Store.send(ctx, http.MethodHead, "", key)
	if err != nil {
		return errors.New("制品仓库查询失败")
	}
	head.Body.Close()
	if head.StatusCode == http.StatusNotFound {
		return nil
	}
	if head.StatusCode != http.StatusOK {
		return errors.New("制品仓库查询失败")
	}
	res, err := p.Store.send(ctx, http.MethodDelete, "", key)
	if err != nil {
		return errors.New("制品仓库删除结果待核对")
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound || res.StatusCode >= 200 && res.StatusCode < 300 {
		return nil
	}
	return errors.New("制品仓库删除失败")
}
