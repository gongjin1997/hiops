package engineering

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/httpx"
	"hiops/internal/recordformat"
	"log"
	"strings"

	"hiops/internal/deploy"
	"hiops/internal/node"
	"hiops/internal/release"
	"hiops/internal/store"
)

// ReliabilitySchema adds configurable service deploy timeout, the "unconfirmed"
// ("待核对") engineering item state, and per-item error isolation columns
// (Migration v142, Issues 25 & 27).
const ReliabilitySchema = `
ALTER TABLE delivery_services ADD COLUMN IF NOT EXISTS deploy_timeout integer;

DO $$
DECLARE c record;
BEGIN
  FOR c IN
    SELECT conname
    FROM pg_constraint
    WHERE conrelid = 'delivery_engineering_items'::regclass
      AND contype = 'c'
      AND pg_get_constraintdef(oid) LIKE '%state%'
  LOOP
    EXECUTE format('ALTER TABLE delivery_engineering_items DROP CONSTRAINT %I', c.conname);
  END LOOP;
END $$;

ALTER TABLE delivery_engineering_items
  ADD CONSTRAINT delivery_engineering_items_state_check
  CHECK (state IN ('waiting','dispatch','watch','unconfirmed','held','success','fail','cancel'));

ALTER TABLE delivery_engineering_items ADD COLUMN IF NOT EXISTS error_count integer NOT NULL DEFAULT 0;
ALTER TABLE delivery_engineering_items ADD COLUMN IF NOT EXISTS last_error text NOT NULL DEFAULT '';

DO $$
DECLARE idx record;
BEGIN
  FOR idx IN
    SELECT i.relname
    FROM pg_index x
    JOIN pg_class i ON i.oid = x.indexrelid
    JOIN pg_class t ON t.oid = x.indrelid
    JOIN pg_namespace n ON n.oid = t.relnamespace
    WHERE n.nspname = current_schema()
      AND t.relname = 'delivery_engineering_items'
      AND NOT x.indisprimary
      AND x.indpred IS NOT NULL
  LOOP
    EXECUTE format('DROP INDEX IF EXISTS %I', idx.relname);
  END LOOP;
END $$;

CREATE UNIQUE INDEX IF NOT EXISTS delivery_engineering_service_active
  ON delivery_engineering_items(service)
  WHERE state IN ('waiting','dispatch','watch','unconfirmed','held');

CREATE INDEX IF NOT EXISTS delivery_engineering_due
  ON delivery_engineering_items(due, run_id, position)
  WHERE state IN ('waiting','dispatch','watch','unconfirmed');
`

type engineeringItem struct {
	run, project, actor, stage, level, runState, service, state string
	stop, expired                                               bool
	errorCount                                                  int
	config, receipt                                             httpx.PortalInput
}

func readEngineeringItem(ctx context.Context, tx *sql.Tx) (engineeringItem, error) {
	var i engineeringItem
	var inputs, receipt []byte
	err := tx.QueryRowContext(ctx, `SELECT r.id,r.project,r.actor,r.stage,r.level,r.state,i.service,i.state,i.stop_after,i.inputs,i.receipt,coalesce(i.deadline<=clock_timestamp(),false),i.error_count
 FROM delivery_engineering_runs r JOIN delivery_engineering_items i ON i.run_id=r.id WHERE r.ended IS NULL AND i.state IN ('waiting','dispatch','watch','unconfirmed') AND i.due<=clock_timestamp()
 AND (i.state<>'waiting' OR NOT EXISTS(SELECT 1 FROM delivery_project_schedules sched WHERE sched.project_id=r.project AND sched.run_type LIKE 'paused/%'))
 AND (r.level='M3' OR NOT EXISTS(SELECT 1 FROM delivery_engineering_items p WHERE p.run_id=r.id AND p.position<i.position AND p.state NOT IN ('success','cancel','fail')))
 ORDER BY i.due,r.started,i.position LIMIT 1 FOR UPDATE OF r,i SKIP LOCKED`).Scan(&i.run, &i.project, &i.actor, &i.stage, &i.level, &i.runState, &i.service, &i.state, &i.stop, &inputs, &receipt, &i.expired, &i.errorCount)
	if err == nil {
		err = json.Unmarshal(inputs, &i.config)
	}
	if err == nil {
		err = json.Unmarshal(receipt, &i.receipt)
	}
	return i, err
}
func mapField(row httpx.PortalInput, key string) httpx.PortalInput {
	v, _ := row[key].(map[string]any)
	return v
}

func (s *Service) runtimeDeliveryScope(item engineeringItem) deploy.DeliveryRuntimeScope {
	action := httpx.PortalText(item.config, "runtimeWriteAction")
	path := engineeringAPI + "/start/" + item.stage
	validAction := action == path+"/single" || action == path+"/batch" ||
		item.stage == "deploy" && (action == engineeringServiceAPI+"/retry" || action == engineeringServiceAPI+"/retry/batch") ||
		item.stage == "start" && action == engineeringServiceAPI+"/dialingstart" ||
		item.stage == "test" && (action == engineeringServiceAPI+"/dialingtest" || action == engineeringServiceAPI+"/dialingtest/all")
	if !validAction {
		return deploy.DeliveryRuntimeScope{}
	}
	return deploy.DeliveryRuntimeScope{
		IACInstallMinion: s.IACInstallMinionBackend(),
		IACAgent:         s.IACAgentBackend(),
		Provider:         s.AppDeploy, Action: action, CredentialKey: s.Delivery.CredentialKey,
		Authorize: s.AuthorizeRuntimeGlobalWrite, Environment: s.LegacyProject(), EnvironmentApp: s.LegacyAppID(), AuthorizeDefaults: s.AuthorizeParameterDefaults,
		AuthorizeDeploymentDictionary: s.AuthorizeDeploymentDictionary,
		AuthorizeProtectedDefaults:    s.AuthorizeProtectedParameterDefaults, AuthorizeStackDeploy: s.AuthorizeDeploymentAction,
	}
}

const maxEngineeringItemErrors = 5

func engineeringItemBackoffSeconds(errCount int) int64 {
	if errCount < 1 {
		errCount = 1
	}
	shift := errCount - 1
	if shift > 5 {
		shift = 5
	}
	sec := int64(2) << uint(shift)
	if sec > 60 {
		return 60
	}
	return sec
}

func truncateEngineeringError(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= 1000 {
		return s
	}
	return s[:997] + "..."
}

func (s *Service) ProcessEngineering(ctx context.Context) (bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	item, readErr := readEngineeringItem(ctx, tx)
	if errors.Is(readErr, sql.ErrNoRows) {
		if e := tx.Rollback(); e != nil {
			return false, e
		}
		return s.scheduleNextEngineering(ctx)
	}
	if readErr != nil && item.run == "" {
		return false, readErr
	}
	var worked bool
	var procErr error
	if readErr != nil {
		procErr = fmt.Errorf("工程条目输入或回执 JSON 解析失败（运行 %s / 服务 %s）：%w", item.run, item.service, readErr)
	} else {
		worked, procErr = s.executeEngineeringItem(ctx, tx, item)
	}
	if procErr != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		_ = tx.Rollback()
		log.Printf("engineering item error project=%s run=%s service=%s stage=%s state=%s: %v",
			item.project, item.run, item.service, item.stage, item.state, procErr)
		if recErr := s.recordEngineeringItemError(ctx, item, procErr); recErr != nil {
			log.Printf("engineering item record-error project=%s run=%s service=%s: %v",
				item.project, item.run, item.service, recErr)
		}
		// Isolate error to this item so sibling items advance immediately in the
		// same poll round without triggering environment-wide scheduler backoff (问题 27).
		return true, nil
	}
	return worked, nil
}

func (s *Service) recordEngineeringItemError(ctx context.Context, item engineeringItem, cause error) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var currentState string
	var currentCount int
	err = tx.QueryRowContext(ctx, `SELECT state, error_count FROM delivery_engineering_items
 WHERE run_id=$1 AND service=$2 FOR UPDATE`, item.run, item.service).Scan(&currentState, &currentCount)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	newCount := currentCount + 1
	errMsg := truncateEngineeringError(fmt.Sprintf("运行 %s / 服务 %s：%s", item.run, item.service, cause.Error()))
	if newCount >= maxEngineeringItemErrors {
		detail := truncateEngineeringError(fmt.Sprintf("工程条目（运行 %s / 服务 %s）连续处理失败 %d 次，已转待核对需人工处理：%s",
			item.run, item.service, newCount, cause.Error()))
		log.Printf("engineering item manual_intervention project=%s run=%s service=%s errors=%d detail=%s",
			item.project, item.run, item.service, newCount, detail)
		receipt := item.receipt
		if receipt == nil {
			receipt = httpx.PortalInput{}
		}
		receipt["unconfirmed"] = true
		receipt["manualIntervention"] = true
		if _, err := tx.ExecContext(ctx, `UPDATE delivery_engineering_items
 SET state='unconfirmed', error_count=$3, last_error=$4, detail=$5, receipt=$6,
     due=clock_timestamp()+interval '1 hour'
 WHERE run_id=$1 AND service=$2`, item.run, item.service, newCount, errMsg, detail, Marshal(receipt)); err != nil {
			return err
		}
		if item.stage != "" {
			if err := writeEngineeringLog(ctx, tx, item.service, item.stage, "unconfirmed", detail, item.actor, receipt); err != nil {
				return err
			}
		}
		return tx.Commit()
	}
	backoff := engineeringItemBackoffSeconds(newCount)
	if _, err := tx.ExecContext(ctx, `UPDATE delivery_engineering_items
 SET error_count=$3, last_error=$4, due=clock_timestamp()+make_interval(secs=>$5::double precision)
 WHERE run_id=$1 AND service=$2`, item.run, item.service, newCount, errMsg, backoff); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) executeEngineeringItem(ctx context.Context, tx *sql.Tx, item engineeringItem) (bool, error) {
	var err error
	if item.state == "dispatch" {
		return s.reconcileEngineeringDispatch(ctx, tx, item)
	}
	if item.state == "waiting" {
		var serviceState string
		if err = tx.QueryRowContext(ctx, "SELECT status FROM delivery_service_logs WHERE id=$1 FOR UPDATE", item.service).Scan(&serviceState); err != nil {
			return false, err
		}
		if serviceState == "cancel" {
			if err = s.completeEngineering(ctx, tx, item, "cancel", "已被服务操作取消", nil); err != nil {
				return false, err
			}
			return true, tx.Commit()
		}
	}
	if item.state == "watch" || item.state == "unconfirmed" {
		return s.watchEngineering(ctx, tx, item)
	}
	if e := release.AuthorizeChange(ctx, tx, s.LegacyProject(), item.actor, "operator"); e != nil {
		err = s.completeEngineering(ctx, tx, item, "fail", "提交人的环境权限已经撤销", nil)
		if err != nil {
			return false, err
		}
		return true, tx.Commit()
	}
	if item.stage != "deploy" {
		return s.checkEngineering(ctx, tx, item)
	}
	params := mapField(item.config, "params")
	deployMode := strings.ToLower(strings.TrimSpace(httpx.PortalText(params, "deployMode")))
	native := mapField(params, "goRelease")
	if deployMode == "release" || (deployMode == "" && native != nil) {
		if native == nil {
			return s.failEngineering(ctx, tx, item, "按发布部署的服务缺少 goRelease 配置")
		}
		blob, _ := json.Marshal(native)
		var input release.ReleaseInput
		if json.Unmarshal(blob, &input) != nil {
			return s.failEngineering(ctx, tx, item, "Go 发布配置（goRelease）格式无效")
		}
		if strings.TrimSpace(input.Name) == "" {
			input.Name = httpx.PortalText(item.config, "name")
		}
		if strings.TrimSpace(input.Application) == "" {
			input.Application = httpx.PortalText(item.config, "app")
		}
		// Tidy the input the same way a release created on the release page is tidied:
		// trimmed fields, duplicate or blank nodes dropped, and a message naming the bad field.
		if e := release.NormalizeReleaseInput(&input); e != nil {
			return s.failEngineering(ctx, tx, item, "Go 发布配置不完整："+engineeringErrorMessage(e))
		}
		if _, err = tx.ExecContext(ctx, "SAVEPOINT reserve_native"); err != nil {
			return false, err
		}
		id, _, e := s.ReserveRelease(ctx, tx, s.LegacyProject(), item.actor, "delivery:"+item.run+":"+item.service, store.TokenDigest(string(blob)), input)
		if e != nil {
			if _, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT reserve_native"); err != nil {
				return false, err
			}
			// A rejected release says why (missing artifact, node in another environment, no
			// permission). Anything else is a passing database problem: return it so the item
			// is retried with backoff instead of being failed for good.
			var denied *httpx.ReleaseError
			if !errors.As(e, &denied) {
				return false, e
			}
			return s.failEngineering(ctx, tx, item, "Go 发布未能登记："+denied.Message)
		}
		err = s.scheduleEngineeringWatch(ctx, tx, item, httpx.PortalInput{"provider": httpx.LegacyWatchProvider, "releaseId": id}, "节点发布已登记")
		if err != nil {
			return false, err
		}
		return true, tx.Commit()
	}
	targetEnv := strings.TrimSpace(httpx.PortalText(params, "targetEnvironment"))
	if targetEnv == "" {
		targetEnv = strings.TrimSpace(httpx.PortalText(params, "environment"))
	}
	changePlanID := strings.TrimSpace(httpx.PortalText(params, "changePlanId"))
	switch strings.ToLower(httpx.PortalText(item.config, "kind")) {
	case "appdeploy":
		values := splitEngineeringInput(params["serviceConfig"])
		app := historicalText(params, "appid", "appId")
		if app == "" {
			app = s.LegacyAppID()
		}
		if app != s.LegacyAppID() && app != httpx.PortalText(item.config, "app") {
			return s.failEngineering(ctx, tx, item, "模板参数不属于已登记应用")
		}
		model := httpx.PortalText(params, "id")
		if model == "" {
			model = httpx.PortalText(item.config, "model")
		}
		name := httpx.PortalText(item.config, "name")
		region := httpx.PortalText(params, "regions")
		if region == "" {
			region = app
		}
		if _, err = tx.ExecContext(ctx, "SAVEPOINT invoke_model"); err != nil {
			return false, err
		}
		var id, status string
		var e error
		provider, templateType := "appDeploy", "model"
		runtime := s.runtimeDeliveryScope(item)
		runtime.DeclaredTarget = targetEnv
		runtime.ChangePlanID = changePlanID
		runtime.DeployTimeoutSeconds = engineeringDeployTimeoutSeconds(item.config)
		runtime.AuthorizeProtectedTarget = func(callCtx context.Context, _ *sql.Tx, declaredTarget, cid string, hosts []string, allowEmptyHosts, hasDynamicHosts bool) (string, string, error) {
			if !allowEmptyHosts && len(hosts) == 0 && !hasDynamicHosts {
				return "", "", &httpx.ReleaseError{Status: 422, Message: "没有解析出要部署的主机"}
			}
			if err := node.RequireHostsInEnvironment(callCtx, s.controlDB(), s.LegacyProject(), hosts, s.DB); err != nil {
				return "", "", err
			}
			return declaredTarget, cid, nil
		}
		if runtime.Action != "" {
			runtime.ModelFileApproval, err = s.openEngineeringFileApproval(ctx, tx, item)
			if errors.Is(err, errEngineeringFileGraphBusy) {
				return false, nil
			}
			if err != nil {
				if _, e = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT invoke_model"); e != nil {
					return false, e
				}
				var denied *httpx.ReleaseError
				if errors.As(err, &denied) {
					return s.failEngineering(ctx, tx, item, denied.Message)
				}
				return false, err
			}
		}
		if strings.EqualFold(httpx.PortalText(params, "templateType"), "groupModel") {
			provider, templateType = "appDeployGroup", "groupModel"
			id, status, e = deploy.RunDeliveryGroupWithRuntime(ctx, tx, app, item.actor, model, name+"-"+item.run, values, runtime)
		} else {
			id, status, e = deploy.RunDeliveryModelWithRuntime(ctx, tx, app, item.actor, model, name, region, values, runtime)
		}
		if e != nil {
			if _, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT invoke_model"); err != nil {
				return false, err
			}
			return s.failEngineering(ctx, tx, item, "应用模板执行失败："+e.Error())
		}
		receipt := httpx.PortalInput{"provider": provider, "appId": app, "appid": app, "templateType": templateType}
		if provider == "appDeployGroup" {
			receipt["id"] = id
		} else {
			receipt["jobId"] = id
		}
		if status == "success" {
			err = s.completeEngineering(ctx, tx, item, "success", "应用模板作业已成功", receipt)
		} else if status == "fail" || status == "stop" {
			err = s.completeEngineering(ctx, tx, item, "fail", "应用模板作业未完成", receipt)
		} else {
			err = s.scheduleEngineeringWatch(ctx, tx, item, receipt, "应用模板作业执行中")
		}
		if err != nil {
			return false, err
		}
		return true, tx.Commit()
	case "iac":
		return s.failEngineering(ctx, tx, item, "已移除外部 IaC 平台依赖，请改用原生部署模板或 Go 发布目标")
	default:
		return s.failEngineering(ctx, tx, item, "该服务没有适用的部署执行器")
	}
}
func Marshal(v any) string { b, _ := json.Marshal(v); return string(b) }
func (s *Service) failEngineering(ctx context.Context, tx *sql.Tx, i engineeringItem, message string) (bool, error) {
	if e := s.completeEngineering(ctx, tx, i, "fail", message, i.receipt); e != nil {
		return false, e
	}
	return true, tx.Commit()
}
func engineeringDeployTimeoutSeconds(inputs httpx.PortalInput) int64 {
	if t := engineeringStageSeconds(inputs, "deploy", "timeout"); t >= 1 && t <= 604800 {
		return t
	}
	params := mapField(inputs, "params")
	for _, key := range []string{"deployTimeout", "timeOut", "timeout"} {
		if t := Int(params[key]); t >= 1 && t <= 604800 {
			return t
		}
	}
	return 3600
}

func (s *Service) scheduleEngineeringWatch(ctx context.Context, tx *sql.Tx, i engineeringItem, receipt httpx.PortalInput, message string) error {
	interval := engineeringPollSeconds(i)
	var timeout int64
	if i.stage == "deploy" {
		timeout = engineeringDeployTimeoutSeconds(i.config)
	} else {
		timeout = engineeringStageSeconds(i.config, i.stage, "timeout")
	}
	if i.stage == "test" {
		max := engineeringStageSeconds(i.config, i.stage, "maxtime")
		if max > 0 && max <= 604800/interval {
			timeout = interval * max
		}
	}
	if timeout < 1 || timeout > 604800 {
		timeout = 3600
	}
	_, e := tx.ExecContext(ctx, `UPDATE delivery_engineering_items SET state='watch',due=clock_timestamp()+make_interval(secs=>$6::double precision),
 deadline=coalesce(deadline,clock_timestamp()+make_interval(secs=>$5::double precision)),receipt=$3,detail=$4,error_count=0,last_error='' WHERE run_id=$1 AND service=$2`, i.run, i.service, Marshal(receipt), message, timeout, interval)
	if e != nil {
		return e
	}
	return writeEngineeringLog(ctx, tx, i.service, i.stage, "run", message, i.actor, receipt)
}

// pauseEngineeringSchedule stops a project's scheduled batch after one of its services fails and
// records which service stopped it and why, so the paused schedule never reads as a silent stop.
func pauseEngineeringSchedule(ctx context.Context, tx *sql.Tx, project, service, what string) error {
	_, err := tx.ExecContext(ctx, `UPDATE delivery_project_schedules SET run_type='paused/runBatch',
 pause_reason='服务「'||coalesce((SELECT nullif(service_name,'') FROM delivery_service_logs WHERE id=$2),$2)||'」'||$3
 WHERE project_id=$1 AND run_type='runBatch'`, project, service, what)
	return err
}

func (s *Service) completeEngineering(ctx context.Context, tx *sql.Tx, i engineeringItem, state, message string, receipt httpx.PortalInput) error {
	out := state
	if state == "success" && i.stop && i.level != "M3" && i.runState != "cancelling" {
		var next bool
		if e := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM delivery_engineering_items WHERE run_id=$1 AND service<>$2 AND state='waiting')`, i.run, i.service).Scan(&next); e != nil {
			return e
		}
		if next {
			out = "held"
		}
	}
	if receipt == nil {
		receipt = httpx.PortalInput{}
	}
	if _, e := tx.ExecContext(ctx, "UPDATE delivery_engineering_items SET state=$3,detail=$4,receipt=$5,error_count=0,last_error='' WHERE run_id=$1 AND service=$2", i.run, i.service, out, message, Marshal(receipt)); e != nil {
		return e
	}
	if e := writeEngineeringLog(ctx, tx, i.service, i.stage, state, message, i.actor, receipt); e != nil {
		return e
	}
	if out == "fail" {
		if e := pauseEngineeringSchedule(ctx, tx, i.project, i.service, "失败："+message); e != nil {
			return e
		}
	}
	if out == "fail" && i.level != "M3" {
		rows, e := tx.QueryContext(ctx, "UPDATE delivery_engineering_items SET state='cancel',detail='前置服务失败' WHERE run_id=$1 AND state='waiting' RETURNING service", i.run)
		if e != nil {
			return e
		}
		ids := []string{}
		for rows.Next() {
			var id string
			if e = rows.Scan(&id); e != nil {
				rows.Close()
				return e
			}
			ids = append(ids, id)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return e
		}
		for _, id := range ids {
			if e = writeEngineeringLog(ctx, tx, id, i.stage, "cancel", "前置服务失败", i.actor, nil); e != nil {
				return e
			}
		}
	}
	if e := finishEngineeringRun(ctx, tx, i.run); e != nil {
		return e
	}
	return nil
}
func (s *Service) watchEngineering(ctx context.Context, tx *sql.Tx, i engineeringItem) (bool, error) {
	// An unconfirmed item with no external provider receipt (e.g. dispatch crash
	// before receipt registration) must stay unconfirmed until manually reconciled
	// rather than being auto-failed.
	if i.state == "unconfirmed" && httpx.PortalText(i.receipt, "provider") == "" {
		_, e := tx.ExecContext(ctx, "UPDATE delivery_engineering_items SET due=clock_timestamp()+interval '60 seconds' WHERE run_id=$1 AND service=$2", i.run, i.service)
		if e != nil {
			return false, e
		}
		return false, tx.Commit()
	}
	state, message, e := s.engineeringReceipt(ctx, tx, i.receipt)
	if e != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if i.state == "watch" && i.expired && !isScheduledServiceCheckReceipt(i.receipt) {
			return s.expireEngineeringWatch(ctx, tx, i)
		}
		_, e = tx.ExecContext(ctx, "UPDATE delivery_engineering_items SET due=clock_timestamp()+interval '10 seconds',detail=$3 WHERE run_id=$1 AND service=$2", i.run, i.service, "等待提供方回执")
		if e != nil {
			return false, e
		}
		return false, tx.Commit()
	}
	if state == "run" {
		if i.state == "watch" && i.expired && !isScheduledServiceCheckReceipt(i.receipt) {
			return s.expireEngineeringWatch(ctx, tx, i)
		}
		_, e = tx.ExecContext(ctx, "UPDATE delivery_engineering_items SET due=clock_timestamp()+make_interval(secs=>$3::double precision),error_count=0,last_error='' WHERE run_id=$1 AND service=$2", i.run, i.service, engineeringPollSeconds(i))
		if e != nil {
			return false, e
		}
		return false, tx.Commit()
	}
	if i.state == "unconfirmed" {
		if i.receipt == nil {
			i.receipt = httpx.PortalInput{}
		}
		delete(i.receipt, "unconfirmed")
		i.receipt["reconciled"] = true
	}
	if i.runState == "cancelling" && state == "fail" && httpx.PortalText(i.receipt, "localCancelled") == "true" {
		state, message = "cancel", "工程已取消在途本地部署作业"
	}
	e = s.advanceEngineeringCheck(ctx, tx, i, state, message)
	if e != nil {
		return false, e
	}
	return true, tx.Commit()
}

func (s *Service) expireEngineeringWatch(ctx context.Context, tx *sql.Tx, i engineeringItem) (bool, error) {
	return s.markEngineeringUnconfirmed(ctx, tx, i, "等待执行方回执超时，已标记待核对并继续跟踪关联作业")
}

// markEngineeringUnconfirmed transitions an item and its service log into the
// "unconfirmed" ("待核对") state without failing or cancelling subsequent items,
// keeping the item scheduled for polling so any eventual terminal outcome from
// the underlying job/release always writes back cleanly (方案 3.8, 问题 25).
func (s *Service) markEngineeringUnconfirmed(ctx context.Context, tx *sql.Tx, i engineeringItem, message string) (bool, error) {
	if i.receipt == nil {
		i.receipt = httpx.PortalInput{}
	}
	i.receipt["unconfirmed"] = true
	interval := engineeringPollSeconds(i)
	if _, e := tx.ExecContext(ctx, `UPDATE delivery_engineering_items
 SET state='unconfirmed',due=clock_timestamp()+make_interval(secs=>$5::double precision),receipt=$3,detail=$4
 WHERE run_id=$1 AND service=$2`, i.run, i.service, Marshal(i.receipt), message, interval); e != nil {
		return false, e
	}
	if e := writeEngineeringLog(ctx, tx, i.service, i.stage, "unconfirmed", message, i.actor, i.receipt); e != nil {
		return false, e
	}
	return true, tx.Commit()
}

func (s *Service) engineeringReceipt(ctx context.Context, tx *sql.Tx, receipt httpx.PortalInput) (string, string, error) {
	return s.engineeringReceiptForEnv(ctx, tx, s.LegacyProject(), s.LegacyAppID(), receipt)
}

func (s *Service) engineeringReceiptForEnv(ctx context.Context, tx *sql.Tx, project, defaultApp string, receipt httpx.PortalInput) (string, string, error) {
	var status string
	switch httpx.PortalText(receipt, "provider") {
	case "service_check":
		return s.watchEngineeringServiceChecks(ctx, tx, receipt)
	case "checks":
		results, _ := receipt["checks"].([]any)
		pending := false
		for _, v := range results {
			check, _ := v.(map[string]any)
			state, msg, err := s.engineeringReceiptForEnv(ctx, tx, project, defaultApp, check)
			if err != nil {
				return "", "", err
			}
			if state == "fail" || state == "cancel" {
				return state, msg, nil
			}
			if state == "run" {
				pending = true
			}
		}
		if pending {
			return "run", "等待检查任务完成", nil
		}
		return "success", "全部检查已完成", nil
	case httpx.LegacyWatchProvider, recordformat.V1().Receipt.Provider:
		e := tx.QueryRowContext(ctx, "SELECT status FROM release_records WHERE id=$1 AND project_id=$2", httpx.PortalText(receipt, "releaseId"), project).Scan(&status)
		if e != nil {
			return "", "", e
		}
	case "appDeploy", "appDeployGroup":
		app := httpx.PortalText(receipt, "appId")
		if app == "" {
			app = defaultApp
		}
		family, id := "dp_appmodel_job_t", httpx.PortalText(receipt, "jobId")
		if httpx.PortalText(receipt, "provider") == "appDeployGroup" {
			family = "dp_appmodelgroupjob_t"
			id = historicalText(receipt, "id", "jobId")
		}
		var e error
		if family == "dp_appmodelgroupjob_t" {
			e = tx.QueryRowContext(ctx, `SELECT coalesce(payload->>'status','') FROM deploy_run_group_stacks WHERE id=$1 AND payload->>'appId'=$2`, id, app).Scan(&status)
		} else {
			e = tx.QueryRowContext(ctx, `SELECT coalesce(payload->>'status','') FROM deploy_stacks WHERE family=$1 AND id=$2 AND payload->>'appId'=$3`, family, id, app).Scan(&status)
		}
		if e != nil {
			return "", "", e
		}
	default:
		return "fail", "没有可核对的部署回执", nil
	}
	switch strings.ToLower(status) {
	case "success", "succeeded", "complete", "completed":
		return "success", "执行方已确认成功", nil
	case "cancel", "cancelled":
		return "cancel", "执行方已确认取消", nil
	case "failed", "fail", "error", "failure", "stop", "timeout", "manual_intervention":
		return "fail", "执行方报告失败或已停止", nil
	default:
		return "run", "执行方处理中", nil
	}
}
func (s *Service) checkEngineering(ctx context.Context, tx *sql.Tx, i engineeringItem) (bool, error) {
	serviceChecks, err := s.resolveEngineeringServiceChecks(ctx, tx, i)
	if err != nil {
		return false, err
	}
	if len(serviceChecks) > 0 {
		return s.runEngineeringServiceChecks(ctx, tx, i, serviceChecks)
	}
	options := mapField(mapField(i.config, i.stage), "config")
	receipt := httpx.PortalInput{"provider": "checks", "checks": []any{}, "attempt": Int(i.receipt["attempt"]) + 1}
	var probe httpx.PortalInput
	if i.stage == "start" && (strings.EqualFold(httpx.PortalText(options, "testType"), httpx.LegacyProbeType) || strings.EqualFold(httpx.PortalText(options, "testType"), recordformat.V1().Execution.Probe)) {
		probe = options
	}
	if i.stage == "test" && (httpx.PortalText(options, httpx.LegacyProbeTestConfigKey) == "require" || httpx.PortalText(options, recordformat.V1().Execution.ProbeConfig) == "require") {
		probe = mapField(options, httpx.LegacyProbeTestKey)
		if probe == nil {
			probe = mapField(options, recordformat.V1().Execution.ProbeTest)
		}
		if probe == nil {
			return s.suspendEngineeringPendingChecks(ctx, tx, i, nil, serviceCheckPendingMessage)
		}
	}
	needsScript := i.stage == "test" && httpx.PortalText(options, "scriptTestConfig") == "require"
	if probe == nil {
		if needsScript {
			if err := s.runEngineeringScriptCheck(ctx, tx, i, receipt); err != nil {
				return false, err
			}
			return true, tx.Commit()
		}
		receipt["skipped"] = true
		if err := s.completeEngineering(ctx, tx, i, "success", "当前阶段没有配置检查项", receipt); err != nil {
			return false, err
		}
		return true, tx.Commit()
	}
	return s.suspendEngineeringPendingChecks(ctx, tx, i, nil, serviceCheckPendingMessage)
}

func engineeringPollSeconds(i engineeringItem) int64 {
	seconds := engineeringStageSeconds(i.config, i.stage, "interval")
	if seconds < 1 || seconds > 604800 {
		return 2
	}
	return seconds
}

func engineeringStageSeconds(inputs httpx.PortalInput, stage, key string) int64 {
	document := mapField(inputs, stage)
	if stage == "start" {
		if value := mapField(document, "config")[key]; value != nil {
			return Int(value)
		}
	}
	return Int(document[key])
}
