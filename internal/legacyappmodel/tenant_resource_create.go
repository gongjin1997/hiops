package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"
)

const (
	tenantResourceExecutor = "cloud-tenant"
	resourceOrderFamily    = "op_service_t"
	resourceTaskFamily     = "op_service_task_t"
)

func (s service) canCreateResourceCompute() bool {
	return s.provider != nil && s.provider.cloudRuntime != nil && s.provider.cloudRuntime.catalog.EC2CreateKey != ""
}

func (s service) createTenantResources(r *http.Request, in document) (reply, error) {
	ctx, app, actor := r.Context(), appID(r), r.Header.Get("userid")
	if app == "" || actor == "" {
		return reply{}, modelError("缺少当前应用或操作人")
	}
	for _, key := range tenantIdentities {
		value := in.string(key)
		if strings.TrimSpace(value) == "" || len(value) > 255 || strings.ContainsAny(value, "\r\n\x00") {
			return reply{}, modelError("租户资源申请参数 " + key + " 无效")
		}
	}
	order, first, err := s.reserveTenantResources(ctx, app, actor, in)
	if err != nil {
		return reply{}, err
	}
	if first != nil {
		if err := s.submitTenantResourceTask(ctx, app, order, first); err != nil {
			return reply{}, err
		}
		s.record(r, "resource.tenant.create", order.string("id"))
	}
	return reply{Code: "200", Data: order}, nil
}

func (s service) reserveTenantResources(ctx context.Context, app, actor string, in document) (document, document, error) {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `
SELECT id,payload FROM liveops_deployment_doc WHERE family=$1 AND payload->>'appId'=$2
 AND payload->>'enterpriseId'=$3 AND payload->>'projectId'=$4 AND payload->>'account'=$5
 AND payload->>'recordKind' IS DISTINCT FROM $6 LIMIT 2`,
		tenantFamily, app, in.string("enterpriseId"), in.string("projectId"), in.string("account"), modelEC2TenantKind)
	if err != nil {
		return nil, nil, err
	}
	matches, err := readDocuments(rows, "tenantId")
	if err != nil {
		return nil, nil, err
	}
	if len(matches) != 1 {
		return nil, nil, modelError("当前应用不存在唯一匹配的租户配置")
	}
	tenant := matches[0]
	tenantID := tenant.string("tenantId")
	var priorID string
	var raw []byte
	err = tx.QueryRowContext(ctx, `
SELECT id,payload FROM liveops_deployment_doc WHERE family=$1 AND payload->>'appId'=$2
 AND payload->>'status' IN ('create','running','unconfirmed','fail','stop','timeout','success')
 AND payload->>'executor'=$3 AND payload->>'tenantId'=$4
 ORDER BY seq DESC LIMIT 1`, resourceOrderFamily, app, tenantResourceExecutor, tenantID).Scan(&priorID, &raw)
	if err == nil {
		prior, err := decodeDocument(raw)
		if err != nil {
			return nil, nil, err
		}
		prior["id"] = priorID
		return prior, nil, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, nil, err
	}
	historical, err := historicalTenantReservation(ctx, tx, app, tenant)
	if err != nil {
		return nil, nil, err
	}
	if historical != nil {
		if err := s.admitImportedResourceOrder(ctx, tx, app, actor, tenantResourceExecutor, historical); err != nil {
			return nil, nil, err
		}
		return historical, nil, tx.Commit()
	}
	if !s.canCreateResourceCompute() {
		return nil, nil, modelError("未配置租户云主机申请提供方")
	}
	id, now := uuid(), time.Now().Format(timeFormat)
	order := document{"id": id, "appId": app, "createBy": actor, "createTime": now, "lastUpdateBy": actor,
		"lastUpdateTime": now, "status": "running", "providerPhase": "provision", "executor": tenantResourceExecutor, "tenantId": tenantID}
	for _, key := range []string{"enterpriseId", "enterpriseName", "projectId", "projectName", "account", "accountName"} {
		order[key] = tenant[key]
	}
	tasks := []document{
		{"taskType": "resouce_apply_E4x", "taskName": "申请E4X资源", "execBody": tenantEC2FromProfile(objectField(tenant, "e4xObject"))},
		{"taskType": "resouce_apply_Master", "taskName": "申请租户Master资源", "execBody": tenantEC2FromProfile(tenant)},
		{"taskType": "intstall_initEnv", "taskName": "初始化资源"},
		{"taskType": "check_InitEnv", "taskName": "检查资源初始化结果"},
		{"taskType": "check_Master_Status", "taskName": "检查Master状态"},
		{"taskType": "report_CMDB", "taskName": "上报新资源到CMDB"},
	}
	for _, bind := range tenant.objects("serviceList") {
		appName := bind.string("appName")
		if appName != "" {
			tasks = append(tasks, document{"taskType": "service_openSer", "taskName": appName + "_开通服务"})
		}
	}
	for _, task := range tasks[:2] {
		req := task["execBody"].(document)
		spec, err := buildEC2Task(ctx, tx, app, req)
		if err != nil {
			return nil, nil, err
		}
		if _, err := resolveEC2CloudAccount(ctx, tx, app, spec); err != nil {
			return nil, nil, err
		}
		req["volumes"], req["imageVolumes"], req["extend_param"] = spec["volumes"], spec["imageVolumes"], spec["extendParam"]
		task["macList"] = []document{req}
	}
	for i, task := range tasks {
		taskID := uuid()
		task["taskId"], task["opsId"], task["appId"], task["executor"] = taskID, id, app, tenantResourceExecutor
		task["createDate"], task["createBy"], task["orderBy"], task["status"] = now, actor, i+1, "create"
		task["timeOut"] = "1500"
		if i == 0 {
			task["status"] = "dispatching"
		}
		if err := saveDocument(ctx, tx, resourceTaskFamily, taskID, task); err != nil {
			return nil, nil, err
		}
	}
	if err := saveDocument(ctx, tx, resourceOrderFamily, id, order); err != nil {
		return nil, nil, err
	}
	return order, tasks[0], tx.Commit()
}

// CreateSubTenantService stored the project display name in the old order's
// projectId. Resolve the original Master step in the registered tenant scope.
func historicalTenantReservation(ctx context.Context, tx *sql.Tx, app string, tenant document) (document, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT o.id,o.payload FROM liveops_deployment_doc o
 WHERE o.family=$1 AND o.payload->>'appId'=$2
 AND o.payload->>'status' IN ('create','running','unconfirmed','fail','stop','timeout','success')
 AND (coalesce(o.payload->>'executor','')='' OR o.payload->>'historicalResourceOrder'='true')
 AND o.payload->>'enterpriseId'=$3 AND o.payload->>'account'=$4
 AND EXISTS (SELECT 1 FROM liveops_deployment_doc t WHERE t.family=$5
  AND t.payload->>'opsId'=o.id AND coalesce(nullif(t.payload->>'appId',''),$2)=$2
  AND t.payload->>'taskType'='resouce_apply_Master')`, resourceOrderFamily, app, tenant.string("enterpriseId"), tenant.string("account"), resourceTaskFamily)
	if err != nil {
		return nil, err
	}
	orders, err := readDocuments(rows, "id")
	if err != nil {
		return nil, err
	}
	const unclear = modelError("历史租户订单归属待核对")
	var match document
	for _, order := range orders {
		rows, err := tx.QueryContext(ctx, `
SELECT id,payload FROM liveops_deployment_doc
 WHERE family=$1 AND payload->>'opsId'=$2 AND coalesce(nullif(payload->>'appId',''),$3)=$3
 AND payload->>'taskType'='resouce_apply_Master' LIMIT 2`, resourceTaskFamily, order.string("id"), app)
		if err != nil {
			return nil, err
		}
		tasks, err := readDocuments(rows, "taskId")
		if err != nil {
			return nil, err
		}
		if len(tasks) != 1 {
			return nil, unclear
		}
		provision, account, err := historicalComputeReceipt(ctx, tx, app, order, tasks[0])
		if err != nil {
			return nil, err
		}
		project := account.string("project")
		if account == nil {
			// An accepted order can be replayed before its first compute
			// request. Only use a registered project ID in this case, and
			// check that a different tenant does not use it as a display name.
			body, e := readResourceExecution(tasks[0])
			if e != nil || len(body) != 0 || len(tasks[0].objects("macList")) != 0 {
				return nil, unclear
			}
			project = order.string("projectId")
			var stable bool
			if e := tx.QueryRowContext(ctx, `SELECT coalesce(bool_or(payload->>'projectId'=$5),false)
 AND NOT coalesce(bool_or(payload->>'projectName'=$5 AND payload->>'projectId'<>$5),false)
 FROM liveops_deployment_doc WHERE family=$1 AND payload->>'appId'=$2
 AND payload->>'enterpriseId'=$3 AND payload->>'account'=$4 AND payload->>'recordKind' IS DISTINCT FROM $6`,
				tenantFamily, app, tenant.string("enterpriseId"), tenant.string("account"), project, modelEC2TenantKind).Scan(&stable); e != nil {
				return nil, e
			}
			if !stable {
				return nil, unclear
			}
		} else if account.string("enterprise") != tenant.string("enterpriseId") || provision.string("account") != tenant.string("account") {
			return nil, unclear
		}
		if project != tenant.string("projectId") {
			continue
		}
		if match != nil {
			return nil, unclear
		}
		match = order
	}
	return match, nil
}

func tenantEC2FromProfile(src document) document {
	return document{
		"nonEc2TempId": true, "number": "1", "enterprise": src["enterpriseId"], "appid": src["projectId"],
		"project_id": src["projectId"], "account": src["account"], "accountName": src["accountName"],
		"alias": src["alias"], "region": src["region"], "az": src["azone"], "security_area": src["securityArea"],
		"flavor": src["flavor"], "image_id": src["imageId"], "volumes": src["volumes"], "imageVolumes": src["imageVolumes"],
		"extend_param": src["extendParam"], "bizType": src["bizType"],
	}
}

func (s service) submitTenantResourceTask(ctx context.Context, app string, order, task document) error {
	input, _ := task["execBody"].(document)
	if input == nil {
		input = objectField(task, "execBody")
	}
	if input == nil {
		return modelError("租户云主机任务没有有效的规格")
	}
	input["taskName"], input["taskId"] = task.string("taskName"), task.string("taskId")
	provision, err := s.provisionCloudEC2(context.WithValue(ctx, computeRecoveryKey{}, true), app, order.string("createBy"), input)
	if provision.string("status") == "dispatching" {
		return nil
	}
	if err == nil && (provision.string("status") == "unconfirmed" || provision.string("providerPhase") == "") {
		err = modelError("云主机提交回执待核对")
	}
	now := time.Now().Format(timeFormat)
	task["status"], task["lastUpdateTime"] = "running", now
	if id := provision.string("id"); id != "" {
		task["providerJobId"], input["job_id"] = id, id
	}
	if err != nil {
		task["status"], order["status"] = "fail", "fail"
		if provision.string("status") == "unconfirmed" {
			task["status"], order["status"] = "unconfirmed", "unconfirmed"
		}
		task["providerPhase"] = "submission"
	}
	persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer cancel()
	tx, err := s.lockWrites(persist)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	currentOrder, err := findDocument(persist, tx, resourceOrderFamily, order.string("id"), "id", app, false)
	if err != nil {
		return err
	}
	currentTask, err := findDocument(persist, tx, resourceTaskFamily, task.string("taskId"), "taskId", app, false)
	if err != nil {
		return err
	}
	if currentOrder.string("status") != "running" || currentOrder.string("providerPhase") != "provision" || currentTask.string("status") != "dispatching" ||
		currentTask.string("opsId") != currentOrder.string("id") || currentTask.string("executor") != currentOrder.string("executor") {
		return nil
	}
	if err := saveDocument(persist, tx, resourceTaskFamily, task.string("taskId"), task); err != nil {
		return err
	}
	currentOrder["lastUpdateTime"], currentOrder["status"] = now, order["status"]
	if err := saveDocument(persist, tx, resourceOrderFamily, currentOrder.string("id"), currentOrder); err != nil {
		return err
	}
	return tx.Commit()
}
