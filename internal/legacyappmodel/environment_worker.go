package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// ReconcileEnvironment advances a bounded batch of persisted work for one
// project and its associated application. Authorization is provided by the
// platform and is checked again for every item, including after a restart.
func ReconcileEnvironment(ctx context.Context, db *sql.DB, project, app string, provider *Provider, sources StorageSources,
	authorized func(context.Context, string) (bool, error), audit func(*http.Request, string, string)) error {
	if db == nil || project == "" || app == "" || authorized == nil {
		return errors.New("应用部署后台对账缺少环境配置")
	}
	s := service{db: db, provider: provider, store: sources.Objects, kittingSFSRoot: sources.KittingSFSRoot, kittingBucket: sources.KittingBucket, credentialKey: sources.CredentialKey, configWorkKey: sources.ConfigWorkKey, checkManagedTargets: sources.CheckManagedTargets, bindPackageNodes: sources.BindPackageNodes,
		resourceAgent: sources.ResourceAgent, audit: audit, authorizeWork: authorized, authorizeRuntimeWrite: sources.AuthorizeRuntimeWrite, parameterEnvironment: sources.ParameterEnvironment, parameterApp: sources.ParameterApp, authorizeParameterDefaults: sources.AuthorizeParameterDefaults}
	s.authorizeProtectedParameterDefaults = sources.AuthorizeProtectedParameterDefaults
	s.authorizeDeploymentDictionary = sources.AuthorizeDeploymentDictionary
	s.bindIACScriptNodes = sources.BindIACScriptNodes
	s.iacAgent = sources.IACAgent
	s.iacInstallMinion = sources.IACInstallMinion
	s.authorizeMasterReport = sources.AuthorizeMasterReport
	s.authorizeCSBStack = sources.AuthorizeCSBStack
	preAdmissionErr := s.sweepIACPackagePreAdmission(ctx, project, app)
	result := errors.Join(preAdmissionErr, s.reconcileLocalControls(ctx, app, authorized), s.reconcileStackConfigFiles(ctx, app))
	batch, err := s.claimEnvironmentBatch(ctx, app, project)
	if err != nil {
		return errors.Join(result, err)
	}
	for _, item := range batch {
		if err := ctx.Err(); err != nil {
			return errors.Join(result, err)
		}
		if !validCloudComputeID(item.id) || item.actor == "" {
			continue
		}
		// A local cleanup deadline must survive revocation or site removal.
		// New external writes independently recheck the original actor and node.
		if item.family == iacJobFamily && (item.executor == managedIACPackageExecutor || item.executor == IACFileExecutor || item.executor == NativeIACScriptExecutor || item.executor == iacInstallMinionExecutor || item.executor == iacSaltExecutor) {
			result = errors.Join(result, s.reconcileEnvironmentItem(ctx, project, app, item))
			continue
		}
		permitted, err := authorized(ctx, item.actor)
		if err != nil {
			result = errors.Join(result, err)
			continue
		}
		if item.ingressScope != "" && item.actor == item.ingressActor {
			permitted = provider.allowsQueuedIngress(project, app, item)
		}
		if !permitted {
			continue
		}
		if err := s.reconcileEnvironmentItem(ctx, project, app, item); err != nil {
			result = errors.Join(result, fmt.Errorf("应用部署后台对账 %s/%s: %w", item.family, item.id, err))
		}
	}
	return result
}

type environmentWork struct {
	family, id, actor, executor, stack, outcome, reportStatus, claimAt string
	ingressActor, ingressScope, ingressService                         string
}

func (s service) claimEnvironmentBatch(ctx context.Context, app, project string) ([]environmentWork, error) {
	configured := s.provider != nil && s.provider.cloudRuntime != nil
	report := s.hasSubscriptionReport()
	var csbScope, csbWriteScope string
	var csbReports bool
	if reader := s.provider.csbReader(); reader != nil {
		csbScope = reader.scope
		csbWriteScope = reader.writeScope
		csbReports = len(reader.reports) != 0
	}
	modelEC2ReportBinding := s.modelEC2ReportBinding(app)
	now := time.Now()
	claimAt := workerTimestamp(now)
	rows, err := s.db.QueryContext(ctx, `WITH ready AS (
 SELECT d.family,d.id,
  coalesce(nullif(d.payload->>'csbActor',''),nullif(d.payload->>'reportActor',''),nullif(d.payload->>'lastUpdateBy',''),nullif(d.payload->>'createBy',''),nullif(d.payload->>'createdBy',''),d.payload->>'userId','') AS actor,
  coalesce(d.payload->>'executor','') AS executor,coalesce(d.payload->>'stackId','') AS stack,
  CASE WHEN d.family=$3 AND d.payload->>'executor' IN ('csb-order','csb-order-app') AND d.payload->>'subscriptionReportStatus' IN ('queued','sending')
       THEN 'csb-subscription-report' WHEN d.family=$3 AND d.payload->>'executor'='csb-order-app' AND d.payload->>'providerPhase' IN ('csb-deploy-queued','csb-deploy-running') THEN 'csb-order-deployment' ELSE coalesce(parent.payload->>'status','') END AS outcome,
  coalesce(d.payload->>'reportStatus','') AS report_status,
  coalesce(d.payload->>'ingressActor','') AS ingress_actor,
  coalesce(d.payload->>'ingressScope','') AS ingress_scope,
  coalesce(d.payload->>'ingressService','') AS ingress_service
 FROM liveops_deployment_doc d
 LEFT JOIN LATERAL (
  SELECT jsonb_build_object('status',min(j.payload->>'status')) AS payload FROM liveops_deployment_doc j
  WHERE d.family=$4 AND j.family IN ($5,$6) AND j.id=d.payload->>'jobId' AND j.payload->>'appId'=$1
   AND j.payload->>'subSubscribeId'=d.payload->>'subSubscriptionId' AND coalesce(j.payload->>'parentId','')=''
   AND (j.family=$5 OR coalesce(j.payload->>'groupId','')='')
   AND coalesce(j.payload->>'stopScope','')<>'scheduler'
  HAVING count(*)=1
 ) parent ON true
 WHERE coalesce(nullif(d.payload->>'appId',''),d.payload->>'appid')=$1
 AND coalesce(d.payload->>'esImportState','') <> 'pending-review'
 AND (d.payload->>'workerCheckedAt' IS NULL OR d.payload->>'workerCheckedAt'<$10)
 AND (($14::boolean AND d.family=$3 AND d.payload->>'executor' IN ('cloud-hwc','cloud-tenant','cloud-environment') AND (d.payload->>'status'='running'
  OR (d.payload->>'executor'='cloud-hwc' AND d.payload->>'status'='stop' AND d.payload->>'stopScope'='scheduler' AND d.payload->>'providerPhase'='ecs-poll')))
  OR (d.family=$3 AND d.payload->>'status'='running' AND d.payload->>'executor'='cloud-environment'
   AND d.payload->>'historicalResourceOrder'='true' AND d.payload->>'providerPhase'=$15)
  OR ($16<>'' AND d.family=$3 AND d.payload->>'executor'='csb-v1' AND d.payload->>'providerPhase'='csb-poll'
   AND d.payload->>'csbScope'=$16 AND d.payload->>'esImportState'='csb-review-approved' AND coalesce(d.payload->>'workerCheckedAt','')<$17
   AND (d.payload->>'status'='running' OR d.payload->>'status'='stop' AND d.payload->>'stopScope'='scheduler'))
  OR ($21<>'' AND d.family=$3 AND d.payload->>'executor' IN ('csb-order','csb-order-app') AND d.payload->>'csbScope'=$21
   AND (d.payload->>'status'='running' AND (d.payload->>'providerPhase' IN ('csb-save-queued','csb-execute-queued','csb-awaiting-nodes')
     OR d.payload->>'providerPhase'='csb-awaiting-node-handoff' AND coalesce(d.payload->>'csbHostCheckAt','')<$13)
    OR d.payload->>'status' IN ('running','stop') AND
      (d.payload->>'providerPhase' IN ('csb-poll','csb-execute-unconfirmed')
       OR d.payload->>'providerPhase' IN ('csb-save-sending','csb-execute-sending') AND d.payload->>'csbAttemptAt'<$22)))
  OR (d.family=$3 AND d.payload->>'executor'='csb-order-app' AND d.payload->>'status'='running'
   AND d.payload->>'providerPhase' IN ('csb-deploy-queued','csb-deploy-running'))
  OR ($23 AND d.family=$3 AND d.payload->>'executor' IN ('csb-order','csb-order-app')
    AND d.payload->>'status' IN ('success','fail','timeout','stop')
    AND (d.payload->>'subscriptionReportStatus'='queued' OR
         d.payload->>'subscriptionReportStatus'='sending' AND d.payload->>'csbReportSentAt'<$22))
  OR ($11::boolean AND d.family=$3 AND d.payload->>'status' IN ('create','running')
  AND coalesce(d.payload->>'executor','')='' AND coalesce(d.payload->>'providerPhase','')=''
  AND EXISTS (SELECT 1 FROM liveops_deployment_doc t WHERE t.family='op_service_task_t'
   AND t.payload->>'opsId'=d.id AND coalesce(nullif(t.payload->>'appId',''),$1)=$1
   AND t.payload->>'taskType' IN ('resouce_apply_E4x','resouce_apply_Master','createHedsEC2')))
 OR ($11::boolean AND d.family=$7 AND coalesce(d.payload->>'orderLinked','')<>'true' AND NOT EXISTS (
    SELECT 1 FROM liveops_deployment_doc t JOIN liveops_deployment_doc o
      ON o.family=$3 AND o.id=t.payload->>'opsId' AND o.payload->>'appId'=$1
    WHERE t.family='op_service_task_t' AND coalesce(nullif(t.payload->>'appId',''),$1)=$1
      AND t.payload->>'taskType' IN ('resouce_apply_E4x','resouce_apply_Master','createHedsEC2')
      AND (coalesce(t.payload->>'providerJobId','')=d.id OR t.payload#>>'{execBody,taskId}'=d.id
        OR t.payload#>>'{execBody,job_id}'=d.id OR t.payload#>>'{execBody,jobId}'=d.id
        OR jsonb_typeof(t.payload->'execBody')='string' AND strpos(t.payload->>'execBody',to_jsonb(d.id)::text)>0)) AND (
      (d.payload->>'executor'='cloud-runtime' AND (
       (d.payload->>'status'='running' AND (d.payload->>'providerPhase'='provision' OR
        (d.payload->>'managedLifecycle'='true' AND d.payload->>'providerPhase' IN ('provisioned','requires-ec2-report'))))
       OR (d.payload->>'managedLifecycle'='true' AND (d.payload->>'status'='dispatching' OR
         d.payload->>'providerPhase' IN ('awaiting-submit','partial-receipt')))))
      OR (coalesce(d.payload->>'executor','')='' AND coalesce(d.payload->>'providerPhase','')=''
       AND (d.payload->>'status' IN ('create','running') OR (d.payload->>'status'='success' AND coalesce(d.payload->>'report','false')='false')))))
  OR ($18<>'' AND d.family=$7 AND d.payload->>'executor'=$19 AND d.payload->>'appId'=$1
   AND d.payload->>'modelBinding'=$18 AND d.payload->>'modelReportReady'='true'
   AND (d.payload->>'report'='false' OR (d.payload->>'report'='dispatching' AND d.payload->>'reportStartedAt'<$20)))
  OR ($11::boolean AND d.family=$8 AND d.payload->>'executor'='salt-stack-script' AND d.payload->>'status'='running')
  OR (d.family=$9 AND d.payload->>'executor'='iac-package-v2' AND d.payload->>'project'=$2
     AND (d.payload->>'hostRegistrationState'='active' OR d.payload->>'packageFilesState'='cleanup'))
  OR (d.family=$9 AND d.payload->>'executor' IN ('native-iac-file','native-iac-script','native-install-minion') AND NOT starts_with(d.id,'model-install-') AND d.payload->>'project'=$2 AND d.payload->>'status'='running')
  OR ($11::boolean AND d.family=$9 AND d.payload->>'executor'='salt-application' AND d.payload->>'status'='running' AND d.payload->>'project'=$2)
  OR (d.family=$9 AND d.payload->>'executor'='salt-script' AND coalesce(nullif(d.payload->>'project',''),$2)=$2
      AND EXISTS (SELECT 1 FROM liveops_deployment_doc ch WHERE ch.family='iac_sub_job_t' AND ch.payload->>'parentJobId'=d.id AND ch.payload->>'appid'=$1 AND (ch.payload->>'status' IN ('queued','dispatching','running','unconfirmed') OR ch.payload->>'scriptCleanup'='pending')))
  OR (d.family=$5 AND lower(d.payload->>'status') IN ('create','running')
    AND coalesce(d.payload->>'stopScope','')<>'scheduler' AND EXISTS (
    SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(d.payload->'groupMembers')='array'
      THEN d.payload->'groupMembers' ELSE '[]'::jsonb END) m
    JOIN liveops_deployment_doc j ON j.family=$6 AND j.payload->>'appId'=$1
     AND coalesce(j.payload->>'parentId','')=''
     AND (j.payload->>'groupId'=d.id OR (d.payload->>'jobName'<>'' AND j.payload->>'groupId'=d.payload->>'jobName'))
     AND (j.id=m->>'jobId' OR (coalesce(m->>'jobId','')='' AND m->>'jobName'<>'' AND j.payload->>'jobName'=m->>'jobName'))
    WHERE lower(j.payload->>'status') IN ('success','fail','stop','timeout')
     AND coalesce(j.payload->>'stopScope','')<>'scheduler'
     AND (lower(coalesce(m->>'status','')) NOT IN ('success','fail','stop','timeout')
       OR (lower(m->>'status')=lower(j.payload->>'status') AND NOT EXISTS (
        SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(d.payload->'groupMembers')='array'
          THEN d.payload->'groupMembers' ELSE '[]'::jsonb END) other
        WHERE lower(coalesce(other->>'status','')) NOT IN ('success','fail','stop','timeout'))))))
  OR ($12::boolean AND d.family=$4 AND (
    (d.payload->>'reportStatus' IN ('1','2') AND coalesce(d.payload->>'reportKey','')<>'')
    OR (coalesce(d.payload->>'reportedKey','')='' AND (
     (d.payload->>'executor'='local-control' AND d.payload->>'status'='success' AND parent.payload->>'status'='success')
     OR (d.payload->>'status'='running' AND parent.payload->>'status' IN ('success','fail','stop','timeout')))))))
 ORDER BY coalesce(d.payload->>'workerCheckedAt',''),d.seq LIMIT 12
 FOR UPDATE OF d SKIP LOCKED
), selected AS (
 UPDATE liveops_deployment_doc d SET payload=jsonb_set(d.payload,'{workerCheckedAt}',to_jsonb($13::text))
 FROM ready WHERE ready.family=d.family AND ready.id=d.id
 RETURNING d.family,d.id,ready.actor,ready.executor,ready.stack,ready.outcome,ready.report_status,ready.ingress_actor,ready.ingress_scope,ready.ingress_service
)
SELECT family,id,actor,executor,stack,outcome,report_status,ingress_actor,ingress_scope,ingress_service FROM selected`, app, project, resourceOrderFamily, subscriptionFamily, modelGroupJobFamily,
		modelJobFamily, ec2TaskFamily, stackLogFamily, iacJobFamily, workerTimestamp(now.Add(-5*time.Second)), configured, report, claimAt, configured || s.resourceAgent != nil, e4xConfigPhase, csbScope, workerTimestamp(now.Add(-15*time.Second)),
		modelEC2ReportBinding, modelEC2Executor, workerTimestamp(now.Add(-ec2DispatchTimeout)), csbWriteScope, workerTimestamp(now.Add(-csbWriteGrace)), csbReports)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	batch := []environmentWork{}
	for rows.Next() {
		item := environmentWork{claimAt: claimAt}
		if err := rows.Scan(&item.family, &item.id, &item.actor, &item.executor, &item.stack, &item.outcome, &item.reportStatus,
			&item.ingressActor, &item.ingressScope, &item.ingressService); err != nil {
			return nil, err
		}
		batch = append(batch, item)
	}
	return batch, rows.Err()
}

func workerTimestamp(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000000000Z")
}

func (s service) reconcileEnvironmentItem(ctx context.Context, project, app string, item environmentWork) error {
	switch item.family {
	case resourceOrderFamily:
		if isNativeCSB(item.executor) {
			if item.outcome == "csb-order-deployment" {
				return s.reconcileCSBDeployment(ctx, app, item)
			}
			if item.outcome == "csb-subscription-report" {
				return s.reconcileCSBSubscriptionReport(ctx, app, item)
			}
			return s.reconcileNativeCSB(ctx, app, item)
		}
		if item.executor == csbResourceExecutor {
			return s.reconcileCSBResourceOrder(ctx, app, item)
		}
		if err := s.resumeHWCNetwork(ctx, app, item.id); err != nil {
			return err
		}
		if err := s.resumeTenantResourceSubmission(ctx, app, item.id); err != nil {
			return err
		}
		return s.reconcileResourceOrder(ctx, app, item.id)
	case modelGroupJobFamily:
		return s.reconcileGroupOutcome(ctx, app, item.id)
	case ec2TaskFamily:
		if item.executor == modelEC2Executor {
			return s.reportModelEC2(ctx, app, item.id)
		}
		return s.refreshCloudEC2Task(ctx, app, item.id)
	case stackLogFamily:
		return s.refreshStackScript(ctx, app, item.stack, item.id)
	case iacJobFamily:
		switch item.executor {
		case iacSaltExecutor:
			return s.refreshStoredIACScriptJob(ctx, project, app, item.id)
		case IACFileExecutor, NativeIACScriptExecutor:
			return s.refreshIACAgentJob(ctx, project, app, item.id)
		case iacInstallMinionExecutor:
			return s.refreshIACInstallMinion(ctx, project, app, item.id)
		}
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, "/", nil)
	if err != nil {
		return err
	}
	r.SetPathValue("project", project)
	r.Header.Set("appid", app)
	r.Header.Set("ops-appid", app)
	r.Header.Set("userid", item.actor)
	switch item.family {
	case iacJobFamily:
		return s.refreshIACPackage(r, app, item.id)
	case subscriptionFamily:
		status, details := subscriptionOutcome(item.outcome)
		if item.reportStatus != "" {
			status, details = item.reportStatus, ""
		}
		_, err := s.publishSubscriptionStatus(r, item.id, status, details)
		return err
	}
	return nil
}
