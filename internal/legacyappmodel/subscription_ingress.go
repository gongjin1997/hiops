package legacyappmodel

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

const OrderPath = "/liveops/opsAppDeploy/{service}/subcribe"

var stableSubscriptionAttributes = []string{
	"subscription_id", "subscriptionId", "sub_subscription_id", "subSubscriptionId", "subscribe_project_id",
	"service_project_id", "project_id", "projectId", "enterprise_id", "region", "order_id", "goods_id",
}

func (s service) receiveSubscription(r *http.Request, in document) (reply, error) {
	name := r.PathValue("service")
	if !groupKey.MatchString(name) || len(name) > 255 {
		return reply{}, modelError("订购服务标识无效")
	}
	orders := in.objects("data")
	if len(orders) != 1 {
		return reply{}, modelError("每次请求须提供一条订购数据")
	}
	order := orders[0]
	attrs, _ := order["attributes"].(map[string]any)
	attributes := document(attrs)
	subscription := fieldAlias(attributes, "subscription_id", "subscriptionId")
	subID := fieldAlias(attributes, "sub_subscription_id", "subSubscriptionId")
	project := fieldAlias(attributes, "project_id", "projectId")
	if project == "" {
		project = fieldAlias(attributes, "subscribe_project_id", "subscribeProjectId")
	}
	if !groupKey.MatchString(subscription) || !groupKey.MatchString(subID) || !groupKey.MatchString(project) ||
		len(subscription) > 255 || len(subID) > 255 || len(project) > 255 || order.string("type") == "" {
		return reply{}, modelError("订购数据缺少订购类型、项目或订购标识")
	}
	usesProvider := s.provider != nil && s.provider.dispatch != nil
	private, _ := attrs["private_attrs"].(map[string]any)
	if private == nil {
		private, _ = attrs["privateAttrs"].(map[string]any)
	}
	if raw := document(private).string("configs"); raw != "" {
		return s.receiveV2Subscription(r, name, order, attributes, subscription, subID, project, raw)
	}
	ctx, app, actor := r.Context(), appID(r), r.Header.Get("userid")
	if designated := fieldAlias(attributes, "service_project_id", "serviceProjectId"); designated != "" && designated != app {
		return reply{}, modelError("订购应用与当前应用不一致")
	}
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()

	var payload []byte
	err = tx.QueryRowContext(ctx, `SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND payload->>'appId'=$2
 AND payload->>'service'=$3 AND (payload->>'subscribeType' IS NULL) ORDER BY seq LIMIT 1`, subscribeConfigFamily, app, name).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return reply{}, modelError("服务订购未配置")
	}
	if err != nil {
		return reply{}, err
	}
	config, err := decodeDocument(payload)
	if err != nil {
		return reply{}, err
	}
	template := config.string("amId")
	if _, err := findDocument(ctx, tx, modelFamily, template, "amId", app, true); errors.Is(err, sql.ErrNoRows) {
		return reply{}, modelError("订购模板不存在或不可访问")
	} else if err != nil {
		return reply{}, err
	}

	params, err := subscriptionParameters(attributes, document(private), config)
	if err != nil {
		return reply{}, err
	}
	sum := sha256.Sum256([]byte(app + "\x00" + subID))
	id := hex.EncodeToString(sum[:16])
	bytes, err := json.Marshal(order)
	if err != nil {
		return reply{}, err
	}
	digest := sha256.Sum256(bytes)
	signature := hex.EncodeToString(digest[:])
	record, err := findDocument(ctx, tx, subscriptionFamily, id, "id", app, false)
	existingDispatch := err == nil
	switch {
	case errors.Is(err, sql.ErrNoRows):
		var duplicate bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc WHERE family=$1
 AND payload->>'appId'=$2 AND (payload->>'subSubscriptionId'=$3 OR (payload->>'service'=$4
 AND payload->>'projectId'=$5 AND (payload->>'subscribeType' IS NULL)
 AND payload->>'status' IN('dispatching','running','success'))))`, subscriptionFamily, app, subID, name, project).Scan(&duplicate); err != nil {
			return reply{}, err
		}
		if duplicate {
			return reply{}, modelError("重复订购")
		}
		allowed := document{}
		for _, key := range stableSubscriptionAttributes {
			if value := attributes.string(key); value != "" {
				allowed[key] = value
			}
		}
		allowed["resource_hrns"] = publicSubscriptionResourceIDs(attributes)
		record = document{
			"id": id, "appId": app, "service": name, "type": order["type"], "attributes": allowed,
			"createdBy":      actor,
			"subscriptionId": subscription, "subSubscriptionId": subID, "projectId": project, "status": "dispatching",
			"pluginType": "saltstack", "receiveTime": time.Now().Format(timeFormat), "requestDigest": signature, "amId": template,
		}
		preserveSubscriptionIdentity(r, record)
		if err = saveDocument(ctx, tx, subscriptionFamily, id, record); err != nil {
			return reply{}, err
		}
	case err != nil:
		return reply{}, err
	default:
		if record.string("requestDigest") != signature || record.string("service") != name || record.string("amId") != template {
			return reply{}, modelError("重复订购请求与原请求不一致")
		}
		if record.string("status") == "running" || record.string("status") == "success" {
			if err = tx.Commit(); err != nil {
				return reply{}, err
			}
			if record.string("executor") == "local-control" && record.string("status") == "success" {
				s.reportCompletedLocalSubscription(r, id)
			}
			return reply{Code: "200", Message: "订购接收成功"}, nil
		}
		if record.string("status") != "dispatching" {
			return reply{}, modelError("重复订购")
		}
	}
	if !usesProvider {
		// A record staged for a provider must be reconciled there, even if
		// the integration is later disabled.
		if record.string("executor") == "provider" || record.string("executor") == "" && existingDispatch {
			return reply{}, modelError("已有订购派发待确认，请恢复原执行提供方")
		}
		input := make(map[string]document, len(params))
		for _, param := range params {
			input[param.string("key")] = param
		}
		args := document{
			"jobName": "订购-" + subID, "timeOut": "1500", "regions": "global",
			"subscribeId": subscription, "subSubscribeId": subID,
		}
		plan, err := s.submitDeploymentModel(modelDeploymentContext(r), tx, app, actor, OrderPath, template, args, input)
		if err != nil {
			return reply{}, err
		}
		status := plan.job.string("status")
		if status == "" {
			status = "success"
		} else if !terminalJob(status) {
			status = "running"
		}
		record["status"], record["jobId"], record["executor"] = status, plan.job["jobId"], "local-control"
		record["updateTime"] = time.Now().Format(timeFormat)
		if err = saveDocument(ctx, tx, subscriptionFamily, id, record); err != nil {
			return reply{}, err
		}
		if err = tx.Commit(); err != nil {
			return reply{}, err
		}
		s.record(r, "subscription.receive", id)
		if status == "success" {
			s.reportCompletedLocalSubscription(r, id)
		}
		return reply{Code: "200", Message: "订购接收成功"}, nil
	}
	if record.string("executor") != "provider" {
		record["executor"] = "provider"
		if err = saveDocument(ctx, tx, subscriptionFamily, id, record); err != nil {
			return reply{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return reply{}, err
	}
	result, err := s.provider.post(ctx, s.provider.dispatch, "subscription-"+id, app, actor, document{
		"action": "subscribe", "service": name, "amId": template, "subscribeId": subscription,
		"subSubscribeId": subID, "inputParams": params, "projectId": project, "pluginType": "saltstack",
	})
	if err != nil {
		return reply{}, err
	}
	jobID := result.string("jobId")
	if jobID == "" {
		if data, ok := result["data"].(map[string]any); ok {
			jobID = document(data).string("jobId")
		}
	}
	if jobID == "" {
		return reply{}, modelError("订购执行提供方未返回作业标识")
	}
	_, err = s.db.ExecContext(ctx, `UPDATE liveops_deployment_doc SET payload=payload ||
 jsonb_build_object('status','running','jobId',$4::text,'updateTime',$5::text)
 WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload->>'status'='dispatching'`, subscriptionFamily, id, app, jobID, time.Now().Format(timeFormat))
	if err != nil {
		return reply{}, err
	}
	s.record(r, "subscription.receive", id)
	return reply{Code: "200", Message: "订购接收成功"}, nil
}

func fieldAlias(doc document, first, second string) string {
	if value := doc.string(first); value != "" {
		return value
	}
	return doc.string(second)
}

func subscriptionParameters(attributes, private, config document) ([]document, error) {
	params := make([]document, 0)
	rules := config.objects("params")
	if len(rules) == 0 {
		return params, nil
	}
	enterprise := fieldAlias(attributes, "enterprise_id", "enterpriseId")
	switch enterprise {
	case "", "88888888888888888888888888888888", "11111111111111111111111111111111":
		return nil, modelError("企业标识无效或不允许订购")
	}
	if private == nil {
		private = document{}
	}
	private["enterprise_id"] = enterprise
	for _, rule := range rules {
		key := rule.string("key")
		value := fieldAlias(private, key, rule.string("alia"))
		if strings.TrimSpace(value) == "" && rule["require"] == true {
			return nil, modelError("订购缺少必填参数:" + rule.string("name") + "[" + key + "]")
		}
		params = append(params, document{"key": key, "value": value, "type": "string"})
	}
	return params, nil
}
