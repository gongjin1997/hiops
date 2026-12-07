package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
)

const ResourceStackPrefix = ServicePrefix + "/resStack"

func (s service) queryResourceStack(r *http.Request, in document) (reply, error) {
	mode := strings.ToLower(in.string("operation"))
	switch mode {
	case "":
		return reply{}, modelError("传入参数operation取值不能为空!")
	case "querybase", "querytask", "querytenant":
	default:
		return reply{}, modelError("传入参数operation取值错误!")
	}
	ctx, app := r.Context(), appID(r)
	if id := in.string("id"); validCloudComputeID(id) {
		allowed, err := s.resourceOrderRefreshAllowed(ctx, app, id)
		if err != nil {
			return reply{}, err
		}
		if allowed {
			if err := s.reconcileResourceOrder(ctx, app, id); err != nil {
				return reply{}, err
			}
		}
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT id,payload FROM liveops_deployment_doc
WHERE family='op_service_t' AND payload->>'appId'=$1 AND ($2='' OR id=$2) AND ($3='' OR payload->>'createBy'=$3)
ORDER BY payload->>'createTime' DESC NULLS LAST,seq DESC`, app, in.string("id"), in.string("createBy"))
	if err != nil {
		return reply{}, err
	}
	services, err := readDocuments(rows, "id")
	if err != nil {
		return reply{}, err
	}
	for _, order := range services {
		if in.string("id") == "" || !isNativeCSB(order.string("executor")) || order.string("subscriptionReportStatus") == "" {
			continue
		}
		allowed, err := s.mayRetryCSBReport(ctx, tx, app, r.Header.Get("userid"), order, false)
		if err != nil {
			return reply{}, err
		}
		order["subscriptionReportRetryable"] = allowed
	}
	if mode == "querybase" {
		for _, order := range services {
			if couldBeArchivedCSBCombination(order) {
				if _, err := publicOrderTasks(ctx, tx, app, order); err != nil {
					return reply{}, err
				}
			}
		}
		return reply{Code: "200", Data: services}, tx.Commit()
	}
	local := []document{}
	tree := []document{{"type": "环境初始化", "id": "LiveOps", "label": "LiveOps初始化"}}
	fields := document{}
	for _, entry := range services {
		tasks, err := publicOrderTasks(ctx, tx, app, entry)
		if err != nil {
			return reply{}, err
		}
		entry["tasks"] = tasks
		fields["execStatus"], fields["createBy"] = entry["status"], entry["createBy"]
		fields["enterpriseName"], fields["createTime"] = entry["enterpriseName"], entry["createTime"]
		for _, task := range tasks {
			kind := task.string("taskType")
			if !strings.EqualFold(kind, "deployApp") {
				local = append(local, document{"type": kind, "label": task["taskName"], "data": task})
				continue
			}
			item, err := resourceDeploymentBranch(ctx, tx, app, task)
			if err != nil {
				return reply{}, err
			}
			tree = append(tree, item)
		}
	}
	if mode == "querytask" {
		return reply{Code: "200", Data: services}, tx.Commit()
	}
	tree[0]["children"] = local
	fields["data"] = tree
	return reply{Code: "200", Fields: fields}, tx.Commit()
}

func (s service) resourceOrderRefreshAllowed(ctx context.Context, app, id string) (bool, error) {
	var pending bool
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND (payload->>'esImportState'=$4 OR payload->>'executor' IN ($5,$6,$7)))",
		resourceOrderFamily, id, app, esImportPending, csbResourceExecutor, nativeCSBExecutor, csbAppExecutor).Scan(&pending); err != nil || pending {
		return false, err
	}
	if s.authorizeWork == nil {
		return true, nil
	}
	var item environmentWork
	item.family = resourceOrderFamily
	err := s.db.QueryRowContext(ctx, `SELECT coalesce(nullif(payload->>'lastUpdateBy',''),payload->>'createBy',''),
 coalesce(payload->>'executor',''),coalesce(payload->>'ingressActor',''),coalesce(payload->>'ingressScope',''),coalesce(payload->>'ingressService','')
FROM liveops_deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appId'=$3
 AND (payload->>'status'='running' OR (payload->>'status'='create' AND coalesce(payload->>'executor','')='') OR (payload->>'status'='stop' AND payload->>'executor'='cloud-hwc' AND payload->>'providerPhase'='ecs-poll' AND payload->>'stopScope'='scheduler'))`,
		resourceOrderFamily, id, app).Scan(&item.actor, &item.executor, &item.ingressActor, &item.ingressScope, &item.ingressService)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if item.ingressScope != "" && item.actor == item.ingressActor {
		return s.provider.allowsQueuedIngress(s.ingressProject, app, item), nil
	}
	return s.authorizeWork(ctx, item.actor)
}

func (s service) reconcileResourceOrder(ctx context.Context, app, id string) error {
	reconcileHistory := s.provider != nil && s.provider.cloudRuntime != nil
	if !reconcileHistory {
		// Without a provider, only already-associated configuration receipts
		// can be reconciled. A normal query need not acquire a write lock.
		err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc
WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload->>'executor'=$4
 AND payload->>'historicalResourceOrder'='true' AND payload->>'status'='running' AND payload->>'providerPhase'=$5)`,
			resourceOrderFamily, id, app, environmentResourceExecutor, e4xConfigPhase).Scan(&reconcileHistory)
		if err != nil {
			return err
		}
	}
	if reconcileHistory {
		if err := s.reconcileHistoricalResourceOrder(ctx, app, id); err != nil {
			return err
		}
	}
	for _, refresh := range []func(context.Context, string, string) error{
		s.refreshTenantResources, s.refreshTenantResourceAgents, s.refreshResourceMaster, s.refreshTenantCMDBReport, s.finishReservedTenantServices,
		s.refreshEnvironmentDeployments, s.refreshHWCResourceStack, s.refreshResourceAgents, s.refreshHWCResourceDeployment, s.checkHWCResourceDeployment, s.refreshHWCResourceReport,
	} {
		if err := refresh(ctx, app, id); err != nil {
			return err
		}
	}
	return nil
}

func resourceTasks(ctx context.Context, tx *sql.Tx, app, id string) ([]document, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,payload FROM liveops_deployment_doc
WHERE family='op_service_task_t' AND payload->>'opsId'=$1 AND (payload->>'appId' IS NULL OR payload->>'appId'=$2)
ORDER BY seq`, id, app)
	if err != nil {
		return nil, err
	}
	return readDocuments(rows, "taskId")
}

func resourceDeploymentBranch(ctx context.Context, tx *sql.Tx, app string, task document) (document, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT payload FROM liveops_deployment_doc WHERE family='op_service_task_t' AND id=$1
 AND payload->>'opsId'=$2 AND (payload->>'appId' IS NULL OR payload->>'appId'=$3)`, task.string("taskId"), task.string("opsId"), app).Scan(&raw)
	if err != nil {
		return nil, err
	}
	stored, err := decodeDocument(raw)
	if err != nil {
		return nil, err
	}
	exec := objectField(stored, "execBody")
	if exec == nil {
		exec, _ = decodeDocument([]byte(stored.string("execBody")))
	}
	label := exec.string("alias")
	if label == "" {
		label = task.string("taskName")
	}
	branch := document{"type": task["taskType"], "label": label, "data": task, "children": []document{}, "isE4X": ""}
	jobID := fieldAlias(exec, "job_id", "jobId")
	if task["historicalCSBDeployment"] == true {
		jobID = objectField(task, "execResult").string("jobId")
		if jobID == "" {
			return branch, nil
		}
	}
	var children []document
	if jobID == "" {
		modelID := fieldAlias(exec, "appModuleId", "amId")
		if modelID != "" {
			branch["id"], branch["begin"] = modelID, "amIdType"
			children, err = resourceTemplateSteps(ctx, tx, app, modelID, map[string]bool{}, new(int))
		}
	} else {
		branch["id"], branch["begin"] = jobID, "jobIdType"
		job, lookupErr := findDocument(ctx, tx, modelJobFamily, jobID, "jobId", app, false)
		if lookupErr != nil && !errors.Is(lookupErr, sql.ErrNoRows) {
			return nil, lookupErr
		}
		if job != nil {
			children, err = resourceJobSteps(ctx, tx, app, job, map[string]bool{}, new(int))
			branch["status"] = job["status"]
		}
	}
	if err != nil {
		return nil, err
	}
	if children != nil {
		branch["children"] = children
		branch["isE4X"] = resourceE4xChoice(children)
	}
	if hint := exec.string("tenantId"); hint != "" {
		branch["tenantId"] = hint
	}
	return branch, nil
}
