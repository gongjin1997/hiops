package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
)

const controlPollDelay = 3 * time.Second
const originalControlTimeout = 6000

// reconcileLocalControls polls durable job graphs, the local counterpart to
// initCheck plus the start/sleep listeners. External tasks remain driven by
// their existing provider. No message is dispatched from this reconciler.
func (s service) reconcileLocalControls(ctx context.Context, app string, authorized func(context.Context, string) (bool, error)) error {
	const candidates = `SELECT d.id,coalesce(d.payload->>'createBy','')
 FROM liveops_deployment_doc d WHERE d.family=$1 AND d.payload->>'appId'=$2
 AND (lower(d.payload->>'status') IN ('create','running') OR
   (d.payload->>'status'='stop' AND d.payload->>'runtimeGlobalWork'='true' AND (d.payload->>'modelFileCheckAt'<=$3 OR d.payload->>'modelScriptCheckAt'<=$3)) OR
   ((d.payload->>'status'='stop' OR (d.payload->>'pluginType' IN ('local-csb-stack','local-iac-resource','local-elb-create','local-model-ec2','local-order-application','local-model-minion','local-model-basement','local-model-xac','local-model-ecr','local-model-component','local-model-eks','local-model-ecs') AND d.payload->>'status'='fail'))
    AND d.payload->>'runtimeGlobalWork'='true' AND d.payload->>'runtimeAwaitingReceipt'='true'))
 AND coalesce(d.payload->>'esImportState','') <> 'pending-review'
 AND coalesce(d.payload->>'executor','')='' AND coalesce(d.payload->>'providerJobId','')=''
 AND coalesce(d.payload->>'pluginType','') IN ('','local','saltstack','local-runtime','local-environment','local-work-v2','local-master-report','local-csb-stack','local-iac-resource','local-elb-create','local-model-ec2','local-order-application','local-model-minion','local-model-basement','local-model-xac','local-model-ecr','local-model-component','local-model-eks','local-model-ecs','local-model-catalog','local-model-file','local-model-script','local-model-sendapi','local-model-resource','local-model-update-config')
 AND coalesce(d.payload->>'createBy','')<>''
 AND coalesce(d.payload->>'controlCheckedAt','') < $3
 AND (d.payload->>'runtimeGlobalWork' IS DISTINCT FROM 'true' AND EXISTS (
    SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(d.payload->'taskList')='array'
      THEN d.payload->'taskList' ELSE '[]'::jsonb END) ref
    WHERE lower(ref->>'taskType') IN ('startstep','sleepstep','app','common'))`
	const privateWork = ` OR (d.payload->>'runtimeGlobalWork'='true' AND EXISTS (
    SELECT 1 FROM liveops_appmodel_runtime_work w
    WHERE w.job_id=d.id AND w.app_id=$2 AND w.actor=d.payload->>'createBy'))`
	const order = `) ORDER BY coalesce(d.payload->>'controlCheckedAt',''),d.seq LIMIT 12`
	cutoff := workerTimestamp(time.Now().Add(-controlPollDelay))
	rows, err := s.db.QueryContext(ctx, candidates+privateWork+order, modelJobFamily, app, cutoff)
	var pgError *pq.Error
	if errors.As(err, &pgError) && pgError.Code == "42P01" {
		// Historical stores may contain only the original deployment documents.
		rows, err = s.db.QueryContext(ctx, candidates+order, modelJobFamily, app, cutoff)
	}
	if err != nil {
		return err
	}
	type candidate struct{ id, actor string }
	var batch []candidate
	for rows.Next() {
		var item candidate
		if err := rows.Scan(&item.id, &item.actor); err != nil {
			rows.Close()
			return err
		}
		batch = append(batch, item)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var result error
	for _, item := range batch {
		if err := ctx.Err(); err != nil {
			return errors.Join(result, err)
		}
		ok, err := authorized(ctx, item.actor)
		if err == nil {
			err = s.advanceLocalControl(ctx, app, item.id, item.actor, ok, time.Now())
		}
		result = errors.Join(result, err)
	}
	return result
}

func (s service) advanceLocalControl(ctx context.Context, app, id, actor string, permitted bool, now time.Time) error {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	job, err := findDocument(ctx, tx, modelJobFamily, id, "jobId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	pausedFile := job.string("status") == "stop" && job["runtimeGlobalWork"] == true && job.string("modelFilePending") != ""
	pausedScript := job.string("status") == "stop" && job["runtimeGlobalWork"] == true && job.string("modelScriptPending") != ""
	observingStop := pausedFile || pausedScript || (job.string("status") == "stop" || stackPlugin(deploymentDriver(job)) && job.string("status") == "fail") &&
		job["runtimeGlobalWork"] == true && job["runtimeAwaitingReceipt"] == true
	if job.string("esImportState") == esImportPending || terminalJob(job.string("status")) && !observingStop || job.string("createBy") != actor || externallyDispatchedJob(job) ||
		job.string("executor") != "" || !controlPlugin(deploymentDriver(job)) ||
		job.string("controlCheckedAt") >= workerTimestamp(now.Add(-controlPollDelay)) {
		return nil
	}
	job["controlCheckedAt"] = workerTimestamp(now)
	if !permitted {
		if job["runtimeGlobalWork"] == true {
			if err := s.retireRevokedConfigUpdates(ctx, tx, app, job, now); err != nil {
				return err
			}
			if err := s.retireRevokedModelFiles(ctx, tx, app, job, now); err != nil {
				return err
			}
			if err := s.retireRevokedModelScripts(ctx, tx, app, job, now); err != nil {
				return err
			}
		}
		if supportsXAC(deploymentDriver(job)) && job["runtimeGlobalWork"] == true {
			if _, err := s.revokeScopedStack(ctx, tx, app, xacStepType, job, now); err != nil {
				return err
			}
			if deploymentDriver(job) == ecsPlugin {
				if _, err := s.revokeScopedStack(ctx, tx, app, ecsStepType, job, now); err != nil {
					return err
				}
			}
			if deploymentDriver(job) == eksPlugin || deploymentDriver(job) == ecsPlugin {
				if _, err := s.revokeScopedStack(ctx, tx, app, eksStepType, job, now); err != nil {
					return err
				}
			}
			if deploymentDriver(job) == componentPlugin || deploymentDriver(job) == eksPlugin || deploymentDriver(job) == ecsPlugin {
				if _, err := s.revokeScopedStack(ctx, tx, app, componentStepType, job, now); err != nil {
					return err
				}
			}
			if supportsECR(deploymentDriver(job)) {
				if _, err := s.revokeScopedStack(ctx, tx, app, ecrStepType, job, now); err != nil {
					return err
				}
			}
		}
		if supportsModelMinion(deploymentDriver(job)) && job["runtimeGlobalWork"] == true {
			if err := s.retireRevokedModelInstall(ctx, tx, app, job, now); err != nil {
				return err
			}
		}
		if err := saveDocument(ctx, tx, modelJobFamily, id, job); err != nil {
			return err
		}
		return tx.Commit()
	}
	run, owned, err := s.controlRun(ctx, tx, app, job, !observingStop)
	if err != nil {
		return err
	}
	if !owned || !observingStop && run != nil && terminalJob(run.string("status")) {
		if err := saveDocument(ctx, tx, modelJobFamily, id, job); err != nil {
			return err
		}
		return tx.Commit()
	}
	if job["runtimeGlobalWork"] == true && !observingStop {
		work, found, err := s.readRuntimeWork(ctx, tx, id, app)
		if err != nil {
			return err
		}
		if found && work.updateConfigBinding != "" && work.updateConfigGraph != modelUpdateConfigGraph(job, job.objects("taskList")) {
			return nil
		}
		if found && (work.ecsBinding != "" && !validECSGraph(work, job) || work.eksBinding != "" && !validEKSGraph(work, job)) {
			return nil
		}
		if found && work.componentBinding != "" && !validComponentGraph(work, job) {
			return nil
		}
		if found && work.ecrBinding != "" && !validECRGraph(work, job) {
			return nil
		}
		if found && work.fileBinding != "" && work.fileGraph != modelFileGraphBinding(job, job.objects("taskList")) {
			return nil
		}
		if found && work.scriptBinding != "" && work.scriptGraph != modelScriptGraphBinding(job, job.objects("taskList")) {
			return nil
		}
		if found && work.apiBinding != "" && work.apiGraph != modelSendAPIGraphBinding(job, job.objects("taskList")) {
			return nil
		}
		if found && work.resourceBinding != "" && work.resourceGraph != modelResourceGraphBinding(job, job.objects("taskList")) {
			return nil
		}
		if found && work.actor == actor && work.protectedDefaults && !(job["runtimeAwaitingReceipt"] == true && work.pendingTask.Valid) {
			allowed, err := s.canDecryptDeploymentDefaults(ctx, tx, actor)
			if err != nil {
				return err
			}
			if !allowed {
				if err := saveDocument(ctx, tx, modelJobFamily, id, job); err != nil {
					return err
				}
				return tx.Commit()
			}
		}
	}
	var state string
	var outgoing *deploymentStepCall
	if pausedFile {
		err = s.expireStoppedModelFile(ctx, tx, app, job, now)
	} else if pausedScript {
		err = s.expireStoppedModelScript(ctx, tx, app, job, now)
	} else if observingStop {
		// Stopped jobs may observe an already dispatched item. They never
		// advance to another task or issue a new write.
		var id string
		err = tx.QueryRowContext(ctx, `SELECT pending_task FROM liveops_appmodel_runtime_work
 WHERE job_id=$1 AND app_id=$2 AND actor=$3 AND pending_task IS NOT NULL`, job.string("jobId"), app, actor).Scan(&id)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			delete(job, "runtimeAwaitingReceipt")
			err = nil
		case err == nil:
			var task document
			task, err = readResourceJobTask(ctx, tx, app, job.string("jobId"), id)
			if err == nil {
				switch task.string("taskType") {
				case "installBasement":
					_, err = s.advanceModelBasement(ctx, tx, app, id, job, task, run, now)
				case "installMinion":
					_, err = s.advanceModelInstall(ctx, tx, app, id, job, task, run, now)
				case "syncIacConfigs":
					_, outgoing, err = s.claimRuntimeConfig(ctx, tx, app, id, job, task, now)
				case "reportMaster":
					_, outgoing, err = s.claimMasterReport(ctx, tx, app, id, job, task, run, now)
				case ecsStepType, eksStepType, componentStepType, ecrStepType, xacStepType, "deployByCsb", cloudDNSStep, cloudELBStep:
					_, outgoing, err = s.claimCSBStack(ctx, tx, app, id, job, task, run, now)
				case "createHedsEC2", "newCreateHedsEC2":
					_, outgoing, err = s.claimModelEC2(ctx, tx, app, id, job, task, run, now)
				case elbCreateStepType:
					_, outgoing, err = s.claimELBCreate(ctx, tx, app, id, job, task, run, now)
				}
			}
		}
	} else {
		state, outgoing, err = s.advanceControlSteps(ctx, tx, app, job, run, now)
	}
	if err != nil {
		return err
	}
	if state != "" {
		job["status"] = state
		if terminalJob(state) {
			endStamp := now.Format(timeFormat)
			job["endDate"] = endStamp
			if _, err = updateRunFromMember(ctx, tx, app, job, endStamp); err != nil {
				return err
			}
			if job.string("parentId") == "" {
				if err = syncTerminalLocalCallers(ctx, tx, app, job, state, endStamp); err != nil {
					return err
				}
			}
		} else if job.string("startDate") == "" || job.string("startDate") == "-" {
			job["startDate"] = now.Format(timeFormat)
		}
	}
	if err = saveDocument(ctx, tx, modelJobFamily, id, job); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if outgoing != nil {
		return s.sendDeploymentStep(ctx, *outgoing)
	}
	return nil
}

func syncTerminalLocalCallers(ctx context.Context, tx *sql.Tx, app string, job document, state, endStamp string) error {
	jobID := job.string("jobId")
	if jobID == "" {
		return nil
	}
	if subID := job.string("subSubscribeId"); subID != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE liveops_deployment_doc
 SET payload=payload || jsonb_build_object('status',$4::text,'updateTime',$5::text)
 WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'subSubscriptionId'=$3
  AND payload->>'jobId'=$6 AND payload->>'executor'='local-control' AND payload->>'status'='running'`,
			subscriptionFamily, app, subID, state, endStamp, jobID); err != nil {
			return err
		}
	}
	if opsID := job.string("opsId"); opsID != "" {
		res, err := tx.ExecContext(ctx, `UPDATE liveops_deployment_doc
 SET payload=payload || jsonb_build_object('status',$4::text,'endTime',$5::text,'lastUpdateTime',$5::text)
 WHERE family='op_service_task_t' AND payload->>'opsId'=$1 AND (payload->>'appId' IS NULL OR payload->>'appId'=$2)
  AND payload->>'executor'='local-control' AND payload->>'taskType'='deployApp' AND payload->>'status'='running'
  AND coalesce(payload->'execBody'->>'job_id',payload->'execBody'->>'jobId')=$3`,
			opsID, app, jobID, state, endStamp)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err == nil && n > 0 {
			var pending, failed bool
			if err := tx.QueryRowContext(ctx, `SELECT
 EXISTS(SELECT 1 FROM liveops_deployment_doc WHERE family='op_service_task_t' AND payload->>'opsId'=$1 AND (payload->>'appId' IS NULL OR payload->>'appId'=$2) AND lower(coalesce(payload->>'status','')) IN ('create','running')),
 EXISTS(SELECT 1 FROM liveops_deployment_doc WHERE family='op_service_task_t' AND payload->>'opsId'=$1 AND (payload->>'appId' IS NULL OR payload->>'appId'=$2) AND lower(coalesce(payload->>'status','')) IN ('fail','timeout','stop'))`,
				opsID, app).Scan(&pending, &failed); err != nil {
				return err
			}
			if !pending {
				stackState := "success"
				if failed {
					stackState = state
				}
				if _, err := tx.ExecContext(ctx, `UPDATE liveops_deployment_doc
 SET payload=payload || jsonb_build_object('status',$3::text,'endTime',$4::text,'lastUpdateTime',$4::text)
 WHERE family='op_service_t' AND id=$1 AND payload->>'appId'=$2 AND payload->>'executor'='local-control' AND payload->>'status'='running'`,
					opsID, app, stackState, endStamp); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// controlRun requires every child link to be present in the owned parent's
// task list. Historical group name linkage is accepted only through the
// existing unambiguous membership resolver.
func (s service) controlRun(ctx context.Context, tx *sql.Tx, app string, job document, forExecution bool) (document, bool, error) {
	text := job.string("groupId")
	seen := map[string]bool{}
	for job.string("parentId") != "" {
		id := job.string("jobId")
		if seen[id] || len(seen) >= 30 {
			return nil, false, nil
		}
		seen[id] = true
		parent, err := findDocument(ctx, tx, modelJobFamily, job.string("parentId"), "jobId", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		if !linkedControlChild(parent, job) {
			return nil, false, nil
		}
		if forExecution && !terminalJob(job.string("status")) {
			// A queued child can run only once every earlier parent step has
			// succeeded. The parent sets this marker transactionally.
			if terminalJob(parent.string("status")) || job.string("controlReleasedBy") != parent.string("jobId") {
				return nil, false, nil
			}
		}
		job = parent
	}
	if job.string("pluginType") == csbAppPlugin {
		owned, err := s.csbControlAllowed(ctx, tx, app, job, forExecution)
		return nil, owned && text == "", err
	}
	if text == "" {
		return nil, true, nil
	}
	run, err := findRunForMember(ctx, tx, app, job)
	return run, run != nil, err
}

func linkedControlChild(parent, child document) bool {
	if parent.string("jobId") != child.string("parentId") || parent.string("groupId") != child.string("groupId") || !hasControlChild(parent, child.string("jobId")) {
		return false
	}
	if parent.string("pluginType") == csbAppPlugin || child.string("pluginType") == csbAppPlugin {
		return parent.string("pluginType") == csbAppPlugin && child.string("pluginType") == csbAppPlugin &&
			parent.string("opsId") != "" && child.string("opsId") == parent.string("opsId") &&
			parent.string("csbDeployTaskId") != "" && child.string("csbDeployTaskId") == parent.string("csbDeployTaskId")
	}
	return true
}

func hasControlChild(parent document, id string) bool {
	for _, ref := range parent.objects("taskList") {
		switch strings.ToLower(ref.string("taskType")) {
		case "app", "common":
			if ref.string("taskId") == id {
				return true
			}
		}
	}
	return false
}

func (s service) advanceControlSteps(ctx context.Context, tx *sql.Tx, app string, job, run document, now time.Time) (string, *deploymentStepCall, error) {
	steps := job.objects("taskList")
	if len(steps) == 0 || len(steps) > 1000 {
		return "", nil, nil
	}
	for _, ref := range steps {
		id, kind := ref.string("taskId"), strings.ToLower(ref.string("taskType"))
		if id == "" {
			return "", nil, nil
		}
		if kind == "common" || kind == "app" {
			state, err := s.advanceControlChild(ctx, tx, app, job, ref)
			if err != nil || state != "success" {
				return state, nil, err
			}
			continue
		}
		task, err := readResourceJobTask(ctx, tx, app, job.string("jobId"), id)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil, nil
		}
		if err != nil {
			return "", nil, err
		}
		if !strings.EqualFold(task.string("taskType"), kind) {
			return "", nil, nil
		}
		// Pre-v83 local admissions could omit the deadline on their task.
		// The original StepsTypeCheckHelp copies the parent job's seconds.
		if task.string("timeOut") == "" && job.string("timeOut") != "" {
			task["timeOut"] = job["timeOut"]
		}
		state := strings.ToLower(task.string("status"))
		// Model installation advances only from the private plan. Its public
		// status and execution body are also used by imports and operators.
		if (kind == "installbasement" || kind == "installminion") && job["runtimeGlobalWork"] == true && supportsModelMinion(deploymentDriver(job)) {
			if kind == "installbasement" {
				state, err = s.advanceModelBasement(ctx, tx, app, id, job, task, run, now)
			} else {
				state, err = s.advanceModelInstall(ctx, tx, app, id, job, task, run, now)
			}
			if err != nil || state != "success" {
				return controlJobOutcome(state), nil, err
			}
			continue
		}
		if kind == "updateconfig" && job["runtimeGlobalWork"] == true {
			state, err = s.advanceModelUpdateConfig(ctx, tx, job, task, run, now)
			if err != nil || state != "success" {
				return controlJobOutcome(state), nil, err
			}
			continue
		}
		if kind == "sendfile" && job["runtimeGlobalWork"] == true {
			state, call, err := s.advanceModelFile(ctx, tx, job, task, run, now)
			if err != nil || call != nil || state != "success" {
				return controlJobOutcome(state), call, err
			}
			continue
		}
		if (kind == "script" || isBuiltinScriptStepLower(kind)) && job["runtimeGlobalWork"] == true {
			state, err = s.advanceModelScript(ctx, tx, job, task, run, now)
			if err != nil || state != "success" {
				return controlJobOutcome(state), nil, err
			}
			continue
		}
		if kind == "sendapi" && job["runtimeGlobalWork"] == true {
			if work, found, werr := s.readRuntimeWork(ctx, tx, job.string("jobId"), app); werr == nil && found {
				if _, isRemoteScript := work.scriptSteps[task.string("taskId")]; isRemoteScript {
					state, err = s.advanceModelScript(ctx, tx, job, task, run, now)
					if err != nil || state != "success" {
						return controlJobOutcome(state), nil, err
					}
					continue
				}
			}
			state, call, err := s.advanceModelSendAPI(ctx, tx, job, task, run, now)
			if err != nil || call != nil || state != "success" {
				return controlJobOutcome(state), call, err
			}
			continue
		}
		if isModelResourceStepLower(kind) && job["runtimeGlobalWork"] == true {
			state, call, err := s.advanceModelResource(ctx, tx, job, task, run, now)
			if err != nil || call != nil || state != "success" {
				return controlJobOutcome(state), call, err
			}
			continue
		}
		if kind == "createstack" && job["runtimeGlobalWork"] == true {
			state, err = s.advanceCatalogStep(ctx, tx, app, id, job, task, now)
			if err != nil || state != "success" {
				return controlJobOutcome(state), nil, err
			}
			continue
		}
		if job["runtimeGlobalWork"] == true && (kind == "createecs" && deploymentDriver(job) == ecsPlugin || kind == "createeks" && (deploymentDriver(job) == eksPlugin || deploymentDriver(job) == ecsPlugin) || kind == "createcomponent" && (deploymentDriver(job) == componentPlugin || deploymentDriver(job) == eksPlugin || deploymentDriver(job) == ecsPlugin) || kind == "createecr" && supportsECR(deploymentDriver(job)) || kind == "xacdeploy" && supportsXAC(deploymentDriver(job))) {
			state, call, err := s.claimCSBStack(ctx, tx, app, id, job, task, run, now)
			if err != nil || call != nil || state != "success" {
				return controlJobOutcome(state), call, err
			}
			continue
		}
		if state == "success" {
			continue
		}
		if terminalJob(state) {
			return controlJobOutcome(state), nil, nil
		}
		if job["runtimeGlobalWork"] == true {
			body, err := readResourceExecution(task)
			if err != nil {
				return "", nil, err
			}
			if body["disable"] == true {
				if _, err := finishControlStep(ctx, tx, app, id, task, "success", "步骤已禁用，跳过", "endLog", now); err != nil {
					return "", nil, err
				}
				continue
			}
		}
		switch kind {
		case "startstep":
			state, err = finishControlStep(ctx, tx, app, id, task, "success", "发送启动命令", "startStep", now)
		case "sleepstep":
			state, err = s.advanceControlWait(ctx, tx, app, id, task, job, run, now)
		case "reportmaster", "synciacconfigs", "deploybycsb", "createclouddns", "createcloudelb", "elbcreate", "createhedsec2", "newcreatehedsec2":
			if job["runtimeGlobalWork"] != true {
				return "", nil, nil
			}
			var call *deploymentStepCall
			switch kind {
			case "reportmaster":
				state, call, err = s.claimMasterReport(ctx, tx, app, id, job, task, run, now)
			case "deploybycsb", "createclouddns", "createcloudelb":
				state, call, err = s.claimCSBStack(ctx, tx, app, id, job, task, run, now)
			case "createhedsec2", "newcreatehedsec2":
				state, call, err = s.claimModelEC2(ctx, tx, app, id, job, task, run, now)
			case "elbcreate":
				state, call, err = s.claimELBCreate(ctx, tx, app, id, job, task, run, now)
			default:
				state, call, err = s.claimRuntimeConfig(ctx, tx, app, id, job, task, now)
			}
			if err != nil || call != nil || state != "success" {
				return controlJobOutcome(state), call, err
			}
			continue
		default:
			// Do not dispatch a foreign provider or pass an unfinished step.
			return "", nil, nil
		}
		if err != nil || state != "success" {
			return controlJobOutcome(state), nil, err
		}
	}
	return "success", nil, nil
}

// saltstack is the original default label on jobs even when their current
// step is a pure start/sleep control. The step type still gates execution.
func controlPlugin(plugin string) bool {
	return plugin == "" || plugin == "local" || plugin == "saltstack" || plugin == "local-runtime" || plugin == "local-environment" || plugin == "local-work-v2" || plugin == modelUpdateConfigPlugin || plugin == modelFilePlugin || plugin == modelScriptPlugin || plugin == modelSendAPIPlugin || plugin == modelResourcePlugin || plugin == catalogPlugin || plugin == masterReportPlugin || stackPlugin(plugin)
}

func controlJobOutcome(state string) string {
	if state == "timeout" {
		return "fail"
	}
	return state
}

func (s service) advanceControlChild(ctx context.Context, tx *sql.Tx, app string, parent, ref document) (string, error) {
	id := ref.string("taskId")
	child, err := findDocument(ctx, tx, modelJobFamily, id, "jobId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	parentID := parent.string("jobId")
	if !linkedControlChild(parent, child) {
		return "", nil
	}
	state := strings.ToLower(child.string("status"))
	if terminalJob(state) {
		if state == "success" && ref["controlOutputsMerged"] != true {
			if err := s.mergeControlChildInputs(ctx, tx, app, parent, child); err != nil {
				return "", err
			}
			ref["controlOutputsMerged"] = true
		}
		return controlJobOutcome(state), nil
	}
	if state != "create" && state != "running" || externallyDispatchedJob(child) || child.string("executor") != "" ||
		!controlPlugin(deploymentDriver(child)) {
		return "", nil
	}
	if child.string("controlReleasedBy") == "" {
		if state == "create" && parent["inputParams"] != nil {
			if child["runtimeGlobalWork"] == true {
				if err := s.mergeControlChildInputs(ctx, tx, app, child, parent); err != nil {
					return "", err
				}
			} else {
				child["inputParams"] = parent["inputParams"]
			}
		}
		child["controlReleasedBy"] = parentID
		if err := saveDocument(ctx, tx, modelJobFamily, id, child); err != nil {
			return "", err
		}
	}
	return "running", nil
}

func (s service) mergeControlChildInputs(ctx context.Context, tx *sql.Tx, app string, parent, child document) error {
	old, work, err := s.controlInputs(ctx, tx, app, parent)
	if err != nil {
		return err
	}
	output, source, err := s.controlInputs(ctx, tx, app, child)
	if err != nil {
		return err
	}
	for name, value := range output {
		// Current local synchronous records intentionally omit values.
		if value["value"] != nil || value["mapped"] == true || old[name] == nil {
			old[name] = value
		}
	}
	if work != nil && source != nil && work.minionBinding != "" && work.minionBinding == source.minionBinding &&
		work.actor == source.actor && work.action == source.action {
		for name, host := range source.minionOutputs {
			if host.matches(output[name]) {
				work.publishModelInstallOutput(old, name, host)
			}
		}
	}
	if work != nil && source != nil && work.basementBinding != "" && work.basementBinding == source.basementBinding && work.actor == source.actor && work.action == source.action {
		for name, hosts := range source.basementOutputs {
			if basementOutputMatches(output[name], hosts) {
				work.publishBasementHosts(old, name, hosts)
			}
		}
	}
	if work != nil && source != nil && work.ecsBinding != "" && work.ecsBinding == source.ecsBinding && work.actor == source.actor && work.action == source.action {
		for name, digest := range source.ecsOutputs {
			if ecsOutputMatches(*source, name, output[name]) {
				work.removeHostOutputAliases(old, name)
				if work.ecsOutputs == nil {
					work.ecsOutputs = map[string]string{}
				}
				work.ecsOutputs[name] = digest
				old[name] = output[name]
			}
		}
	}
	if work != nil && source != nil && work.eksBinding != "" && work.eksBinding == source.eksBinding && work.actor == source.actor && work.action == source.action {
		if work.eksOutputs == nil {
			work.eksOutputs = map[string]string{}
		}
		for name, digest := range source.eksOutputs {
			v, ok := output[name]["value"].(string)
			if ok && digest == xacOutputDigest(v) {
				work.eksOutputs[name] = digest
				old[name] = document{"key": name, "name": name, "type": "string", "value": v, "mapped": true}
			}
		}
	}
	if work != nil && source != nil && work.ecrBinding != "" && work.ecrBinding == source.ecrBinding && work.actor == source.actor && work.action == source.action {
		for key, repo := range source.ecrOutputs {
			if repo.matches(output[key]) {
				work.publishECROutput(key, repo)
			}
		}
	}
	if work != nil && source != nil && work.xacBinding != "" && work.xacBinding == source.xacBinding && work.actor == source.actor && work.action == source.action {
		verified := map[string]any{}
		for name, digest := range source.xacOutputs {
			value, present := output[name]["value"]
			if present && digest != "" && output[name].string("type") == "string" && digest == xacOutputDigest(value) {
				verified[name] = value
			}
		}
		work.publishXACOutputs(old, verified)
	}
	return s.writeControlInputs(ctx, tx, parent, work, old)
}

func (s service) advanceControlWait(ctx context.Context, tx *sql.Tx, app, id string, task, job, run document, now time.Time) (string, error) {
	if controlTimedOut(task, now) {
		return finishControlStep(ctx, tx, app, id, task, "timeout", "执行超时!", "TimeOut", now)
	}
	body := objectField(task, "execBody")
	if body == nil {
		body, _ = decodeDocument([]byte(task.string("execBody")))
	}
	if body == nil {
		return finishControlStep(ctx, tx, app, id, task, "fail", "sleepTask get no exeBody", "endLog", now)
	}
	failedInput := func(err error) (string, error) {
		var invalid modelError
		if errors.As(err, &invalid) {
			return finishControlStep(ctx, tx, app, id, task, "fail", invalid.Error(), "endLog", now)
		}
		return "", err
	}
	input, work, err := s.controlInputs(ctx, tx, app, job)
	if err != nil {
		return failedInput(err)
	}
	expression := body.string("skip")
	var related []string
	peers := map[string][]*deploymentJob{}
	if run != nil && strings.Contains(expression, ".") && controlVariable.MatchString(expression) {
		model, err := savedControlModel(ctx, tx, app, job)
		if err != nil {
			return "", err
		}
		related = referencedControlModels(expression, model)
		sources, err := s.ownedControlJobs(ctx, tx, app, run, related)
		if err != nil {
			return failedInput(err)
		}
		for _, source := range sources {
			modelID := source.job.string("amId")
			peers[modelID] = append(peers[modelID], source)
		}
	}
	skip, err := resolveControlSkip(body, input, related, peers)
	if err != nil {
		return failedInput(err)
	}
	if body.string("skip") != expression {
		if err := storeControlBody(task, body); err != nil {
			return "", err
		}
	}
	if skip {
		return finishControlStep(ctx, tx, app, id, task, "success", "skip=true,步骤跳过", "endLog", now)
	}
	if run == nil {
		return finishControlStep(ctx, tx, app, id, task, "success", "模板独立运行，步骤跳过", "endLog", now)
	}
	state, sources, err := s.readControlSignals(ctx, tx, app, run, body)
	if err != nil {
		return failedInput(err)
	}
	switch state {
	case "success":
		if len(body.objects("dependList")) != 0 {
			waiter := &deploymentJob{job: job, inputs: input}
			if err := waiter.mapWaitingOutputs(body, sources); err != nil {
				return failedInput(err)
			}
			for key := range waiter.mapped {
				input[key]["mapped"] = true
			}
			if err := s.writeControlInputs(ctx, tx, job, work, input); err != nil {
				return "", err
			}
		}
		return finishControlStep(ctx, tx, app, id, task, "success", "获取启动信号", "endLog", now)
	case "stop":
		return finishControlStep(ctx, tx, app, id, task, "stop", "依赖任务中止，等待结束", "endLog", now)
	default:
		return finishControlStep(ctx, tx, app, id, task, "running", "等待获取启动信号", "sleepStep", now)
	}
}

func controlTimedOut(task document, now time.Time) bool {
	begin, err := time.ParseInLocation(timeFormat, task.string("startDate"), now.Location())
	if err != nil {
		return false
	}
	timeout, err := strconv.Atoi(task.string("timeOut"))
	if err != nil || timeout == 0 {
		timeout = originalControlTimeout
	}
	return timeout > 0 && now.Sub(begin) > time.Duration(timeout)*time.Second
}

func (s service) ownedControlJobs(ctx context.Context, tx *sql.Tx, app string, run document, models []string) ([]*deploymentJob, error) {
	if len(models) == 0 {
		return nil, nil
	}
	groupIDs := []string{run.string("id")}
	if alias := run.string("jobName"); alias != "" && alias != groupIDs[0] {
		groupIDs = append(groupIDs, alias)
	}
	const query = `SELECT id,payload FROM liveops_deployment_doc
 WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'groupId'=ANY($3) AND payload->>'amId'=ANY($4)
 AND coalesce(payload->>'esImportState','') <> 'pending-review'
 ORDER BY payload->>'createDate' DESC NULLS LAST,seq LIMIT 1001`
	rows, err := tx.QueryContext(ctx, query, modelJobFamily, app, pq.Array(groupIDs), pq.Array(models))
	if err != nil {
		return nil, err
	}
	jobs, err := readDocuments(rows, "jobId")
	if err != nil {
		return nil, err
	}
	if len(jobs) > 1000 {
		return nil, modelError("等待步骤的来源超过限制")
	}
	listed := map[string]bool{}
	for _, member := range run.objects("groupMembers") {
		if id := member.string("jobId"); id != "" {
			listed[id] = true
		}
	}
	var sources []*deploymentJob
	for _, source := range jobs {
		// Explicit root membership in this run is already known. Historical
		// aliases and nested jobs must also prove their unique link to it.
		if source.string("parentId") != "" || source.string("groupId") != run.string("id") || !listed[source.string("jobId")] {
			scope, owned, err := s.controlRun(ctx, tx, app, source, false)
			if err != nil {
				return nil, err
			}
			if !owned || scope.string("id") != run.string("id") {
				continue
			}
		}
		inputs, _, err := s.controlInputs(ctx, tx, app, source)
		if err != nil {
			return nil, err
		}
		sources = append(sources, &deploymentJob{job: source, inputs: inputs})
	}
	return sources, nil
}

func (s service) readControlSignals(ctx context.Context, tx *sql.Tx, app string, run, body document) (string, []*deploymentJob, error) {
	model, name := body.string("startAmId"), body.string("startName")
	if model == "" || name == "" {
		return "", nil, nil
	}
	sources, err := s.ownedControlJobs(ctx, tx, app, run, []string{model})
	if err != nil {
		return "", nil, err
	}
	var successful, stopped, matched int
	for _, member := range sources {
		source := member.job
		for _, ref := range source.objects("taskList") {
			if !strings.EqualFold(ref.string("taskType"), "startStep") {
				continue
			}
			task, err := readResourceJobTask(ctx, tx, app, source.string("jobId"), ref.string("taskId"))
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return "", nil, err
			}
			if !strings.EqualFold(task.string("taskType"), "startStep") || task.string("taskName") != name {
				continue
			}
			matched++
			if strings.EqualFold(task.string("status"), "success") {
				successful++
			}
			sourceState := strings.ToLower(source.string("status"))
			if sourceState == "stop" || sourceState == "fail" {
				stopped++
			}
		}
	}
	// The original returns success before testing a stopped producer if all
	// matching start receipts have already succeeded.
	if matched > 0 && matched == successful {
		return "success", sources, nil
	}
	if stopped > 0 {
		return "stop", nil, nil
	}
	return "", nil, nil
}

func finishControlStep(ctx context.Context, tx *sql.Tx, app, id string, task document, state, message, kind string, now time.Time) (string, error) {
	stamp := now.Format(timeFormat)
	if task.string("startDate") == "" || task.string("startDate") == "-" {
		task["startDate"] = stamp
	}
	task["taskId"], task["status"] = id, state
	if terminalJob(state) {
		task["endDate"] = stamp
	}
	if err := saveDocument(ctx, tx, taskFamily, id, task); err != nil {
		return "", err
	}
	const previous = `SELECT id,payload FROM liveops_deployment_doc
 WHERE family=$1 AND payload->>'taskId'=$2 AND coalesce(payload->>'appId',$3)=$3
 ORDER BY seq`
	rows, err := tx.QueryContext(ctx, previous, taskLogFamily, id, app)
	if err != nil {
		return "", err
	}
	var logs []document
	for rows.Next() {
		var logID string
		var raw []byte
		if err := rows.Scan(&logID, &raw); err != nil {
			rows.Close()
			return "", err
		}
		log, err := decodeDocument(raw)
		if err != nil {
			rows.Close()
			return "", err
		}
		log["logId"] = logID
		logs = append(logs, log)
	}
	if err := rows.Close(); err != nil {
		return "", err
	}
	if len(logs) == 0 {
		logs = []document{{"logId": uuid(), "taskId": id, "taskType": task["taskType"], "appId": app, "hostName": "local", "startDate": stamp}}
	}
	for _, log := range logs {
		if log.string("status") == "success" || log["ecsNodeLog"] == true {
			continue
		}
		entries := log.objects("execResult")
		if n := len(entries); n == 0 || entries[n-1].string("message") != message || log.string("status") != state {
			entries = append(entries, document{"time": stamp, "message": message, "msg": message, "status": state, "logType": kind})
		}
		log["execResult"], log["status"] = entries, state
		if terminalJob(state) {
			log["endDate"] = stamp
		}
		if err := saveDocument(ctx, tx, taskLogFamily, log.string("logId"), log); err != nil {
			return "", err
		}
	}
	return state, nil
}

func storeControlInputs(job document, inputs map[string]document) {
	items := make([]document, 0, len(inputs))
	for _, key := range slices.Sorted(maps.Keys(inputs)) {
		param := maps.Clone(inputs[key])
		items = append(items, param)
	}
	job["inputParams"] = items
}

func (s service) controlInputs(ctx context.Context, tx *sql.Tx, app string, job document) (map[string]document, *runtimeWork, error) {
	if job["runtimeGlobalWork"] != true {
		input, err := readDeploymentInputs(job)
		return input, nil, err
	}
	work, found, err := s.readRuntimeWork(ctx, tx, job.string("jobId"), app)
	if err != nil {
		return nil, nil, err
	}
	if !found || job.string("createBy") != work.actor {
		return nil, nil, modelError("部署作业缺少本环境的受理记录")
	}
	return work.inputs, &work, nil
}

func (s service) writeControlInputs(ctx context.Context, tx *sql.Tx, job document, work *runtimeWork, inputs map[string]document) error {
	if work == nil {
		storeControlInputs(job, inputs)
		return nil
	}
	if err := s.updateRuntimeWorkInputs(ctx, tx, *work, inputs); err != nil {
		return err
	}
	job["inputParams"] = modelInstallOutputMetadata(*work, inputs)
	return nil
}
