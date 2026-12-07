package gaiaprovider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// HostReader calls the published read-only CMDB host perception API.
type HostReader struct {
	URL    string `json:"url"`
	AppKey string `json:"appKey"`
	HWID   string `json:"hwId"`
	HWKey  string `json:"hwKey"`
}

// DecodeHostEnvironments binds complete read-only connections to exact
// environment IDs supplied by the server's operator.
func DecodeHostEnvironments(raw string) (map[string]HostReader, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var providers map[string]HostReader
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&providers) != nil || providers == nil || decoder.Decode(new(any)) != io.EOF {
		return nil, errors.New("Gaia 主机感知多环境配置须为 JSON 对象")
	}
	for environment, provider := range providers {
		if environment == "" || strings.TrimSpace(environment) != environment || !provider.Available() {
			return nil, errors.New("Gaia 主机感知连接需要准确的环境编号与完整配置")
		}
		if err := provider.Validate(); err != nil {
			return nil, err
		}
	}
	return providers, nil
}

func (p HostReader) Available() bool {
	return p.URL != "" || p.AppKey != "" || p.HWID != "" || p.HWKey != ""
}

func (p HostReader) endpoint() (*url.URL, error) {
	u, err := url.Parse(p.URL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" ||
		strings.TrimSpace(p.AppKey) == "" || strings.TrimSpace(p.HWID) == "" || strings.TrimSpace(p.HWKey) == "" ||
		strings.ContainsAny(p.AppKey+p.HWID+p.HWKey, "\r\n\x00") {
		return nil, errors.New("Gaia 主机感知接口及凭据须完整配置")
	}
	addr := net.ParseIP(u.Hostname())
	if u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || addr.IsLoopback())) {
		return nil, errors.New("Gaia 主机感知需要 HTTPS 或本机 HTTP")
	}
	return u, nil
}

func (p HostReader) Validate() error {
	if !p.Available() {
		return nil
	}
	_, err := p.endpoint()
	return err
}

func (p HostReader) Lookup(ctx context.Context, app, actor, host string) (map[string]any, error) {
	endpoint, err := p.endpoint()
	if err != nil {
		return nil, err
	}
	if app == "" || actor == "" || host == "" || len(host) > 253 || strings.ContainsAny(host, "\r\n\x00") {
		return nil, errors.New("Gaia 主机查找缺少本地应用、用户或主机")
	}
	message, err := json.Marshal(map[string]string{"hostname": host})
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(message))
	if err != nil {
		return nil, errors.New("无法构造 Gaia 主机感知请求")
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("appKey", p.AppKey)
	request.Header.Set("appid", app)
	request.Header.Set("userid", actor)
	request.Header.Set("X-HW-ID", p.HWID)
	request.Header.Set("X-HW-APPKEY", p.HWKey)
	client := &http.Client{
		Timeout:       8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, errors.New("Gaia 主机感知连接失败")
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return nil, errors.New("Gaia 主机感知请求被拒绝")
	}
	const maxResponse = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxResponse+1))
	if err != nil || len(raw) > maxResponse {
		return nil, errors.New("Gaia 主机感知响应不完整")
	}
	var envelope struct {
		Code json.Number `json:"code"`
		Data *struct {
			Hosts []map[string]any `json:"data"`
		} `json:"data"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err = decoder.Decode(&envelope); err != nil || decoder.Decode(new(json.RawMessage)) != io.EOF ||
		envelope.Code != "200" || envelope.Data == nil {
		return nil, errors.New("Gaia 主机感知响应请求失败或格式错误")
	}
	switch len(envelope.Data.Hosts) {
	case 0:
		return nil, nil
	case 1:
		row := envelope.Data.Hosts[0]
		if row != nil && (row["hostname"] == nil || row["hostname"] == host) {
			return row, nil
		}
	}
	return nil, errors.New("Gaia 主机感知响应与请求的主机不匹配")
}
