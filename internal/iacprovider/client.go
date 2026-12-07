// Package iacprovider calls the infrastructure service registered for an
// environment. The browser only supplies business identifiers to its handlers.
package iacprovider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strings"
	"time"
)

type Client struct {
	endpoint             url.URL
	token, appID, tenant string
	http                 *http.Client
}

var ErrNotConfigured = errors.New("环境尚未登记 IaC 提供方")

func New(endpoint, token string) (*Client, error) {
	if endpoint == "" {
		if token != "" {
			return nil, errors.New("IaC 提供方地址不能为空")
		}
		return nil, nil
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || u.Scheme != "https" && u.Scheme != "http" || strings.ContainsAny(token, "\r\n") {
		return nil, errors.New("IaC 提供方连接配置无效")
	}
	if u.Scheme == "http" && token != "" {
		ip, _ := netip.ParseAddr(u.Hostname())
		if u.Hostname() != "localhost" && !ip.IsLoopback() && !ip.IsPrivate() {
			return nil, errors.New("该 IaC 提供方凭据需要 HTTPS 连接")
		}
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return &Client{endpoint: *u, token: token, http: &http.Client{Timeout: 25 * time.Second, Transport: &http.Transport{DialContext: (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext, IdleConnTimeout: 45 * time.Second, MaxIdleConnsPerHost: 6}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}
func (c *Client) WithScope(app, tenant string) *Client {
	if c == nil {
		return nil
	}
	scoped := *c
	scoped.appID = app
	scoped.tenant = tenant
	return &scoped
}

type connection struct{ Endpoint, Token, AppID, Tenant string }

// DecodeEnvironments resolves each credential exclusively for its own native
// environment. The installed environment's single connection is handled by New.
func DecodeEnvironments(raw string) (map[string]*Client, error) {
	if raw == "" {
		return nil, nil
	}
	var entries map[string]connection
	d := json.NewDecoder(strings.NewReader(raw))
	d.DisallowUnknownFields()
	var extra any
	if d.Decode(&entries) != nil || entries == nil || d.Decode(&extra) != io.EOF {
		return nil, errors.New("IaC 环境连接须为有效 JSON 对象")
	}
	result := make(map[string]*Client, len(entries))
	for env, v := range entries {
		if strings.TrimSpace(env) == "" {
			return nil, errors.New("IaC 环境标识不能为空")
		}
		cl, err := New(v.Endpoint, v.Token)
		if err != nil {
			return nil, err
		}
		if cl == nil {
			return nil, ErrNotConfigured
		}
		result[env] = cl.WithScope(v.AppID, v.Tenant)
	}
	return result, nil
}
func (c *Client) Do(ctx context.Context, method, relativePath string, query url.Values, body any) (map[string]any, error) {
	if c == nil {
		return nil, ErrNotConfigured
	}
	if !strings.HasPrefix(relativePath, "/") || strings.HasPrefix(relativePath, "//") || path.Clean(relativePath) != relativePath || strings.ContainsAny(relativePath, "?#%\\") {
		return nil, errors.New("IaC 提供方操作路径无效")
	}
	u := c.endpoint
	u.Path += relativePath
	q := url.Values{}
	for name, vs := range query {
		for _, v := range vs {
			q.Add(name, v)
		}
	}
	if c.appID != "" {
		q.Set("appid", c.appID)
	}
	if c.tenant != "" {
		q.Set("TENANTSPACEID", c.tenant)
	}
	u.RawQuery = q.Encode()
	var input io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, errors.New("IaC 请求内容无效")
		}
		input = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), input)
	if err != nil {
		return nil, errors.New("IaC 请求无效")
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	res, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("IaC 提供方无法连接")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, fmt.Errorf("IaC 提供方返回 HTTP %d", res.StatusCode)
	}
	const limit = 16 << 20
	raw, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(raw) > limit {
		return nil, errors.New("IaC 提供方响应读取失败或超过容量")
	}
	var out map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var extra any
	if dec.Decode(&out) != nil || out == nil || dec.Decode(&extra) != io.EOF {
		return nil, errors.New("IaC 提供方响应格式无效")
	}
	return out, nil
}
