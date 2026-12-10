package group

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/stack"
)

// ReconcileEnvironment advances a bounded batch of persisted work for one
// project and its associated application. Authorization is provided by the
// platform and is checked again for every item, including after a restart.
func ReconcileEnvironment(ctx context.Context, db *sql.DB, project, app string, provider *contract.Provider, sources contract.StorageSources,
	authorized func(context.Context, string) (bool, error), audit func(*http.Request, string, string)) error {
	if db == nil || project == "" || app == "" || authorized == nil {
		return errors.New("应用部署后台对账缺少环境配置")
	}
	s := New(contract.Service{
		DB: db, Provider: provider, Store: sources.Objects, KittingKitRoot: sources.KittingKitRoot,
		KittingBucket: sources.KittingBucket, CredentialKey: sources.CredentialKey, ConfigWorkKey: sources.ConfigWorkKey,
		CheckManagedTargets: sources.CheckManagedTargets, Audit: audit, AuthorizeWork: authorized,
		AuthorizeRuntimeWrite: sources.AuthorizeRuntimeWrite, ParameterEnvironment: sources.ParameterEnvironment,
		ParameterApp: sources.ParameterApp, AuthorizeParameterDefaults: sources.AuthorizeParameterDefaults,
	})
	s.AuthorizeProtectedParameterDefaults = sources.AuthorizeProtectedParameterDefaults
	s.AuthorizeDeploymentDictionary = sources.AuthorizeDeploymentDictionary
	s.IACAgent = sources.IACAgent
	s.IACInstallMinion = sources.IACInstallMinion
	s.AuthorizeStackDeploy = sources.AuthorizeStackDeploy
	s.StackCommandExec = sources.StackCommandExec
	s.StackCheckRunner = sources.StackCheckRunner
	result := errors.Join(s.ReconcileLocalControls(ctx, app, authorized), stack.New(s.Service).ReconcileStackConfigFiles(ctx, app))
	batch, err := s.claimEnvironmentBatch(ctx, app, project)
	if err != nil {
		return errors.Join(result, err)
	}
	for _, item := range batch {
		if err := ctx.Err(); err != nil {
			return errors.Join(result, err)
		}
		if !contract.ValidCloudComputeID(item.id) || item.actor == "" {
			continue
		}
		permitted, err := authorized(ctx, item.actor)
		if err != nil {
			if ctx.Err() != nil {
				return errors.Join(result, ctx.Err())
			}
			log.Printf("deploy env-reconcile auth error app=%s family=%s id=%s actor=%s: %v", app, item.family, item.id, item.actor, err)
			_ = s.recordEnvironmentItemFailure(ctx, app, item, err, time.Now())
			continue
		}
		if !permitted {
			continue
		}
		if err := s.reconcileEnvironmentItem(ctx, app, item); err != nil {
			if ctx.Err() != nil {
				return errors.Join(result, ctx.Err())
			}
			log.Printf("deploy env-reconcile error app=%s family=%s id=%s: %v", app, item.family, item.id, err)
			_ = s.recordEnvironmentItemFailure(ctx, app, item, err, time.Now())
		}
	}
	return result
}

func (s Service) recordEnvironmentItemFailure(ctx context.Context, app string, item environmentWork, cause error, now time.Time) error {
	if item.family != contract.ModelGroupJobFamily && item.family != contract.StackLogFamily {
		return nil
	}
	tx, err := s.LockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	keyField := "id"
	if item.family == contract.StackLogFamily {
		keyField = "logId"
	}
	doc, err := contract.FindDocument(ctx, tx, item.family, item.id, keyField, app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if doc["manualIntervention"] == true {
		return nil
	}
	count := docErrorCount(doc) + 1
	doc["reconcileErrorCount"] = count
	doc["reconcileLastError"] = fmt.Sprintf("对象 %s/%s 对账失败：%s", item.family, item.id, cause.Error())
	if count >= maxJobReconcileErrors {
		reason := fmt.Sprintf("对象 %s/%s 连续对账失败 %d 次（需人工处理）：%s", item.family, item.id, count, cause.Error())
		doc["status"] = "fail"
		doc["manualIntervention"] = true
		doc["manualInterventionReason"] = reason
		doc["message"] = reason
		doc["endTime"] = now.Format(contract.TimeFormat)
		delete(doc, "reconcileNextRetryAt")
		log.Printf("deploy env-reconcile manual_intervention app=%s family=%s id=%s errors=%d reason=%s", app, item.family, item.id, count, reason)
	} else {
		doc["reconcileNextRetryAt"] = contract.WorkerTimestamp(now.Add(jobReconcileBackoff(count)))
	}
	if err := contract.SaveDocument(ctx, tx, item.family, item.id, doc); err != nil {
		return err
	}
	return tx.Commit()
}

type environmentWork struct {
	family, id, actor, executor, stack, claimAt string
}

func (s Service) claimEnvironmentBatch(ctx context.Context, app, project string) ([]environmentWork, error) {
	configured := s.StackCommandExec.State != nil
	now := time.Now()
	claimAt := contract.WorkerTimestamp(now)
	rows, err := s.DB.QueryContext(ctx, `WITH ready_logs AS (
 SELECT d.family,d.id,
  coalesce(nullif(d.payload->>'lastUpdateBy',''),nullif(d.payload->>'createBy',''),nullif(d.payload->>'createdBy',''),d.payload->>'userId','') AS actor,
  coalesce(d.payload->>'executor','') AS executor,coalesce(d.payload->>'stackId','') AS stack,
  coalesce(d.payload->>'workerCheckedAt','') AS checked_at,d.seq
 FROM deploy_stack_logs d
 WHERE $7::boolean AND d.family=$4
 AND coalesce(nullif(d.payload->>'appId',''),d.payload->>'appid')=$1
 AND coalesce(d.payload->>'manualIntervention','')<>'true'
 AND (coalesce(d.payload->>'reconcileNextRetryAt','')='' OR d.payload->>'reconcileNextRetryAt'<=$5)
 AND (d.payload->>'workerCheckedAt' IS NULL OR d.payload->>'workerCheckedAt'<$6)
 AND d.payload->>'executor'='unified-exec' AND d.payload->>'status'='running'
 ORDER BY coalesce(d.payload->>'workerCheckedAt',''),d.seq LIMIT 12
 FOR UPDATE OF d SKIP LOCKED
), selected_logs AS (
 UPDATE deploy_stack_logs d SET payload=jsonb_set(d.payload,'{workerCheckedAt}',to_jsonb($5::text))
 FROM ready_logs r WHERE r.family=d.family AND r.id=d.id
 RETURNING d.family,d.id,r.actor,r.executor,r.stack,r.checked_at,r.seq
), ready_groups AS (
 SELECT d.id,
  coalesce(nullif(d.payload->>'lastUpdateBy',''),nullif(d.payload->>'createBy',''),nullif(d.payload->>'createdBy',''),d.payload->>'userId','') AS actor,
  coalesce(d.payload->>'executor','') AS executor,coalesce(d.payload->>'stackId','') AS stack,
  coalesce(d.payload->>'workerCheckedAt','') AS checked_at,d.seq
 FROM deploy_run_group_stacks d
 WHERE coalesce(nullif(d.payload->>'appId',''),d.payload->>'appid')=$1
 AND coalesce(d.payload->>'manualIntervention','')<>'true'
 AND (coalesce(d.payload->>'reconcileNextRetryAt','')='' OR d.payload->>'reconcileNextRetryAt'<=$5)
 AND (d.payload->>'workerCheckedAt' IS NULL OR d.payload->>'workerCheckedAt'<$6)
 AND lower(d.payload->>'status') IN ('create','running')
 AND coalesce(d.payload->>'stopScope','')<>'scheduler' AND EXISTS (
  SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(d.payload->'groupMembers')='array'
    THEN d.payload->'groupMembers' ELSE '[]'::jsonb END) m
  JOIN deploy_stacks j ON j.family=$3 AND j.payload->>'appId'=$1
   AND coalesce(j.payload->>'parentId','')=''
   AND (j.payload->>'groupId'=d.id OR (d.payload->>'jobName'<>'' AND j.payload->>'groupId'=d.payload->>'jobName'))
   AND (j.id=m->>'jobId' OR (coalesce(m->>'jobId','')='' AND m->>'jobName'<>'' AND j.payload->>'jobName'=m->>'jobName'))
  WHERE lower(j.payload->>'status') IN ('success','fail','stop','timeout')
   AND coalesce(j.payload->>'stopScope','')<>'scheduler'
   AND (lower(coalesce(m->>'status','')) NOT IN ('success','fail','stop','timeout')
     OR (lower(m->>'status')=lower(j.payload->>'status') AND NOT EXISTS (
      SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(d.payload->'groupMembers')='array'
        THEN d.payload->'groupMembers' ELSE '[]'::jsonb END) other
      WHERE lower(coalesce(other->>'status','')) NOT IN ('success','fail','stop','timeout')))))
 ORDER BY coalesce(d.payload->>'workerCheckedAt',''),d.seq LIMIT 12
 FOR UPDATE OF d SKIP LOCKED
), selected_groups AS (
 UPDATE deploy_run_group_stacks d SET payload=jsonb_set(d.payload,'{workerCheckedAt}',to_jsonb($5::text))
 FROM ready_groups r WHERE r.id=d.id
 RETURNING $2::text AS family,d.id,r.actor,r.executor,r.stack,r.checked_at,r.seq
), combined AS (
 SELECT family,id,actor,executor,stack,checked_at,seq FROM selected_logs
 UNION ALL
 SELECT family,id,actor,executor,stack,checked_at,seq FROM selected_groups
)
SELECT family,id,actor,executor,stack FROM combined ORDER BY checked_at,seq LIMIT 12`,
		app, contract.ModelGroupJobFamily, contract.ModelJobFamily, contract.StackLogFamily, claimAt, contract.WorkerTimestamp(now.Add(-5*time.Second)), configured)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	batch := []environmentWork{}
	for rows.Next() {
		item := environmentWork{claimAt: claimAt}
		if err := rows.Scan(&item.family, &item.id, &item.actor, &item.executor, &item.stack); err != nil {
			return nil, err
		}
		batch = append(batch, item)
	}
	return batch, rows.Err()
}

func (s Service) reconcileEnvironmentItem(ctx context.Context, app string, item environmentWork) error {
	switch item.family {
	case contract.ModelGroupJobFamily:
		return s.ReconcileGroupOutcome(ctx, app, item.id)
	case contract.StackLogFamily:
		return stack.New(s.Service).RefreshStackScript(ctx, app, item.stack, item.id)
	}
	return nil
}
