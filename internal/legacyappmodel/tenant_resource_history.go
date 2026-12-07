package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

func (s service) reconcileHistoricalResourceOrder(ctx context.Context, app, id string) error {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	order, err := findDocument(ctx, tx, resourceOrderFamily, id, "id", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if order.string("esImportState") == esImportPending {
		return nil
	}
	phase := order.string("providerPhase")
	if (s.provider == nil || s.provider.cloudRuntime == nil) && phase != e4xConfigPhase {
		return nil
	}
	parked := order.string("historicalResourceOrder") == "true" &&
		(phase == "historical-receipt" || phase == e4xConfigPhase)
	if (!parked && (order.string("executor") != "" || order.string("providerPhase") != "")) ||
		order.string("status") != "running" && order.string("status") != "create" {
		return nil
	}
	tasks, err := historicalResourceTasks(ctx, tx, app, id, order.string("executor"))
	if err != nil {
		return err
	}
	kind := ""
	var compute []document
	for _, task := range tasks {
		step := task.string("taskType")
		var executor string
		switch step {
		case "resouce_apply_E4x", "resouce_apply_Master", "intstall_initEnv", "check_InitEnv", "check_Master_Status", "report_CMDB", "service_openSer":
			executor = tenantResourceExecutor
		case "createHedsEC2", "initEnv", e4xConfigTask, "reportMaster", "deployApp":
			executor = environmentResourceExecutor
		default:
			return nil
		}
		if kind != "" && executor != kind {
			return nil
		}
		kind = executor
		switch step {
		case "resouce_apply_E4x", "resouce_apply_Master", "createHedsEC2":
			compute = append(compute, task)
		}
	}
	if len(compute) == 0 || !historicalTaskSequence(kind, tasks) {
		return nil
	}
	attached := false
	for _, task := range compute {
		if parked && task.string("providerPhase") == "provisioned" {
			continue
		}
		if s.provider == nil || s.provider.cloudRuntime == nil {
			return nil
		}
		ok, err := attachHistoricalCompute(ctx, tx, app, order, task)
		if err != nil {
			return err
		}
		attached = attached || ok
	}
	if !attached && !parked {
		return nil
	}
	for _, task := range tasks {
		task["executor"] = kind
		task["status"] = strings.ToLower(task.string("status"))
		if task["status"] == "success" {
			applyHistoricalResourceMarker(task)
		}
	}
	order["historicalResourceOrder"], order["executor"], order["status"] = true, kind, "running"
	setHistoricalResourcePhase(order, tasks)
	if parked && phase == order.string("providerPhase") && !attached {
		return nil
	}
	for _, task := range tasks {
		if err := saveDocument(ctx, tx, resourceTaskFamily, task.string("taskId"), task); err != nil {
			return err
		}
	}
	if order.string("providerPhase") != "" {
		if err := saveDocument(ctx, tx, resourceOrderFamily, id, order); err != nil {
			return err
		}
		return tx.Commit()
	}
	return nil
}

func historicalTaskSequence(executor string, tasks []document) bool {
	var order []string
	if executor == tenantResourceExecutor {
		order = []string{"resouce_apply_E4x", "resouce_apply_Master", "intstall_initEnv", "check_InitEnv", "check_Master_Status", "report_CMDB"}
	} else {
		order = []string{"createHedsEC2", "initEnv", e4xConfigTask, "reportMaster", "deployApp"}
	}
	position := 0
	for _, task := range tasks {
		step := task.string("taskType")
		if executor == tenantResourceExecutor && step == "service_openSer" && position == len(order) {
			continue
		}
		if executor == environmentResourceExecutor && position > 0 && step == order[position-1] && (step == "createHedsEC2" || step == "deployApp") {
			continue
		}
		if executor == environmentResourceExecutor && position < len(order) && step == "reportMaster" && order[position] == e4xConfigTask {
			position++
		}
		if position == len(order) || step != order[position] {
			return false
		}
		position++
	}
	if executor == environmentResourceExecutor {
		return position >= 4
	}
	return position == len(order)
}

func historicalResourceTasks(ctx context.Context, tx *sql.Tx, app, order, executor string) ([]document, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,payload FROM liveops_deployment_doc
 WHERE family=$1 AND payload->>'opsId'=$2 AND coalesce(nullif(payload->>'appId',''),$3)=$3
 ORDER BY CASE WHEN payload->>'orderBy' ~ '^[0-9]{1,9}$' THEN (payload->>'orderBy')::integer END NULLS LAST,seq LIMIT 102`,
		resourceTaskFamily, order, app)
	if err != nil {
		return nil, err
	}
	docs, err := readDocuments(rows, "taskId")
	if err != nil || len(docs) > 101 {
		return nil, err
	}
	output := make([]document, 0, len(docs))
	for _, task := range docs {
		if task.string("executor") != executor || task.string("stopScope") == "scheduler" {
			return nil, nil
		}
		task["appId"] = app
		output = append(output, task)
	}
	return output, nil
}

// Use the accepted step receipt, originating order and unique local cloud
// account to identify existing work without calling the provider.
func historicalComputeReceipt(ctx context.Context, tx *sql.Tx, app string, order, task document) (document, document, error) {
	body, err := readResourceExecution(task)
	if err != nil {
		return nil, nil, nil
	}
	id := historicalResourceJobID(body)
	if !validHistoricalEC2ID(id) {
		return nil, nil, nil
	}
	var raw []byte
	err = tx.QueryRowContext(ctx, `SELECT payload FROM liveops_deployment_doc
 WHERE family=$1 AND id=$2 AND (payload->>'appId'=$3 OR coalesce(payload->>'appId','')='')`, ec2TaskFamily, id, app).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	provision, err := decodeDocument(raw)
	if err != nil {
		return nil, nil, err
	}
	if rowID := provision.string("id"); rowID != "" && rowID != id {
		return nil, nil, nil
	}
	if owner := provision.string("opsId"); owner != "" && owner != order.string("id") {
		return nil, nil, nil
	}
	correlation := provision.string("taskId")
	if correlation != "" && correlation != task.string("taskId") && correlation != id {
		return nil, nil, nil
	}
	// Imported EC2 rows may have cloud project in appid rather than a local
	// appId. The exact parent receipt and local account tuple establish ownership.
	// E4X and Master can have distinct cloud projects and accounts. Match
	// the original task specification in that case, using the owned account.
	spec := body
	if list := task.objects("macList"); len(list) > 0 {
		spec = list[0]
	}
	for _, entry := range []struct{ stored, requested string }{
		{"enterprise", "enterprise"}, {"appid", "appid"}, {"account", "account"},
	} {
		value := spec.string(entry.requested)
		if entry.requested == "appid" && fieldAlias(spec, "project_id", "projectId") != "" {
			value = fieldAlias(spec, "project_id", "projectId")
		}
		if value != "" && value != provision.string(entry.stored) {
			return nil, nil, nil
		}
	}
	account, err := resolveEC2CloudAccount(ctx, tx, app, provision)
	var invalid modelError
	if errors.As(err, &invalid) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if stored := provision.string("cloudAccountId"); stored != "" && stored != account.string("id") {
		return nil, nil, nil
	}
	if executor := provision.string("executor"); executor != "" && executor != ec2RuntimeExecutor {
		return nil, nil, nil
	}
	if (provision.string("orderLinked") == "true" && provision.string("resourceOrderId") != order.string("id")) ||
		provision.string("managedLifecycle") == "true" && provision.string("orderLinked") != "true" {
		return nil, nil, nil
	}
	tasks, err := tx.QueryContext(ctx, `SELECT id,payload FROM liveops_deployment_doc
 WHERE family=$1 AND id<>$2 AND coalesce(nullif(payload->>'appId',''),$3)=$3
 AND payload->>'taskType' IN ('resouce_apply_E4x','resouce_apply_Master','createHedsEC2')
 AND (payload->>'providerJobId'=$4 OR payload#>>'{execBody,taskId}'=$4 OR payload#>>'{execBody,job_id}'=$4 OR payload#>>'{execBody,jobId}'=$4
  OR jsonb_typeof(payload->'execBody')='string' AND strpos(payload->>'execBody',to_jsonb($4::text)::text)>0) LIMIT 101`,
		resourceTaskFamily, task.string("taskId"), app, id)
	if err != nil {
		return nil, nil, err
	}
	others, err := readDocuments(tasks, "taskId")
	if err != nil {
		return nil, nil, err
	}
	if len(others) > 100 {
		return nil, nil, nil
	}
	for _, other := range others {
		data, err := readResourceExecution(other)
		if other.string("providerJobId") == id || err == nil && historicalResourceJobID(data) == id {
			return nil, nil, nil
		}
	}
	provision["id"] = id
	return provision, account, nil
}

// The tenant receipt uses data.taskId. initEnv instead stores job_id.
func attachHistoricalCompute(ctx context.Context, tx *sql.Tx, app string, order, task document) (bool, error) {
	provision, account, err := historicalComputeReceipt(ctx, tx, app, order, task)
	if err != nil || account == nil {
		return false, err
	}
	id := provision.string("id")
	provision["appId"], provision["id"], provision["taskId"] = app, id, task["taskId"]
	provision["executor"], provision["cloudAccountId"], provision["orderLinked"] = ec2RuntimeExecutor, account["id"], true
	provision["resourceOrderId"] = order["id"]
	if provision.string("esImportState") == esImportPending {
		provision["esImportState"] = "accepted"
		provision["createdBy"] = order["lastUpdateBy"]
	}
	if actor := fieldAlias(provision, "createdBy", "userId"); actor == "" {
		provision["createdBy"] = order["createBy"]
	}
	task["providerJobId"], task["resourceCloudProject"] = id, provision["appid"]
	count, _ := strconv.Atoi(provision.string("number"))
	instances := safeHistoricalInstances(provision)
	switch {
	case provision.string("status") == "fail" || provision.string("status") == "timeout":
		task["status"], task["providerPhase"] = provision["status"], "provision-failed"
	case historicalInstancesReady(instances, count) && provision.string("status") == "success":
		task["status"], task["providerPhase"], task["resources"] = "success", "provisioned", instances
		provision["providerPhase"] = "provisioned"
		task["endTime"] = fieldAlias(task, "endTime", "endDate")
	default:
		provision["status"], provision["providerPhase"] = "unconfirmed", "submit-unconfirmed"
		if count > 0 && count == len(instances) {
			provision["status"], provision["providerPhase"] = "running", "provision"
		}
		if provision.string("status") == "unconfirmed" {
			task["status"], task["providerPhase"] = "unconfirmed", "historical-receipt"
		} else {
			task["status"], task["providerPhase"] = "running", "provision"
		}
	}
	provision["ec2List"] = instances
	if err := saveDocument(ctx, tx, ec2TaskFamily, id, provision); err != nil {
		return false, err
	}
	return true, nil
}

func historicalResourceJobID(doc document) string {
	if id := fieldAlias(doc, "job_id", "taskId"); id != "" {
		return id
	}
	return doc.string("jobId")
}

func validHistoricalEC2ID(id string) bool {
	return validCloudComputeID(id) && !strings.EqualFold(id, "default") && id != "." && id != ".."
}

func safeHistoricalInstances(job document) []document {
	list := job.objects("ec2List")
	out := make([]document, 0, len(list))
	seen := map[string]bool{}
	for _, instance := range list {
		id, jid := instance.string("id"), instance.string("job_id")
		if !validHistoricalEC2ID(id) || !validHistoricalEC2ID(jid) || seen[id] || len(out) >= 100 {
			return nil
		}
		seen[id] = true
		row := document{"id": id, "job_id": jid, "status": "create", "security_area": job["securityArea"]}
		if stamp := instance.string("first_query"); stamp != "" {
			row["first_query"] = stamp
		}
		ip, err := netip.ParseAddr(instance.string("ip_address"))
		if err == nil && validHistoricalEC2ID(instance.string("host_name")) &&
			(strings.EqualFold(instance.string("status"), "running") || strings.EqualFold(instance.string("status"), "active")) {
			row["host_name"], row["ip_address"], row["status"], row["providerPhase"] = instance["host_name"], ip.String(), instance["status"], "ready"
		}
		out = append(out, row)
	}
	return out
}

func historicalInstancesReady(rows []document, count int) bool {
	if count < 1 || len(rows) != count {
		return false
	}
	for _, row := range rows {
		if row.string("providerPhase") != "ready" {
			return false
		}
	}
	return true
}

func applyHistoricalResourceMarker(task document) {
	switch task.string("taskType") {
	case "intstall_initEnv", "check_InitEnv", "initEnv":
		if task.string("providerPhase") != "agent-confirmed" {
			task["historicalStatus"], task["status"] = "success", "create"
		}
	case "check_Master_Status", "reportMaster":
		if task.string("providerPhase") != "master-confirmed" {
			task["historicalStatus"], task["status"], task["masterDispatch"] = "success", "create", "sent"
		}
	case "report_CMDB":
		task["providerPhase"] = "cmdb-confirmed"
	case "service_openSer":
		task["providerPhase"] = "reserved-noop"
	}
}

func setHistoricalResourcePhase(order document, tasks []document) document {
	if len(tasks) == 0 {
		return nil
	}
	for _, task := range tasks {
		state, kind := task.string("status"), task.string("taskType")
		if state == "fail" || state == "timeout" || state == "stop" {
			order["status"], order["providerPhase"] = state, "historical-terminal"
			order["endTime"] = fieldAlias(task, "endTime", "endDate")
			return nil
		}
		if state == "success" {
			switch kind {
			case "resouce_apply_E4x", "resouce_apply_Master", "createHedsEC2":
				if task.string("providerPhase") != "provisioned" {
					order["providerPhase"] = "historical-receipt"
					return nil
				}
			case "intstall_initEnv", "check_InitEnv", "initEnv":
				if task.string("providerPhase") != "agent-confirmed" {
					// Recover through read-only status work on explicitly bound Go nodes.
					task["status"] = "create"
					order["providerPhase"] = "requires-initialization"
					if kind == "check_InitEnv" {
						order["providerPhase"] = "requires-initialization-check"
					}
					return task
				}
			case e4xConfigTask:
				if !confirmHistoricalE4xConfig(order, task, tasks) {
					order["providerPhase"] = e4xConfigPhase
					return nil
				}
			case "deployApp":
				order["providerPhase"] = "requires-environment-deployment"
				return nil
			case "check_Master_Status", "reportMaster":
				if task.string("providerPhase") != "master-confirmed" {
					order["providerPhase"] = "requires-master-registration"
					task["status"], task["masterDispatch"] = "running", "sent"
					return task
				}
			}
			continue
		}
		switch kind {
		case "resouce_apply_E4x", "resouce_apply_Master", "createHedsEC2":
			if task.string("providerJobId") == "" || state == "unconfirmed" {
				order["providerPhase"] = "historical-receipt"
			} else {
				order["providerPhase"] = "provision"
			}
		case "intstall_initEnv", "initEnv":
			order["providerPhase"] = "requires-initialization"
		case "check_InitEnv":
			order["providerPhase"] = "requires-initialization-check"
		case "check_Master_Status", "reportMaster":
			order["providerPhase"] = "requires-master-registration"
			task["masterDispatch"] = "sent"
		case e4xConfigTask:
			order["providerPhase"] = e4xConfigPhase
		case "report_CMDB":
			order["providerPhase"] = "requires-cmdb-report"
			if state == "running" && task.string("cmdbAttempt") == "" {
				task["providerPhase"] = "cmdb-unconfirmed"
			}
		case "service_openSer":
			order["providerPhase"] = "requires-service-open"
		case "deployApp":
			order["providerPhase"] = "requires-environment-deployment"
		}
		return task
	}
	order["status"], order["providerPhase"], order["endTime"] = "success", "finished", time.Now().Format(timeFormat)
	return nil
}
