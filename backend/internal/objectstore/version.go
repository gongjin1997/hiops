package objectstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
)

var (
	ErrVersioning = errors.New("制品桶须启用版本控制，且账号可读取版本配置和指定对象版本")
	ErrIntegrity  = errors.New("制品块的版本、长度或校验值不符")
)

// RequireVersioning checks the bucket without changing its configuration.
func (s Store) RequireVersioning(ctx context.Context) error {
	resp, err := s.do(ctx, http.MethodGet, "", url.Values{"versioning": {""}}, nil, 0)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if denied(resp) {
		return ErrAccess
	}
	var cfg struct{ Status string }
	if resp.StatusCode != http.StatusOK || xml.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&cfg) != nil || cfg.Status != "Enabled" {
		return ErrVersioning
	}
	return nil
}

func versionID(h http.Header) (string, error) {
	v := strings.TrimSpace(h.Get("X-Amz-Version-Id"))
	if v == "" || v == "null" || len(v) > 1024 {
		return "", ErrVersioning
	}
	return v, nil
}

// PutBlock pins a specific object version. A retry after an uncertain PUT may
// reuse the existing version only after checking its entire contents.
func (s Store) PutBlock(ctx context.Context, key string, data []byte) (string, error) {
	if key == "" || len(data) == 0 {
		return "", ErrConfiguration
	}
	digest := sha256.Sum256(data)
	resp, err := s.request(ctx, http.MethodPut, key, nil, bytes.NewReader(data), int64(len(data)), hex.EncodeToString(digest[:]))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK, http.StatusCreated:
		return versionID(resp.Header)
	case http.StatusPreconditionFailed, http.StatusConflict:
		head, err := s.object(ctx, http.MethodHead, key, nil, 0)
		if err != nil {
			return "", err
		}
		head.Body.Close()
		if denied(head) {
			return "", ErrAccess
		}
		if head.StatusCode != http.StatusOK {
			return "", ErrNotFound
		}
		version, err := versionID(head.Header)
		if err != nil {
			return "", err
		}
		if _, err = s.ReadBlock(ctx, key, version, len(data), hex.EncodeToString(digest[:])); err != nil {
			return "", err
		}
		return version, nil
	default:
		return "", writeError(resp)
	}
}

// ReadBlock never falls back to the latest version. Authenticate the whole
// block before returning even a subrange of it.
func (s Store) ReadBlock(ctx context.Context, key, version string, size int, digest string) ([]byte, error) {
	if key == "" || version == "" || version == "null" || size <= 0 {
		return nil, ErrIntegrity
	}
	resp, err := s.do(ctx, http.MethodGet, key, url.Values{"versionId": {version}}, nil, 0)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if denied(resp) {
		return nil, ErrAccess
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("对象存储未确认制品读取")
	}
	if resp.Header.Get("X-Amz-Version-Id") != version || resp.ContentLength != int64(size) {
		return nil, ErrIntegrity
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(resp.Body, data); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != digest {
		return nil, ErrIntegrity
	}
	return data, nil
}
