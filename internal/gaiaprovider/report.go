// Package gaiaprovider implements the published instant-report and result protocols.
package gaiaprovider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type Reports struct {
	CreateURL, DetailURL string
	Client               *http.Client
}

type historicalObservationFailure struct {
	message string
}

func (e *historicalObservationFailure) Error() string { return e.message }

// HistoricalObservationFailed reports errors covered by the historical startup
// exception path. The caller still has to establish provenance and permission.
func HistoricalObservationFailed(err error) bool {
	var failure *historicalObservationFailure
	return errors.As(err, &failure)
}

func (p Reports) Available() bool {
	return p.CreateURL != "" && p.DetailAvailable()
}

func (p Reports) DetailAvailable() bool {
	return strings.Contains(p.DetailURL, "{reportId}")
}
func (p Reports) post(ctx context.Context, endpoint string, body any, binding *ReportBinding) (map[string]any, error) {
	u, e := url.Parse(endpoint)
	if e != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return nil, errors.New("拨测接口未配置或无效")
	}
	ip := net.ParseIP(u.Hostname())
	if u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || ip.IsLoopback())) {
		return nil, errors.New("拨测接口需要 HTTPS 或本机 HTTP")
	}
	raw, e := json.Marshal(body)
	if e != nil {
		return nil, e
	}
	req, e := http.NewRequestWithContext(ctx, "POST", u.String(), bytes.NewReader(raw))
	if e != nil {
		return nil, errors.New("拨测地址无效")
	}
	req.Header.Set("Content-Type", "application/json")
	client := p.Client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	res, e := client.Do(req)
	if e != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var connection *net.OpError
		var timeout net.Error
		if errors.As(e, &connection) || (errors.As(e, &timeout) && timeout.Timeout()) || errors.Is(e, io.EOF) {
			return nil, &historicalObservationFailure{"拨测提供方连接失败"}
		}
		return nil, errors.New("拨测提供方连接失败")
	}
	defer res.Body.Close()
	missing := binding != nil && res.StatusCode == http.StatusNotFound
	unavailable := res.StatusCode >= 500 && res.StatusCode <= 599
	if !missing && !unavailable && (res.StatusCode < 200 || res.StatusCode >= 300) {
		return nil, fmt.Errorf("拨测提供方返回 HTTP %d", res.StatusCode)
	}
	if unavailable && binding == nil {
		return nil, &historicalObservationFailure{fmt.Sprintf("拨测提供方返回 HTTP %d", res.StatusCode)}
	}
	const limit = 2 << 20
	b, e := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if e != nil || len(b) > limit {
		return nil, errors.New("拨测响应过大或不完整")
	}
	var wire map[string]any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var extra any
	decoded := dec.Decode(&wire) == nil && wire != nil && dec.Decode(&extra) == io.EOF
	var data map[string]any
	if decoded {
		data, _ = wire["data"].(map[string]any)
		if binding != nil {
			if code := fmt.Sprint(wire["code"]); code == "401" || code == "403" {
				return nil, errors.New("拨测提供方拒绝了报告访问")
			}
			if err := binding.check(wire, data); err != nil {
				return nil, err
			}
		}
	}
	if missing {
		return nil, &historicalObservationFailure{"原拨测报告缺失（HTTP 404）"}
	}
	if unavailable {
		return nil, &historicalObservationFailure{fmt.Sprintf("拨测提供方返回 HTTP %d", res.StatusCode)}
	}
	if !decoded {
		return nil, errors.New("拨测响应格式错误")
	}
	if fmt.Sprint(wire["code"]) != "200" {
		return nil, errors.New("拨测接口业务请求失败")
	}
	if data == nil {
		if binding != nil && wire["data"] == nil {
			return nil, &historicalObservationFailure{"拨测报告解析失败：缺少 data"}
		}
		return nil, errors.New("拨测响应缺少业务数据")
	}
	return data, nil
}
func (p Reports) Create(ctx context.Context, app, name string, labels []string) (string, error) {
	if strings.TrimSpace(name) == "" || strings.TrimSpace(app) == "" {
		return "", errors.New("拨测应用及服务名不能为空")
	}
	task := map[string]any{"isAll": "1"}
	if len(labels) > 0 {
		task["labels"] = labels
	}
	data, e := p.post(ctx, p.CreateURL, map[string]any{"appid": app, "jobName": name + "即时验收报告", "jobType": "instant", "biaDialAtomicTaskReq": task, "biaDialSceneTaskReq": task}, nil)
	if e != nil {
		return "", e
	}
	if data["id"] == nil {
		return "", errors.New("拨测响应缺少任务 ID")
	}
	id := fmt.Sprint(data["id"])
	if strings.TrimSpace(id) == "" || len(id) > 256 {
		return "", errors.New("拨测响应缺少任务 ID")
	}
	return id, nil
}
func (p Reports) Detail(ctx context.Context, id string) (map[string]any, error) {
	if id == "" || !p.DetailAvailable() {
		return nil, errors.New("拨测结果地址或编号未配置")
	}
	return p.post(ctx, strings.ReplaceAll(p.DetailURL, "{reportId}", url.PathEscape(id)), map[string]any{}, nil)
}

type ReportBinding struct {
	ReportID  string
	AppID     string
	AccountID string
	TenantID  string
}

func (p Reports) BoundDetail(ctx context.Context, binding ReportBinding) (map[string]any, error) {
	if binding.ReportID == "" || !p.DetailAvailable() {
		return nil, errors.New("拨测结果地址或编号未配置")
	}
	return p.post(ctx, strings.ReplaceAll(p.DetailURL, "{reportId}", url.PathEscape(binding.ReportID)), map[string]any{}, &binding)
}

func (b ReportBinding) check(envelope, data map[string]any) error {
	for _, expected := range []struct {
		record map[string]any
		fields []string
		value  string
	}{
		{envelope, []string{"reportId"}, b.ReportID},
		{data, []string{"reportId", "id"}, b.ReportID},
		{envelope, []string{"appId", "appid"}, b.AppID},
		{data, []string{"appId", "appid"}, b.AppID},
		{envelope, []string{"accountId"}, b.AccountID},
		{data, []string{"accountId"}, b.AccountID},
		{envelope, []string{"tenantId"}, b.TenantID},
		{data, []string{"tenantId"}, b.TenantID},
	} {
		for _, field := range expected.fields {
			if observed := expected.record[field]; observed != nil && fmt.Sprint(observed) != expected.value {
				return errors.New("拨测回执身份与已登记报告不一致")
			}
		}
	}
	return nil
}
