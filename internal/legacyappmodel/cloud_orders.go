package legacyappmodel

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func (s service) createLegacyOrder(r *http.Request, in document) (reply, error) {
	ctx, app, actor := r.Context(), appID(r), r.Header.Get("userid")
	orderID, project := in.string("orderId"), in.string("serviceProjectId")
	kind, enterprise := in.string("type"), in.string("enterpriseAccount")
	if app == "" || actor == "" || project != app || kind == "" || enterprise == "" {
		return reply{}, modelError("请指定当前应用服务项目、服务类型与企业账号")
	}
	provider := in.string("cloudProvider")
	requestKey := r.Header.Get("Idempotency-Key")
	for _, field := range []string{orderID, project, kind, enterprise, provider, requestKey} {
		if strings.TrimSpace(field) != field || len(field) > 255 || strings.ContainsAny(field, "\r\n\x00") {
			return reply{}, modelError("开通服务订单参数无效")
		}
	}
	if s.provider == nil || s.provider.cloudRuntime == nil {
		return reply{}, modelError("未配置开通服务订单提供方")
	}
	cloud := s.provider.cloudRuntime
	if provider == "" {
		provider = cloud.catalog.DefaultCloud
	}
	if cloud.catalog.OrderCreateKey == "" || cloud.catalog.OrderAccountID == "" || provider == "" {
		return reply{}, modelError("未配置开通服务 Runtime 操作、云连接账号或云提供方")
	}
	snapshot := document{
		"appId": app, "createBy": actor, "type": kind, "enterpriseAccount": enterprise,
		"bundleId": project, "serviceProjectId": project, "orderId": orderID, "cloudProvider": provider,
		"resourceType": "ec2instance", "details": "LiveOps open service api create!",
		"createTime": time.Now().Format(timeFormat), "status": "dispatching",
	}
	identity := orderID
	if identity == "" {
		if requestKey == "" {
			requestKey = uuid()
		}
		identity = "\x00" + requestKey
		delete(snapshot, "orderId")
	}
	hash := sha256.Sum256([]byte(app + "\x00" + identity))
	id := "cloud-order-" + hex.EncodeToString(hash[:])
	snapshot["dataId"] = id

	order, account, err := s.reserveLegacyOrder(ctx, app, snapshot)
	if err != nil {
		return reply{}, err
	}
	if order != nil {
		return reply{Code: "200", Data: publicLegacyOrder(order)}, nil
	}
	status := "failed"
	token, err := s.cloudTokenForAccount(ctx, app, account)
	if err == nil {
		status, err = cloud.requestLegacyOrder(ctx, snapshot, token)
	}
	snapshot["status"] = status
	// Persist the dispatch outcome even if the caller closed its connection.
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer cancel()
	raw, persistErr := json.Marshal(snapshot)
	if persistErr != nil {
		return reply{}, persistErr
	}
	saved, persistErr := s.db.ExecContext(finishCtx, `
UPDATE liveops_deployment_doc SET payload=$4 WHERE family=$1 AND id=$2
 AND payload->>'appId'=$3 AND payload->>'status'='dispatching'`, legacyOrderFamily, id, app, raw)
	if persistErr != nil {
		return reply{}, persistErr
	}
	updated, persistErr := saved.RowsAffected()
	if persistErr != nil {
		return reply{}, persistErr
	}
	if updated != 1 {
		return reply{}, modelError("订单状态已变化，请查询实际处理结果")
	}
	s.record(r, "openservice.order."+status, id)
	if err != nil {
		return reply{}, err
	}
	return reply{Code: "200", Data: publicLegacyOrder(snapshot)}, nil
}

func (s service) reserveLegacyOrder(ctx context.Context, app string, order document) (document, document, error) {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `
SELECT id,payload FROM liveops_deployment_doc WHERE family=$1
 AND (($2<>'' AND payload->>'orderId'=$2) OR id=$4)
 AND coalesce(nullif(payload->>'appId',''),payload->>'serviceProjectId')=$3 LIMIT 2`, legacyOrderFamily, order.string("orderId"), app, order.string("dataId"))
	if err != nil {
		return nil, nil, err
	}
	existing, err := readDocuments(rows, "dataId")
	if err != nil {
		return nil, nil, err
	}
	if len(existing) > 0 {
		current := existing[0]
		if len(existing) != 1 || current.string("type") != order.string("type") ||
			current.string("enterpriseAccount") != order.string("enterpriseAccount") ||
			current.string("cloudProvider") != order.string("cloudProvider") || current.string("serviceProjectId") != order.string("serviceProjectId") {
			return nil, nil, modelError("订单号已用于其他请求")
		}
		if current.string("subId") != "" && current.string("subScriptionId") != "" {
			return current, nil, tx.Commit()
		}
		return nil, nil, modelError("该订单已登记，需核对提供方处理状态")
	}
	accountID := s.provider.cloudRuntime.catalog.OrderAccountID
	account, err := findDocument(ctx, tx, cloudAccountFamily, accountID, "id", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, modelError("当前应用没有已登记的开通服务云连接账号")
	}
	if err != nil {
		return nil, nil, err
	}
	machine, err := readLegacyOrderMachine(ctx, tx, app, order.string("type"), order.string("enterpriseAccount"))
	if err != nil {
		return nil, nil, err
	}
	count, err := strconv.ParseInt(fieldAlias(machine, "machineNum", "number"), 10, 32)
	region, az := machine.string("region"), fieldAlias(machine, "availability_zone", "availabilityZone")
	if az == "" {
		az = machine.string("azone")
	}
	if err != nil || count < 1 || region == "" || az == "" {
		return nil, nil, modelError("服务模板的区域、可用区或资源数量无效")
	}
	order["region"], order["azone"], order["resourceNum"] = region, az, count
	order["privateAttrs"] = privateOrderMachineAttrs(machine)
	if err := saveDocument(ctx, tx, legacyOrderFamily, order.string("dataId"), order); err != nil {
		return nil, nil, err
	}
	return nil, account, tx.Commit()
}

func readLegacyOrderMachine(ctx context.Context, tx *sql.Tx, app, kind, enterprise string) (document, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT id,payload FROM liveops_deployment_doc WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'serverName'=$3
 AND coalesce(payload#>>'{accountInfo,0,name}',payload#>>'{accountInfo,0,accountName}')=$4 LIMIT 2`, openServiceFamily, app, kind, enterprise)
	if err != nil {
		return nil, err
	}
	models, err := readDocuments(rows, "modeId")
	if err != nil {
		return nil, err
	}
	if len(models) != 1 {
		return nil, modelError("没有唯一匹配当前企业账号的开通服务模板")
	}
	machine := objectField(models[0], "machineInfo")
	if profile := objectField(machine, "value"); profile != nil {
		machine = profile
	}
	return machine, nil
}

func privateOrderMachineAttrs(machine document) document {
	result := document{}
	for key, value := range machine {
		switch strings.ToLower(key) {
		case "properties", "secret", "password", "token", "sealedsecret", "authorization", "access_token", "securitycode", "security_code":
			continue
		}
		result[key] = cleanMachineValue(value)
	}
	return result
}

func cleanMachineValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return privateOrderMachineAttrs(document(typed))
	case []any:
		arr := make([]any, 0, len(typed))
		for _, item := range typed {
			arr = append(arr, cleanMachineValue(item))
		}
		return arr
	default:
		return typed
	}
}

func (c *CloudRuntime) requestLegacyOrder(ctx context.Context, order document, token string) (string, error) {
	attributes := document{
		"_bundle_id": order["bundleId"], "_cloud_provider": order["cloudProvider"],
		"_region": order["region"], "_az": order["azone"], "_service_project_id": order["serviceProjectId"],
		"_resource_type": order["resourceType"], "private_attrs": order["privateAttrs"], "_numbers": order["resourceNum"],
	}
	if number := order.string("orderId"); number != "" {
		attributes["_order_id"] = number
	}
	wire, err := json.Marshal(document{"data": []document{{"type": "open service " + order.string("type"), "attributes": attributes}}})
	if err != nil {
		return "failed", modelError("开通服务订单编码失败")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(wire))
	if err != nil {
		return "failed", modelError("开通服务订单请求无效")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json;charset=utf-8;version=2")
	req.Header.Set("Authorization", token)
	req.Header.Set("appid", order.string("appId"))
	req.Header.Set("userid", order.string("createBy"))
	req.Header.Set("appkey", c.catalog.OrderCreateKey)
	res, err := c.client.Do(req)
	if err != nil {
		return "unconfirmed", modelError("开通服务提供方未确认订单，请先核对处理状态")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "unconfirmed", modelError("开通服务提供方未确认订单，请先核对处理状态")
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 {
		return "unconfirmed", modelError("开通服务提供方回执不可读取，请先核对处理状态")
	}
	message, err := decodeDocument(raw)
	if err != nil || message == nil {
		return "unconfirmed", modelError("开通服务提供方回执无效，请先核对处理状态")
	}
	if message.string("code") != "200" && message.string("code") != "" {
		return "failed", modelError("开通服务提供方拒绝创建订单")
	}
	data := objectField(message, "data")
	if data == nil {
		data = message
	}
	receipts := data.objects("data")
	if len(receipts) != 1 {
		return "unconfirmed", modelError("开通服务提供方回执未包含订单标识")
	}
	receipt := objectField(receipts[0], "attributes")
	sub, root := receipt.string("sub_subscription_id"), receipt.string("subscription_id")
	if !validCloudComputeID(sub) || !validCloudComputeID(root) {
		return "unconfirmed", modelError("开通服务提供方回执未包含订单标识")
	}
	hrns, err := resourceSubscriptionHRNs(receipt["resource_hrns"])
	if err != nil {
		return "unconfirmed", modelError("开通服务提供方资源回执无效，请先核对处理状态")
	}
	order["subId"], order["subScriptionId"], order["resourceHrns"] = sub, root, hrns
	return "accepted", nil
}

func publicLegacyOrder(row document) document {
	result := make(document, len(row))
	for key, value := range row {
		switch key {
		case "privateAttrs", "private_attrs", "secret", "securityCode", "security_code", "token":
			continue
		}
		result[key] = value
	}
	return result
}
