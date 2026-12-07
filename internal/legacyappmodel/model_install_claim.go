package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

type modelInstallReceipt struct {
	Job    string
	Order  IACInstallOrder
	Target IACInstallTarget
}

func (r modelInstallReceipt) fingerprint() string {
	o, h := r.Order, r.Target
	return resourceNetworkID("model-install-v1-receipt", r.Job, o.Project, o.App, o.Actor, o.Action, o.ModelJob, o.ModelTask, o.MasterIP, o.MasterBinding,
		workerTimestamp(o.Deadline), h.ID, h.Name, h.Address, h.AssetID)
}

func readModelInstallProjection(ctx context.Context, tx *sql.Tx, app, targetID string) (modelInstallReceipt, document, error) {
	var r modelInstallReceipt
	var parentRaw, subRaw []byte
	err := tx.QueryRowContext(ctx, `SELECT p.payload,c.payload FROM liveops_deployment_doc c JOIN liveops_deployment_doc p
 ON p.family=$1 AND p.id=c.payload->>'parentJobId' AND p.payload->>'project'=c.payload->>'project'
 WHERE c.family=$2 AND c.id=$3 AND p.payload->>'appid'=$4 AND c.payload->>'appid'=$4 AND p.payload->>'executor'=$5
 AND c.payload->>'type'='installMinion' AND p.payload->>'type'='installMinion'`, iacJobFamily, iacSubJobFamily, targetID, app, iacInstallMinionExecutor).Scan(&parentRaw, &subRaw)
	if err != nil {
		return r, nil, err
	}
	parent, err := decodeDocument(parentRaw)
	if err != nil {
		return r, nil, err
	}
	sub, err := decodeDocument(subRaw)
	if err != nil {
		return r, nil, err
	}
	deadline, err := time.Parse(time.RFC3339Nano, parent.string("deadline"))
	if err != nil {
		return r, nil, modelError("模型安装回执期限无效")
	}
	r.Job = parent.string("id")
	if r.Job != sub.string("parentJobId") || sub.string("id") != targetID || !strings.HasPrefix(r.Job, modelInstallJobPrefix) {
		return r, nil, modelError("模型安装回执归属无效")
	}
	r.Order = IACInstallOrder{Project: parent.string("project"), App: app, Actor: parent.string("createdBy"), Agent: "go", Action: parent.string("modelAction"),
		ModelJob: parent.string("modelJob"), ModelTask: parent.string("modelTask"), MasterIP: parent.string("masterIp"), MasterBinding: parent.string("masterBinding"), Deadline: deadline}
	r.Target = IACInstallTarget{ID: targetID, Name: sub.string("host"), Address: sub.string("hostIp"), AssetID: sub.string("assetId")}
	return r, sub, nil
}

// ModelInstallClaimAllowed runs in the selected environment transaction. A
// taken graph lock or a paused graph makes the lease retryable. Rewritten
// public task documents cannot mint or lengthen a private admission.
func ModelInstallClaimAllowed(ctx context.Context, tx *sql.Tx, app, actor, action, modelJob, modelTask, targetID string, providers ...*Provider) (bool, bool, error) {
	if app == "" || actor == "" || action == "" || modelJob == "" || modelTask == "" || !strings.HasPrefix(targetID, ModelInstallIDPrefix) {
		return false, false, nil
	}
	var locked bool
	err := tx.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock(hashtextextended(current_schema() || ':liveops-appmodel',0))").Scan(&locked)
	if err != nil || !locked {
		return false, !locked, err
	}
	receipt, sub, err := readModelInstallProjection(ctx, tx, app, targetID)
	if errors.Is(err, sql.ErrNoRows) || installBusinessFailure(err) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	order := receipt.Order
	if order.ModelJob != modelJob || order.ModelTask != modelTask || order.Actor != actor || order.Action != action || !time.Now().Before(order.Deadline) || sub.string("status") != "running" {
		return false, false, nil
	}
	var owned bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_appmodel_runtime_work
 WHERE job_id=$1 AND app_id=$2 AND actor=$3 AND action=$4 AND pending_task=$5 AND pending_item=0 AND pending_attempt=$6 AND pending_request IS NOT NULL)`, modelJob, app, actor, action, modelTask, receipt.fingerprint()).Scan(&owned)
	if err != nil || !owned {
		return false, false, err
	}
	return modelStepGraphClaimAllowed(ctx, tx, order.Project, app, actor, modelJob, modelTask, "installMinion", providers...)
}

// Both fixed-supervisor model steps must still belong to a released graph.
func modelStepGraphClaimAllowed(ctx context.Context, tx *sql.Tx, project, app, actor, modelJob, modelTask, kind string, providers ...*Provider) (bool, bool, error) {
	job, err := findDocument(ctx, tx, modelJobFamily, modelJob, "jobId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	task, err := readResourceJobTask(ctx, tx, app, modelJob, modelTask)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if task.string("taskType") != kind || !modelTaskMember(job, modelTask, kind) {
		return false, false, nil
	}
	paused := task.string("status") == "stop"
	if !paused && task.string("status") != "running" {
		return false, false, nil
	}
	group := job.string("groupId")
	seen := map[string]bool{}
	for {
		id := job.string("jobId")
		if id == "" || seen[id] || len(seen) > 30 || job.string("createBy") != actor || job.string("groupId") != group ||
			job["runtimeGlobalWork"] != true || (kind == "sendFile" && !controlPlugin(deploymentDriver(job)) || kind != "sendFile" && !supportsModelMinion(deploymentDriver(job))) || kind == "installBasement" && !supportsBasement(deploymentDriver(job)) || job.string("esImportState") == esImportPending {
			return false, false, nil
		}
		seen[id] = true
		switch job.string("status") {
		case "stop":
			paused = true
		case "running", "create":
		default:
			return false, false, nil
		}
		parentID := job.string("parentId")
		if parentID == "" {
			break
		}
		parent, err := findDocument(ctx, tx, modelJobFamily, parentID, "jobId", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			return false, false, nil
		}
		if err != nil {
			return false, false, err
		}
		if !linkedControlChild(parent, job) || job.string("controlReleasedBy") != parentID {
			return false, false, nil
		}
		job = parent
	}
	if group != "" {
		run, err := findRunForMember(ctx, tx, app, job)
		if err != nil {
			return false, false, err
		}
		if run == nil || run.string("createBy") != actor {
			return false, false, nil
		}
		switch run.string("status") {
		case "stop":
			paused = true
		case "create", "running":
		default:
			return false, false, nil
		}
	}
	if job.string("pluginType") == csbAppPlugin {
		orderDoc, err := findDocument(ctx, tx, resourceOrderFamily, job.string("opsId"), "id", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			return false, false, nil
		}
		if err != nil {
			return false, false, err
		}
		step, err := csbDeploymentTask(ctx, tx, app, orderDoc)
		if err != nil {
			return false, false, err
		}
		if step == nil || !csbRootMatches(orderDoc, step, job) {
			return false, false, nil
		}
		if orderDoc.string("ingressScope") != "" {
			if len(providers) != 1 || !providers[0].allowsQueuedIngress(project, app, environmentWork{family: resourceOrderFamily, executor: csbAppExecutor, actor: actor, ingressActor: orderDoc.string("ingressActor"), ingressScope: orderDoc.string("ingressScope"), ingressService: orderDoc.string("ingressService")}) {
				return false, false, nil
			}
		}
		if orderDoc.string("status") == "stop" {
			paused = true
		} else if orderDoc.string("status") != "running" || orderDoc.string("providerPhase") != csbDeployRunning || step.string("status") != "running" {
			return false, false, nil
		}
	}
	return !paused, paused, nil
}

func modelTaskMember(job document, id, kind string) bool {
	for _, ref := range job.objects("taskList") {
		if ref.string("taskId") == id && ref.string("taskType") == kind {
			return true
		}
	}
	return false
}
