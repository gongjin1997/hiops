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

const ec2RuntimeExecutor = "cloud-runtime"

var ec2FieldMapping = []struct{ document, wire string }{
	{"alias", "alias"}, {"imageVolumes", "image_volumes"}, {"volumes", "volumes"}, {"flavor", "flavor"},
	{"number", "number"}, {"imageId", "image_id"}, {"securityArea", "security_area"}, {"region", "region"},
	{"availabilityZone", "az"}, {"bizType", "biz_type"},
}

func (s service) createCloudEC2Task(r *http.Request, in document) (reply, error) {
	ctx := context.WithValue(r.Context(), standaloneComputeKey{}, true)
	task, err := s.provisionCloudEC2(ctx, appID(r), r.Header.Get("userid"), in)
	if task != nil {
		s.record(r, "cloud.ec2."+task.string("status"), task.string("id"))
	}
	if err != nil {
		return reply{}, err
	}
	return reply{Code: "200", Message: "start creating EC2", Data: document{"taskId": task.string("id")}}, nil
}

type standaloneComputeKey struct{}

func (s service) provisionCloudEC2(ctx context.Context, app, actor string, in document) (document, error) {
	name, correlation := in.string("taskName"), in.string("taskId")
	if app == "" || actor == "" || strings.TrimSpace(name) == "" || len(name) > 255 ||
		correlation != "" && (!groupKey.MatchString(correlation) || len(correlation) > 255) {
		return nil, modelError("云主机任务名称或标识无效")
	}
	if s.provider == nil || s.provider.cloudRuntime == nil || s.provider.cloudRuntime.catalog.EC2CreateKey == "" {
		return nil, modelError("未配置原 Runtime 云主机申请操作")
	}
	task, account, replay, err := s.reserveCloudEC2(ctx, app, actor, in)
	if err != nil {
		return nil, err
	}
	if replay || task.string("providerPhase") == "awaiting-submit" {
		return task, nil
	}
	var token string
	err = s.selectEC2Master(ctx, task)
	if err == nil {
		token, err = s.cloudTokenForAccount(ctx, app, account)
	}
	state := "fail"
	if err == nil {
		var instances []document
		instances, state, err = s.provider.cloudRuntime.requestCompute(ctx, task, token)
		if len(instances) > 0 {
			task["ec2List"] = instances
		}
	}
	task["status"], task["lastUpdatedDate"] = state, time.Now().Format(timeFormat)
	if state == "running" {
		task["providerPhase"] = "provision"
	}
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer cancel()
	if persistErr := updateCloudEC2Task(finishCtx, s.db, app, "dispatching", task); persistErr != nil {
		return nil, persistErr
	}
	return task, err
}

func (s service) reserveCloudEC2(ctx context.Context, app, actor string, in document) (document, document, bool, error) {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return nil, nil, false, err
	}
	defer tx.Rollback()
	shape, account, err := prepareEC2Shape(ctx, tx, app, in)
	if err != nil {
		return nil, nil, false, err
	}
	wire, err := json.Marshal(shape)
	if err != nil {
		return nil, nil, false, err
	}
	digest := sha256.Sum256(wire)
	fingerprint := hex.EncodeToString(digest[:])
	key := in.string("taskId")
	if key == "" {
		key = fingerprint
	}
	sum := sha256.Sum256([]byte("cloud-ec2\x00" + app + "\x00" + key))
	id := hex.EncodeToString(sum[:])
	var prior []byte
	err = tx.QueryRowContext(ctx, `SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id=$2`, ec2TaskFamily, id).Scan(&prior)
	if err == nil {
		doc, decodeErr := decodeDocument(prior)
		if decodeErr != nil {
			return nil, nil, false, decodeErr
		}
		if doc.string("appId") != app || doc.string("requestHash") != fingerprint {
			return nil, nil, false, modelError("云主机任务标识已被不同请求使用")
		}
		if standalone, _ := ctx.Value(standaloneComputeKey{}).(bool); standalone && doc.string("managedLifecycle") == "true" {
			return doc, nil, true, tx.Commit()
		}
		if phase := doc.string("providerPhase"); phase == "provision" || phase == "provisioned" || phase == "provision-failed" {
			return doc, nil, true, tx.Commit()
		}
		if isExistingComputeSubmission(ctx) {
			return doc, nil, true, tx.Commit()
		}
		return nil, nil, false, modelError("云主机任务已登记，请核对已提交状态")
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, nil, false, err
	}
	now := time.Now().Format(timeFormat)
	shape["id"], shape["requestHash"], shape["executor"], shape["status"], shape["report"] = id, fingerprint, ec2RuntimeExecutor, "dispatching", "false"
	shape["createdBy"], shape["userId"], shape["lastUpdatedBy"], shape["createdDate"], shape["lastUpdatedDate"] = actor, actor, actor, now, now
	shape["ec2List"] = []document{}
	if standalone, _ := ctx.Value(standaloneComputeKey{}).(bool); standalone {
		shape["managedLifecycle"], shape["status"], shape["providerPhase"] = true, "create", "awaiting-submit"
	}
	if err := saveDocument(ctx, tx, ec2TaskFamily, id, shape); err != nil {
		return nil, nil, false, err
	}
	return shape, account, false, tx.Commit()
}

func prepareEC2Shape(ctx context.Context, tx *sql.Tx, app string, in document) (document, document, error) {
	shape, err := buildEC2Task(ctx, tx, app, in)
	if err != nil {
		return nil, nil, err
	}
	account, err := resolveEC2CloudAccount(ctx, tx, app, shape)
	if err != nil {
		return nil, nil, err
	}
	shape["account"], shape["accountName"] = account.string("account"), fieldAlias(shape, "accountName", "account")
	for _, key := range []string{"taskName", "taskId", "modeType", "masterId"} {
		shape[key] = in.string(key)
	}
	if shape.string("modeType") == "" {
		shape["modeType"] = "minionMode"
	}
	shape["subscribeId"], shape["subSubscribeId"] = in.string("subscribe_id"), in.string("sub_subscribe_id")
	shape["cloudAccountId"], shape["appId"] = account.string("id"), app
	return shape, account, nil
}

func buildEC2Task(ctx context.Context, tx *sql.Tx, app string, in document) (document, error) {
	result := document{}
	if in.string("nonEc2TempId") == "true" {
		for _, key := range []string{"enterprise", "appid", "account", "accountName", "imageVolumes", "volumes", "region", "flavor", "alias", "number", "bizType"} {
			result[key] = in[key]
		}
		for target, source := range map[string]string{"imageId": "image_id", "securityArea": "security_area", "availabilityZone": "az",
			"projectId": "project_id", "extendParam": "extend_param", "flavorType": "flavorType"} {
			result[target] = in[source]
		}
	} else {
		id := in.string("id")
		if !groupKey.MatchString(id) || len(id) > 255 {
			return nil, modelError("请选择当前应用的云主机模板")
		}
		var raw []byte
		err := tx.QueryRowContext(ctx, `
SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id=$2 AND payload->>'createdAppid'=$3`, ec2Family, id, app).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, modelError("云主机模板不存在或不可访问")
		}
		if err != nil {
			return nil, err
		}
		model, err := decodeDocument(raw)
		if err != nil {
			return nil, err
		}
		for _, key := range []string{"templateName", "enterprise", "appid", "projectId", "account", "accountName", "flavorType", "extendParam"} {
			result[key] = model[key]
		}
		for _, field := range ec2FieldMapping {
			result[field.document] = model[field.document]
		}
		for _, override := range []string{"number", "alias", "volumes", "imageVolumes"} {
			if in[override] != nil && in[override] != "" {
				result[override] = in[override]
			}
		}
		result["templateId"] = id
	}
	for _, key := range []string{"enterprise", "appid", "projectId", "account", "flavor", "imageId", "securityArea", "region", "availabilityZone"} {
		value := result.string(key)
		if strings.TrimSpace(value) == "" || len(value) > 255 || strings.ContainsAny(value, "\r\n\x00") {
			return nil, modelError("云主机申请参数 " + key + " 无效")
		}
	}
	if business := result.string("bizType"); len(business) > 255 || strings.ContainsAny(business, "\r\n\x00") {
		return nil, modelError("云主机业务类型无效")
	}
	number, err := strconv.ParseInt(result.string("number"), 10, 32)
	if err != nil || number < 1 || number > 100 {
		return nil, modelError("云主机申请数量须为 1 到 100 台")
	}
	result["number"] = strconv.FormatInt(number, 10)
	for _, key := range []string{"volumes", "imageVolumes"} {
		if items, ok := result[key].([]any); result[key] != nil && (!ok || len(items) > 100) {
			return nil, modelError("云资源磁盘配置无效")
		}
		result[key] = cleanMachineValue(result[key])
	}
	if result["extendParam"] != nil {
		if _, ok := result["extendParam"].(map[string]any); !ok {
			return nil, modelError("云资源规格扩展参数无效")
		}
		result["extendParam"] = cleanMachineValue(result["extendParam"])
	}
	return result, nil
}

func resolveEC2CloudAccount(ctx context.Context, tx *sql.Tx, app string, task document) (document, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT id,payload FROM liveops_deployment_doc
WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'enterprise'=$3 AND payload->>'project'=$4
 AND (payload->>'account'=$5 OR id=$5) LIMIT 2`, cloudAccountFamily, app, task.string("enterprise"), task.string("appid"), task.string("account"))
	if err != nil {
		return nil, err
	}
	accounts, err := readDocuments(rows, "id")
	if err != nil {
		return nil, err
	}
	if len(accounts) != 1 {
		return nil, modelError("应用没有匹配的云项目账号")
	}
	return accounts[0], nil
}

func ec2ApplicationBody(task document) document {
	attrs := document{"nics": []document{{"nic_type": "public"}}}
	for _, field := range ec2FieldMapping {
		attrs[field.wire] = task[field.document]
	}
	if task["extendParam"] != nil {
		attrs["extend_param"] = task["extendParam"]
	}
	return document{"data": document{"type": "instance", "attributes": attrs}}
}

func (c *CloudRuntime) requestCompute(ctx context.Context, task document, token string) ([]document, string, error) {
	response, err := c.computeRuntimeRequest(ctx, task, token, c.catalog.EC2CreateKey,
		ec2ApplicationBody(task), nil)
	if err != nil {
		var rejected ec2ProviderRejection
		if errors.As(err, &rejected) {
			return nil, "fail", modelError("云主机提供方拒绝提交")
		}
		return nil, "unconfirmed", err
	}
	switch response.string("code") {
	case "200":
	case "":
		if task.string("managedLifecycle") == "true" {
			return nil, "unconfirmed", modelError("云主机提供方未返回提交确认")
		}
	case "201", "400", "401", "403", "404", "422":
		return nil, "fail", modelError("云主机提供方拒绝提交")
	default:
		return nil, "unconfirmed", modelError("云主机提供方未返回提交确认")
	}
	data := objectField(response, "data")
	if data == nil {
		data = response
	}
	count, _ := strconv.Atoi(task.string("number"))
	instances := []document{}
	seen := map[string]bool{}
	for _, row := range data.objects("data") {
		instance, job := row.string("id"), objectField(row, "attributes").string("job_id")
		if !validCloudComputeID(instance) || !validCloudComputeID(job) || seen[instance] {
			continue
		}
		seen[instance] = true
		instances = append(instances, document{"id": instance, "job_id": job, "status": "create", "security_area": task["securityArea"]})
	}
	if len(instances) != count {
		return instances, "unconfirmed", modelError("云主机提供方未确认全部资源申请，请核对")
	}
	return instances, "running", nil
}

func validCloudComputeID(id string) bool {
	return len(id) <= 255 && groupKey.MatchString(id)
}

func (c *CloudRuntime) computeRuntimeRequest(ctx context.Context, task document, token, key string, body document, headers map[string]string) (document, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, modelError("云主机 Runtime 请求无效")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("appid", task.string("appid"))
	req.Header.Set("account", task.string("account"))
	req.Header.Set("appkey", key)
	req.Header.Set("authorization", token)
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	res, err := c.client.Do(req)
	if err != nil {
		return nil, modelError("未收到云主机提供方回执，请核对处理状态")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		switch res.StatusCode {
		case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusUnprocessableEntity:
			return nil, ec2ProviderRejection{}
		default:
			return nil, modelError("未收到云主机提供方有效回执")
		}
	}
	raw, err = io.ReadAll(io.LimitReader(res.Body, (2<<20)+1))
	if err != nil || len(raw) > 2<<20 {
		return nil, modelError("云主机提供方回执读取失败")
	}
	result, err := decodeDocument(raw)
	if err != nil || result == nil {
		return nil, modelError("云主机提供方回执无效")
	}
	return result, nil
}

func updateCloudEC2Task(ctx context.Context, db *sql.DB, app, previous string, task document) error {
	raw, err := json.Marshal(task)
	if err != nil {
		return err
	}
	done, err := db.ExecContext(ctx, `
UPDATE liveops_deployment_doc SET payload=$4 WHERE family=$1 AND id=$2
 AND payload->>'appId'=$3 AND payload->>'status'=$5`, ec2TaskFamily, task.string("id"), app, raw, previous)
	if err != nil {
		return err
	}
	count, err := done.RowsAffected()
	if err == nil && count != 1 {
		return modelError("云主机任务状态已更新，请重新查询")
	}
	return err
}

type ec2ProviderRejection struct{}

func (ec2ProviderRejection) Error() string { return "云主机提供方拒绝请求" }
