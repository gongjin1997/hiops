package legacyappmodel

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
)

func (s service) hasSubscriptionReport() bool {
	return s.provider != nil && (s.provider.report != nil || s.hasOriginalSubscriptionReport())
}

func subscriptionOutcome(state string) (status, details string) {
	if state == "success" {
		return "1", "订购成功"
	}
	return "2", "订购失败"
}

func (s service) hasOriginalSubscriptionReport() bool {
	return s.provider != nil && s.provider.cloudRuntime != nil && s.provider.cloudRuntime.subscriptionReport != nil
}

func (s service) reportOriginalSubscription(ctx context.Context, app, order, key string, attributes, body document) error {
	project := fieldAlias(attributes, "service_project_id", "serviceProjectId")
	if project == "" {
		project = app
	}
	if !validCloudComputeID(project) {
		return modelError("订购结果缺少有效的服务项目")
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT id,payload FROM liveops_deployment_doc WHERE family=$1 AND payload->>'appId'=$2"+
			" AND payload->>'project'=$3 LIMIT 2", cloudAccountFamily, app, project)
	if err != nil {
		return err
	}
	accounts, err := readDocuments(rows, "id")
	if err != nil {
		return err
	}
	if len(accounts) != 1 {
		return modelError("当前应用没有唯一匹配服务项目的回传云连接")
	}
	token, err := s.cloudTokenForAccount(ctx, app, accounts[0])
	if err != nil {
		return err
	}
	cloud := s.provider.cloudRuntime
	target := cloud.subscriptionReport.JoinPath(order, "result")
	wire, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(wire))
	if err != nil {
		return modelError("原订购回传请求无效")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", token)
	req.Header.Set("Idempotency-Key", key)
	res, err := cloud.client.Do(req)
	if err != nil {
		return modelError("没有收到原提供方的订购结果回执")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusNoContent {
		return modelError("原提供方拒绝订购结果")
	}
	payload, err := io.ReadAll(io.LimitReader(res.Body, (256<<10)+1))
	if err != nil || len(payload) > 256<<10 {
		return modelError("原提供方订购结果回执无效")
	}
	if len(bytes.TrimSpace(payload)) > 0 {
		response, err := decodeDocument(payload)
		if err != nil || response == nil {
			return modelError("原提供方订购结果回执无效")
		}
		if code := response.string("code"); code != "" && code != "200" && code != "204" || response.string("success") == "false" || response["errors"] != nil {
			return modelError("原提供方拒绝订购结果")
		}
	}
	return nil
}

func publicSubscriptionResourceIDs(attributes document) []string {
	values, _ := attributes["resource_hrns"].([]any)
	if values == nil {
		values, _ = attributes["resourceHrns"].([]any)
	}
	if len(values) > 1000 {
		return nil
	}
	ids := make([]string, 0, len(values))
	for _, v := range values {
		if id, ok := v.(string); ok && len(id) > 0 && len(id) <= 4096 {
			ids = append(ids, id)
		}
	}
	return ids
}

// Local jobs already have a durable deployment outcome when ingress returns.
func (s service) reportCompletedLocalSubscription(r *http.Request, id string) {
	if s.hasSubscriptionReport() {
		_, _ = s.publishSubscriptionStatus(r, id, "1", "订购成功")
	}
}

func (s service) reportTerminalDeployment(r *http.Request, job document) {
	subID := job.string("subSubscribeId")
	jobID := fieldAlias(job, "jobId", "id")
	if !s.hasSubscriptionReport() || subID == "" || jobID == "" || !terminalJob(job.string("status")) || job.string("stopScope") == "scheduler" {
		return
	}
	status, details := subscriptionOutcome(job.string("status"))
	var id string
	err := s.db.QueryRowContext(r.Context(),
		"SELECT id FROM liveops_deployment_doc WHERE family=$1 AND payload->>'appId'=$2"+
			" AND payload->>'subSubscriptionId'=$3 AND payload->>'jobId'=$4 AND payload->>'status'='running'",
		subscriptionFamily, appID(r), subID, jobID).Scan(&id)
	if err != nil {
		return
	}
	_, _ = s.publishSubscriptionStatus(r, id, status, details)
}
