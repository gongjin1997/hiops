package platform

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"liveops/internal/iacprovider"
)

// EngineeringHistoryConfig binds the original read-only AppDeploy status
// operations to a server-managed address and environment.
type EngineeringHistoryConfig struct {
	Endpoint string `json:"endpoint"`
	AppID    string `json:"appId"`
	UserID   string `json:"userId"`
	ModelKey string `json:"modelKey"`
	GroupKey string `json:"groupKey"`
}

func DecodeEngineeringHistory(value string) (map[string]EngineeringHistoryConfig, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	var environments map[string]EngineeringHistoryConfig
	decoder := json.NewDecoder(strings.NewReader(value))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&environments) != nil || decoder.Decode(new(any)) != io.EOF || environments == nil {
		return nil, errors.New("无效的旧作业状态提供方配置")
	}
	for id, config := range environments {
		u, err := url.Parse(config.Endpoint)
		if err != nil || id == "" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
			(u.Scheme != "https" && !(u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback())) ||
			!validReleaseText(config.AppID, 256) || !validReleaseText(config.UserID, 256) ||
			!validReleaseText(config.ModelKey, 512) || !validReleaseText(config.GroupKey, 512) {
			return nil, errors.New("旧作业状态提供方需要固定 HTTPS 地址和服务器端身份")
		}
	}
	return environments, nil
}

var engineeringHistoryClient = http.Client{
	Timeout:       8 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type legacyEngineeringStatus struct {
	state, message, result string
	continueNext           bool
	observationSkipped     bool
	startup                portalInput
	retryAfter             int64
}

func (c EngineeringHistoryConfig) read(ctx context.Context, app, id string, group bool) (legacyEngineeringStatus, error) {
	input, key := portalInput{"jobId": id}, c.ModelKey
	idKey := "jobId"
	if group {
		input, key = portalInput{"id": id, "pageNum": 1, "pageSize": 10}, c.GroupKey
		idKey = "id"
	}
	data, err := json.Marshal(input)
	if err != nil {
		return legacyEngineeringStatus{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Endpoint, bytes.NewReader(data))
	if err != nil {
		return legacyEngineeringStatus{}, errors.New("旧作业状态地址无效")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("appid", c.AppID)
	req.Header.Set("userid", c.UserID)
	req.Header.Set("appKey", key)
	req.Header.Set("Ops-Appid", app)
	resp, err := engineeringHistoryClient.Do(req)
	if err != nil {
		return legacyEngineeringStatus{}, errors.New("无法查询旧作业状态")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return legacyEngineeringStatus{}, errors.New("旧作业状态查询未成功")
	}
	const limit = 2 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	var response portalInput
	if err != nil || len(raw) > limit || json.Unmarshal(raw, &response) != nil || portalText(response, "code") != "200" {
		return legacyEngineeringStatus{}, errors.New("旧作业状态回执无效")
	}
	if response["data"] == nil {
		return legacyEngineeringStatus{state: "run", message: "应用部署查询无返回结果"}, nil
	}
	rows, ok := response["data"].([]any)
	if !ok {
		return legacyEngineeringStatus{}, errors.New("旧作业状态回执格式错误")
	}
	if len(rows) == 0 {
		return legacyEngineeringStatus{state: "run", message: "应用部署查询无返回结果"}, nil
	}
	item, ok := rows[0].(map[string]any)
	if !ok || item == nil {
		return legacyEngineeringStatus{}, errors.New("旧作业状态回执缺少作业")
	}
	if actual := historicalText(item, idKey); actual != "" && actual != id {
		return legacyEngineeringStatus{}, errors.New("旧作业状态回执与登记作业不一致")
	}
	if actual := historicalText(item, "appId", "appid"); actual != "" && actual != app {
		return legacyEngineeringStatus{}, errors.New("旧作业状态回执与登记应用不一致")
	}
	status := portalText(item, "status")
	state, message := "fail", "旧作业执行失败"
	switch strings.ToLower(status) {
	case "success":
		state, message = "success", "旧作业执行成功"
	case "running", "create", "start":
		state, message = "run", "旧作业仍在执行"
	}
	// Preserve the original result structure without
	// redistributing raw provider records or credentials.
	result, err := json.Marshal(portalInput{"code": 200, "status": state, "data": []portalInput{{idKey: id, "status": status}}})
	if err != nil {
		return legacyEngineeringStatus{}, err
	}
	return legacyEngineeringStatus{state: state, message: message, result: string(result)}, nil
}

func (s *Server) historicalEngineeringStatus(ctx context.Context, tx *sql.Tx, receipt portalInput) (legacyEngineeringStatus, error) {
	provider := portalText(receipt, "provider")
	if provider == "iac" {
		return s.readHistoricalIaCStatus(ctx, receipt)
	}
	if provider == "checks" {
		results, _ := receipt["checks"].([]any)
		pending := false
		for _, raw := range results {
			check, _ := raw.(map[string]any)
			status, err := s.historicalEngineeringStatus(ctx, tx, check)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return legacyEngineeringStatus{}, err
			}
			if status.state == "fail" || status.state == "cancel" {
				return status, nil
			}
			pending = pending || errors.Is(err, sql.ErrNoRows) || status.state == "run"
		}
		if pending {
			return legacyEngineeringStatus{state: "run", message: "等待检查任务完成"}, nil
		}
		return legacyEngineeringStatus{state: "success", message: "全部检查已完成"}, nil
	}

	state, message, err := s.engineeringReceipt(ctx, tx, receipt)
	if !errors.Is(err, sql.ErrNoRows) || provider != "appDeploy" && provider != "appDeployGroup" {
		return legacyEngineeringStatus{state: state, message: message}, err
	}
	config, configured := s.options.EngineeringHistory[s.legacyProject()]
	if !configured {
		return legacyEngineeringStatus{}, sql.ErrNoRows
	}
	group := provider == "appDeployGroup"
	app, id := portalText(receipt, "appId"), portalText(receipt, "jobId")
	if app == "" {
		app = s.legacyAppID()
	}
	family := "dp_appmodel_job_t"
	if group {
		family = "dp_appmodelgroupjob_t"
	}
	var exists bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc WHERE family=$1 AND id=$2)", family, id).Scan(&exists); err != nil {
		return legacyEngineeringStatus{}, err
	}
	if exists {
		return legacyEngineeringStatus{}, policyError("旧作业属于其他应用")
	}
	return config.read(ctx, app, id, group)
}

func (s *Server) readHistoricalIaCStatus(ctx context.Context, receipt portalInput) (legacyEngineeringStatus, error) {
	client := s.options.IaCProvider
	if client == nil {
		return legacyEngineeringStatus{state: "run", message: "当前环境未配置 IaC 回执提供方"}, nil
	}
	id := portalText(receipt, "stackId")
	data, err := client.Do(ctx, "GET", "/rest/v1/stack/eaas/info", url.Values{"id": {id}, "detail": {"true"}}, nil)
	if err != nil {
		return legacyEngineeringStatus{}, err
	}
	if !acceptedEngineeringResponse(data) {
		return legacyEngineeringStatus{}, errors.New("IaC 提供方未返回有效回执")
	}
	body := mapField(data, "data")
	if len(body) == 0 {
		return legacyEngineeringStatus{state: "run", message: "资源栈回执尚未生成"}, nil
	}
	if actual := historicalText(body, "id", "stackId"); actual != "" && actual != id {
		return legacyEngineeringStatus{}, errors.New("IaC 回执与登记资源栈不一致")
	}
	updateTime := engineeringInt(body["updateTime"])
	if previous := engineeringInt(receipt["previousUpdate"]); previous > 0 && updateTime <= previous {
		return legacyEngineeringStatus{state: "run", message: "等待本次资源栈回执"}, nil
	}
	wireStatus := portalText(body, "status")
	status := legacyEngineeringStatus{state: "fail", message: "旧资源栈执行失败"}
	switch strings.ToUpper(wireStatus) {
	case "SUCCESS":
		status.state, status.message = "success", "旧资源栈执行成功"
	case "INIT", "RUNNING", "UPDATING":
		status.state, status.message = "run", "旧资源栈仍在执行"
	}
	percentage := historicalIaCPercentage(ctx, client, id)
	switch strings.ToUpper(wireStatus) {
	case "FAIL", "FAILED", "ERROR", "FAILURE":
		if percentage >= 90 {
			status.continueNext = true
			status.message = "旧资源栈执行失败，已达到原续跑阈值"
		}
	}
	summary := portalInput{"id": id, "status": wireStatus}
	if updateTime > 0 {
		summary["updateTime"] = updateTime
	}
	result, err := json.Marshal(portalInput{"status": status.state, "successPercentage": percentage, "data": summary})
	if err != nil {
		return legacyEngineeringStatus{}, err
	}
	status.result = string(result)
	return status, nil
}

func historicalIaCPercentage(ctx context.Context, client *iacprovider.Client, id string) int64 {
	result, err := client.Do(ctx, "GET", "/rest/console/v1/stack/progress", url.Values{"id": {id}}, nil)
	if err != nil || !acceptedEngineeringResponse(result) {
		return 0
	}
	summary := mapField(result, "data")
	total, success := engineeringInt(summary["totalNum"]), engineeringInt(summary["SUCCESS"])
	if total <= 0 || total > math.MaxInt32 || success <= 0 || success > total {
		return 0
	}
	return success * 100 / total
}
