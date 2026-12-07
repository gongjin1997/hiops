package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"liveops/internal/legacyappmodel"
)

type engineeringItem struct {
	run, project, actor, stage, level, runState, service, state string
	stop, expired                                               bool
	config, receipt                                             portalInput
}

func readEngineeringItem(ctx context.Context, tx *sql.Tx) (engineeringItem, error) {
	var i engineeringItem
	var inputs, receipt []byte
	err := tx.QueryRowContext(ctx, `SELECT r.id,r.project,r.actor,r.stage,r.level,r.state,i.service,i.state,i.stop_after,i.inputs,i.receipt,coalesce(i.deadline<=clock_timestamp(),false)
 FROM liveops_engineering_runs r JOIN liveops_engineering_items i ON i.run_id=r.id WHERE r.ended IS NULL AND i.state IN ('waiting','dispatch','watch') AND i.due<=clock_timestamp()
 AND (i.state<>'waiting' OR NOT EXISTS(SELECT 1 FROM legacy_deploy_schedule sched WHERE sched.project_id=r.project AND sched.run_type LIKE 'paused/%'))
 AND (r.level='M3' OR NOT EXISTS(SELECT 1 FROM liveops_engineering_items p WHERE p.run_id=r.id AND p.position<i.position AND p.state NOT IN ('success','cancel','fail')))
 ORDER BY i.due,r.started,i.position LIMIT 1 FOR UPDATE OF r,i SKIP LOCKED`).Scan(&i.run, &i.project, &i.actor, &i.stage, &i.level, &i.runState, &i.service, &i.state, &i.stop, &inputs, &receipt, &i.expired)
	if err == nil {
		err = json.Unmarshal(inputs, &i.config)
	}
	if err == nil {
		err = json.Unmarshal(receipt, &i.receipt)
	}
	return i, err
}
func mapField(row portalInput, key string) portalInput { v, _ := row[key].(map[string]any); return v }

func (s *Server) runtimeDeliveryScope(item engineeringItem) legacyappmodel.DeliveryRuntimeScope {
	action := portalText(item.config, "runtimeWriteAction")
	path := engineeringAPI + "/start/" + item.stage
	validAction := action == path+"/single" || action == path+"/batch" ||
		item.stage == "deploy" && (action == engineeringServiceAPI+"/retry" || action == engineeringServiceAPI+"/retry/batch") ||
		item.stage == "start" && action == engineeringServiceAPI+"/dialingstart" ||
		item.stage == "test" && (action == engineeringServiceAPI+"/dialingtest" || action == engineeringServiceAPI+"/dialingtest/all")
	if !validAction {
		return legacyappmodel.DeliveryRuntimeScope{}
	}
	return legacyappmodel.DeliveryRuntimeScope{
		IACInstallMinion: s.iacInstallMinionBackend(),
		IACAgent:         s.iacAgentBackend(),
		Provider:         s.options.AppDeploy, Action: action, CredentialKey: s.options.Delivery.CredentialKey,
		Authorize: s.authorizeRuntimeGlobalWrite, Environment: s.legacyProject(), EnvironmentApp: s.legacyAppID(), AuthorizeDefaults: s.authorizeParameterDefaults,
		AuthorizeDeploymentDictionary: s.authorizeDeploymentDictionary,
		AuthorizeProtectedDefaults:    s.authorizeProtectedParameterDefaults, AuthorizeMaster: s.authorizeDeploymentMasterReport, AuthorizeCSBStack: s.authorizeDeploymentAction,
	}
}
func (s *Server) processEngineering(ctx context.Context) (bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	item, err := readEngineeringItem(ctx, tx)
	if errors.Is(err, sql.ErrNoRows) {
		if e := tx.Rollback(); e != nil {
			return false, e
		}
		resumed, e := s.scheduleHistoricalFollowup(ctx)
		if e != nil || resumed {
			return resumed, e
		}
		advanced, e := s.refreshScheduledEngineeringHistory(ctx)
		if e != nil {
			return false, e
		}
		scheduled, e := s.scheduleNextEngineering(ctx)
		if e != nil || advanced || scheduled {
			return advanced || scheduled, e
		}
		return s.refreshEngineeringSingleHistory(ctx)
	}
	if err != nil {
		return false, err
	}
	if item.state == "dispatch" {
		return s.reconcileEngineeringDispatch(ctx, tx, item)
	}
	if item.state == "waiting" {
		var serviceState string
		if err = tx.QueryRowContext(ctx, "SELECT status FROM legacy_deploy_service_log WHERE id=$1 FOR UPDATE", item.service).Scan(&serviceState); err != nil {
			return false, err
		}
		if serviceState == "cancel" {
			if err = s.completeEngineering(ctx, tx, item, "cancel", "已被服务操作取消", nil); err != nil {
				return false, err
			}
			return true, tx.Commit()
		}
	}
	if item.state == "watch" {
		return s.watchEngineering(ctx, tx, item)
	}
	if e := authorizeChange(ctx, tx, s.legacyProject(), item.actor, "operator"); e != nil {
		err = s.completeEngineering(ctx, tx, item, "fail", "提交人的环境权限已经撤销", nil)
		if err != nil {
			return false, err
		}
		return true, tx.Commit()
	}
	if err = allowDeploy(ctx, tx, s.legacyProject(), portalText(item.config, "app"), item.actor); err != nil {
		err = s.completeEngineering(ctx, tx, item, "fail", "提交人的应用部署权限已经撤销", nil)
		if err != nil {
			return false, err
		}
		return true, tx.Commit()
	}
	if item.stage != "deploy" {
		return s.checkEngineering(ctx, tx, item)
	}
	params := mapField(item.config, "params")
	native := mapField(params, "goRelease")
	if native != nil {
		blob, _ := json.Marshal(native)
		var input releaseInput
		if json.Unmarshal(blob, &input) != nil || input.ArtifactID == "" || input.ConfigVersionID == "" || input.Environment == "" || len(input.NodeIDs) == 0 {
			return s.failEngineering(ctx, tx, item, "Go 发布缺少制品、配置版本、部署目标或节点")
		}
		if input.Name == "" {
			input.Name = portalText(item.config, "name")
		}
		if input.Application == "" {
			input.Application = portalText(item.config, "app")
		}
		if _, err = tx.ExecContext(ctx, "SAVEPOINT reserve_native"); err != nil {
			return false, err
		}
		id, _, e := s.reserveRelease(ctx, tx, s.legacyProject(), item.actor, "delivery:"+item.run+":"+item.service, tokenDigest(string(blob)), input)
		if e != nil {
			if _, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT reserve_native"); err != nil {
				return false, err
			}
			return s.failEngineering(ctx, tx, item, "Go 发布未获准或绑定的制品和节点不可用")
		}
		err = s.scheduleEngineeringWatch(ctx, tx, item, portalInput{"provider": "liveops", "releaseId": id}, "节点发布已登记")
		if err != nil {
			return false, err
		}
		return true, tx.Commit()
	}
	switch strings.ToLower(portalText(item.config, "kind")) {
	case "appdeploy":
		values := splitEngineeringInput(params["serviceConfig"])
		app := historicalText(params, "appid", "appId")
		if app == "" {
			app = s.legacyAppID()
		}
		if app != s.legacyAppID() && app != portalText(item.config, "app") {
			return s.failEngineering(ctx, tx, item, "模板参数不属于已登记应用")
		}
		model := portalText(params, "id")
		if model == "" {
			model = portalText(item.config, "model")
		}
		name := portalText(item.config, "name")
		region := portalText(params, "regions")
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
		if runtime.Action != "" {
			runtime.ModelFileApproval, err = s.openEngineeringFileApproval(ctx, tx, item)
			if errors.Is(err, errEngineeringFileGraphBusy) {
				return false, nil
			}
			if err != nil {
				if _, e = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT invoke_model"); e != nil {
					return false, e
				}
				var denied *releaseError
				if errors.As(err, &denied) {
					return s.failEngineering(ctx, tx, item, denied.message)
				}
				return false, err
			}
		}
		if strings.EqualFold(portalText(params, "templateType"), "groupModel") {
			provider, templateType = "appDeployGroup", "groupModel"
			id, status, e = legacyappmodel.RunDeliveryGroupWithRuntime(ctx, tx, app, item.actor, model, name+"-"+item.run, values, runtime)
		} else {
			id, status, e = legacyappmodel.RunDeliveryModelWithRuntime(ctx, tx, app, item.actor, model, name, region, values, runtime)
		}
		if e != nil {
			if _, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT invoke_model"); err != nil {
				return false, err
			}
			return s.failEngineering(ctx, tx, item, "应用模板执行失败："+e.Error())
		}
		receipt := portalInput{"provider": provider, "appId": app, "appid": app, "templateType": templateType}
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
		if s.options.IaCProvider == nil {
			return s.failEngineering(ctx, tx, item, "环境尚未登记 IaC 提供方或 Go 发布目标")
		}
		receipt := portalInput{"provider": "iac", "name": portalText(item.config, "name"), "requestId": item.run + "/" + item.service}
		if _, err = tx.ExecContext(ctx, `UPDATE liveops_engineering_items SET state='dispatch',due=clock_timestamp()+interval '3 minutes',receipt=$3 WHERE run_id=$1 AND service=$2`, item.run, item.service, marshalEngineering(receipt)); err != nil {
			return false, err
		}
		if err = writeEngineeringLog(ctx, tx, item.service, "deploy", "run", "正在提交已登记模板", item.actor, receipt); err != nil {
			return false, err
		}
		if err = tx.Commit(); err != nil {
			return false, err
		}
		return true, s.dispatchEngineeringIaC(ctx, item, receipt)
	default:
		return s.failEngineering(ctx, tx, item, "该服务没有适用的部署执行器")
	}
}
func marshalEngineering(v any) string { b, _ := json.Marshal(v); return string(b) }
func (s *Server) failEngineering(ctx context.Context, tx *sql.Tx, i engineeringItem, message string) (bool, error) {
	if e := s.completeEngineering(ctx, tx, i, "fail", message, i.receipt); e != nil {
		return false, e
	}
	return true, tx.Commit()
}
func (s *Server) scheduleEngineeringWatch(ctx context.Context, tx *sql.Tx, i engineeringItem, receipt portalInput, message string) error {
	interval := engineeringPollSeconds(i)
	timeout := engineeringStageSeconds(i.config, i.stage, "timeout")
	if i.stage == "test" {
		max := engineeringStageSeconds(i.config, i.stage, "maxtime")
		if max > 0 && max <= 604800/interval {
			timeout = interval * max
		}
	}
	if timeout < 1 || timeout > 604800 {
		timeout = 3600
	}
	_, e := tx.ExecContext(ctx, `UPDATE liveops_engineering_items SET state='watch',due=clock_timestamp()+make_interval(secs=>$6::double precision),
 deadline=coalesce(deadline,clock_timestamp()+make_interval(secs=>$5::double precision)),receipt=$3,detail=$4 WHERE run_id=$1 AND service=$2`, i.run, i.service, marshalEngineering(receipt), message, timeout, interval)
	if e != nil {
		return e
	}
	return writeEngineeringLog(ctx, tx, i.service, i.stage, "run", message, i.actor, receipt)
}
func (s *Server) completeEngineering(ctx context.Context, tx *sql.Tx, i engineeringItem, state, message string, receipt portalInput) error {
	out := state
	if state == "success" && i.stop && i.level != "M3" && i.runState != "cancelling" {
		var next bool
		if e := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_engineering_items WHERE run_id=$1 AND service<>$2 AND state='waiting')`, i.run, i.service).Scan(&next); e != nil {
			return e
		}
		if next {
			out = "held"
		}
	}
	if receipt == nil {
		receipt = portalInput{}
	}
	if _, e := tx.ExecContext(ctx, "UPDATE liveops_engineering_items SET state=$3,detail=$4,receipt=$5 WHERE run_id=$1 AND service=$2", i.run, i.service, out, message, marshalEngineering(receipt)); e != nil {
		return e
	}
	if e := writeEngineeringLog(ctx, tx, i.service, i.stage, state, message, i.actor, receipt); e != nil {
		return e
	}
	if out == "fail" {
		if _, e := tx.ExecContext(ctx, "UPDATE legacy_deploy_schedule SET run_type='paused/runBatch' WHERE project_id=$1 AND run_type='runBatch'", i.project); e != nil {
			return e
		}
	}
	if out == "fail" && i.level != "M3" {
		rows, e := tx.QueryContext(ctx, "UPDATE liveops_engineering_items SET state='cancel',detail='前置服务失败' WHERE run_id=$1 AND state='waiting' RETURNING service", i.run)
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
	if out == "success" && i.runState != "cancelling" && i.stage != "test" &&
		i.config["legacyFollowup"] == true && mapField(receipt, "oldStartup") == nil {
		h := engineeringHistory{stage: i.stage, project: i.project, app: portalText(i.config, "app")}
		return s.planHistoricalEngineeringNext(ctx, tx, h, i.service, i.actor, false, i.run)
	}
	return nil
}
func (s *Server) dispatchEngineeringIaC(ctx context.Context, i engineeringItem, receipt portalInput) error {
	model := portalText(i.config, "model")
	params := mapField(i.config, "params")
	version := portalText(params, "version")
	detail, err := s.options.IaCProvider.Do(ctx, "GET", "/rest/v2/template/detail", url.Values{"id": {model}, "versionid": {model + version}}, nil)
	message := "IaC 提供方未返回可部署的模板"
	confirmed := false
	content := mapField(mapField(detail, "data"), "content")
	if err == nil && acceptedEngineeringResponse(detail) && len(content) > 0 {
		inputs := mapField(content, "inputs")
		if inputs == nil {
			inputs = portalInput{}
			content["inputs"] = inputs
		}
		for _, v := range splitEngineeringInput(params["serviceConfig"]) {
			name := portalText(v, "name")
			if name == "" {
				name = portalText(v, "key")
			}
			if field := mapField(inputs, name); field != nil {
				field["value"] = v["value"]
			}
		}
		before, e := s.options.IaCProvider.Do(ctx, "GET", "/rest/v1/stack/eaas/info", url.Values{"name": {portalText(receipt, "name")}}, nil)
		if e == nil && acceptedEngineeringResponse(before) {
			prior := mapField(before, "data")
			receipt["previousUpdate"] = engineeringInt(prior["updateTime"])
			if stack := historicalText(prior, "id", "stackId"); validReleaseText(stack, 256) {
				receipt["priorStackId"] = stack
			}
		}
		if e = s.storeEngineeringDispatchBaseline(ctx, i, receipt); e != nil {
			return e
		}
		ack, e := s.options.IaCProvider.Do(ctx, http.MethodPost, "/rest/v1/stack/apply", nil, content)
		if e != nil {
			message = "IaC 提交结果待核对，未重复发起"
		} else {
			data := mapField(ack, "data")
			id := portalText(data, "id")
			if id == "" {
				id = portalText(data, "stackId")
			}
			if id == "" {
				if x, ok := ack["data"].(string); ok {
					id = x
				}
			}
			if id != "" && acceptedEngineeringResponse(ack) {
				receipt["stackId"] = id
				confirmed = true
				message = "IaC 资源栈已受理"
			} else {
				message = "IaC 未返回资源栈回执，需核对提供方"
			}
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	var state string
	e = tx.QueryRowContext(ctx, `SELECT i.state FROM liveops_engineering_items i JOIN liveops_engineering_runs r ON i.run_id=r.id WHERE r.id=$1 AND i.service=$2 FOR UPDATE OF r,i`, i.run, i.service).Scan(&state)
	if errors.Is(e, sql.ErrNoRows) || e == nil && state != "dispatch" {
		return nil
	}
	if e != nil {
		return e
	}
	if confirmed {
		e = s.scheduleEngineeringWatch(ctx, tx, i, receipt, message)
	} else if portalText(receipt, "priorStackId") != "" && engineeringInt(receipt["previousUpdate"]) > 0 {
		i.receipt = receipt
		return s.reconcileEngineeringDispatchResult(ctx, tx, i)
	} else {
		e = s.completeEngineering(ctx, tx, i, "fail", message, receipt)
	}
	if e != nil {
		return e
	}
	return tx.Commit()
}
func (s *Server) watchEngineering(ctx context.Context, tx *sql.Tx, i engineeringItem) (bool, error) {
	var state, message string
	var e error
	// A test's poll can be due at its deadline, including on the first
	// observation of a single-attempt test. Give the accepted receipt one
	// final read before treating it as unknown.
	oldStartup := mapField(i.receipt, "oldStartup") != nil
	if i.expired && !oldStartup && !hasAcceptedEngineeringTestReceipt(i) {
		return s.expireEngineeringWatch(ctx, tx, i)
	}
	if oldStartup {
		status, err := s.readQueuedHistoricalStart(ctx, i)
		if err == nil {
			if err = s.queuedHistoricalStart(ctx, tx, i, status); err != nil {
				return false, err
			}
			return status.state != "run", tx.Commit()
		}
		e = err
	} else {
		state, message, e = s.engineeringReceipt(ctx, tx, i.receipt)
	}
	if e != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if i.expired && !oldStartup {
			return s.expireEngineeringWatch(ctx, tx, i)
		}
		_, e = tx.ExecContext(ctx, "UPDATE liveops_engineering_items SET due=clock_timestamp()+interval '10 seconds',detail=$3 WHERE run_id=$1 AND service=$2", i.run, i.service, "等待提供方回执")
		if e != nil {
			return false, e
		}
		return false, tx.Commit()
	}
	if state == "run" {
		if i.expired {
			return s.expireEngineeringWatch(ctx, tx, i)
		}
		_, e = tx.ExecContext(ctx, "UPDATE liveops_engineering_items SET due=clock_timestamp()+make_interval(secs=>$3::double precision) WHERE run_id=$1 AND service=$2", i.run, i.service, engineeringPollSeconds(i))
		if e != nil {
			return false, e
		}
		return false, tx.Commit()
	}
	if i.runState == "cancelling" && state == "fail" && portalText(i.receipt, "localCancelled") == "true" {
		state, message = "cancel", "工程已取消在途本地部署作业"
	}
	e = s.advanceEngineeringCheck(ctx, tx, i, state, message)
	if e != nil {
		return false, e
	}
	return true, tx.Commit()
}

func hasAcceptedEngineeringTestReceipt(i engineeringItem) bool {
	if i.stage != "test" || portalText(i.receipt, "provider") != "checks" {
		return false
	}
	checks, _ := i.receipt["checks"].([]any)
	if len(checks) == 0 {
		return false
	}
	for _, entry := range checks {
		check, _ := entry.(map[string]any)
		switch portalText(check, "provider") {
		case "gaia":
			if portalText(check, "reportId") == "" {
				return false
			}
		case "appDeploy":
			if portalText(check, "jobId") == "" {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (s *Server) expireEngineeringWatch(ctx context.Context, tx *sql.Tx, i engineeringItem) (bool, error) {
	if i.receipt == nil {
		i.receipt = portalInput{}
	}
	i.receipt["unconfirmed"] = true
	return s.failEngineering(ctx, tx, i, "等待执行方回执超时，请核对已登记任务")
}
func (s *Server) engineeringReceipt(ctx context.Context, tx *sql.Tx, receipt portalInput) (string, string, error) {
	var status string
	switch portalText(receipt, "provider") {
	case "checks":
		results, _ := receipt["checks"].([]any)
		pending := false
		for _, v := range results {
			check, _ := v.(map[string]any)
			state, msg, err := s.engineeringReceipt(ctx, tx, check)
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
	case "gaia":
		if !s.options.Dialing.Available() {
			return "run", "当前环境未配置拨测回执提供方", nil
		}
		data, e := s.options.Dialing.Detail(ctx, portalText(receipt, "reportId"))
		if e != nil {
			return "", "", e
		}
		if portalText(data, "state") == "0" {
			return "run", "拨测报告生成中", nil
		}
		total, passed := engineeringInt(data["totalNum"]), engineeringInt(data["totalSuccessNum"])
		if total > 0 && total == passed {
			return "success", "拨测报告全部通过", nil
		}
		return "fail", "拨测报告未全部通过", nil
	case "liveops":
		e := tx.QueryRowContext(ctx, "SELECT status FROM relay_releases WHERE id=$1 AND project_id=$2", portalText(receipt, "releaseId"), s.legacyProject()).Scan(&status)
		if e != nil {
			return "", "", e
		}
	case "appDeploy", "appDeployGroup":
		app := portalText(receipt, "appId")
		if app == "" {
			app = s.legacyAppID()
		}
		family, id := "dp_appmodel_job_t", portalText(receipt, "jobId")
		if portalText(receipt, "provider") == "appDeployGroup" {
			family = "dp_appmodelgroupjob_t"
			id = historicalText(receipt, "id", "jobId")
		}
		e := tx.QueryRowContext(ctx, `SELECT coalesce(payload->>'status','') FROM liveops_deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appId'=$3`, family, id, app).Scan(&status)
		if e != nil {
			return "", "", e
		}
	case "iac":
		if s.options.IaCProvider == nil {
			return "run", "当前环境未配置 IaC 回执提供方", nil
		}
		data, e := s.options.IaCProvider.Do(ctx, "GET", "/rest/v1/stack/eaas/info", url.Values{"id": {portalText(receipt, "stackId")}, "detail": {"true"}}, nil)
		if e != nil {
			return "", "", e
		}
		if !acceptedEngineeringResponse(data) {
			return "", "", errors.New("IaC 提供方未返回有效回执")
		}
		body := mapField(data, "data")
		status = portalText(body, "status")
		if prev := engineeringInt(receipt["previousUpdate"]); prev > 0 && engineeringInt(body["updateTime"]) <= prev {
			return "run", "等待本次资源栈回执", nil
		}
	default:
		return "fail", "没有可核对的部署回执", nil
	}
	switch strings.ToLower(status) {
	case "success", "succeeded", "complete", "completed":
		return "success", "执行方已确认成功", nil
	case "cancel", "cancelled":
		return "cancel", "执行方已确认取消", nil
	case "failed", "fail", "error", "failure", "stop":
		return "fail", "执行方报告失败或已停止", nil
	default:
		return "run", "执行方处理中", nil
	}
}
func (s *Server) checkEngineering(ctx context.Context, tx *sql.Tx, i engineeringItem) (bool, error) {
	if i.stage == "test" && i.receipt["resumeScript"] == true {
		delete(i.receipt, "resumeScript")
		if err := s.runEngineeringScriptCheck(ctx, tx, i, i.receipt); err != nil {
			return false, err
		}
		return true, tx.Commit()
	}
	options := mapField(mapField(i.config, i.stage), "config")
	receipt := portalInput{"provider": "checks", "checks": []any{}, "attempt": engineeringInt(i.receipt["attempt"]) + 1}
	if maximum := engineeringInt(i.receipt["historicalTestMax"]); i.stage == "test" && maximum > 0 {
		receipt["historicalTestMax"] = maximum
		receipt["historicalTestInterval"] = i.receipt["historicalTestInterval"]
	}
	legacyStart := mapField(i.receipt, "oldStartup")
	if legacyStart != nil {
		receipt["oldStartup"] = legacyStart
	}
	var gaia portalInput
	if i.stage == "start" && strings.EqualFold(portalText(options, "testType"), "GAIA") {
		gaia = options
	}
	if i.stage == "test" && portalText(options, "gaiaTestConfig") == "require" {
		gaia = mapField(options, "gaiaTest")
		if gaia == nil {
			return s.failEngineering(ctx, tx, i, "缺少必需的拨测配置")
		}
	}
	needsScript := i.stage == "test" && portalText(options, "scriptTestConfig") == "require"
	if gaia == nil {
		if needsScript {
			if err := s.runEngineeringScriptCheck(ctx, tx, i, receipt); err != nil {
				return false, err
			}
			return true, tx.Commit()
		}
		if i.stage == "test" && i.config["legacyFollowup"] == true {
			return s.failEngineering(ctx, tx, i, "拨测阶段没有配置感知或者脚本任意一种")
		}
		receipt["skipped"] = true
		if err := s.completeEngineering(ctx, tx, i, "success", "当前阶段没有配置检查项", receipt); err != nil {
			return false, err
		}
		return true, tx.Commit()
	}
	if !s.options.Dialing.Available() {
		return s.failEngineering(ctx, tx, i, "当前环境未配置拨测报告发起及查询地址")
	}
	if needsScript {
		receipt["awaitScript"] = true
	}
	if _, e := tx.ExecContext(ctx, `UPDATE liveops_engineering_items SET state='dispatch',due=clock_timestamp()+interval '3 minutes',receipt=$3 WHERE run_id=$1 AND service=$2`, i.run, i.service, marshalEngineering(receipt)); e != nil {
		return false, e
	}
	if e := writeEngineeringLog(ctx, tx, i.service, i.stage, "run", "正在发起已配置的拨测", i.actor, receipt); e != nil {
		return false, e
	}
	if e := tx.Commit(); e != nil {
		return false, e
	}
	raw, _ := gaia["labels"].([]any)
	labels := make([]string, 0, len(raw))
	for _, v := range raw {
		if label, ok := v.(string); ok {
			labels = append(labels, label)
		}
	}
	report, remoteErr := s.options.Dialing.Create(ctx, portalText(gaia, "appId"), portalText(gaia, "reportName"), labels)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	finish, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		return false, e
	}
	defer finish.Rollback()
	var state string
	e = finish.QueryRowContext(ctx, `SELECT i.state FROM liveops_engineering_items i JOIN liveops_engineering_runs r ON r.id=i.run_id WHERE r.id=$1 AND i.service=$2 FOR UPDATE OF r,i`, i.run, i.service).Scan(&state)
	if e != nil {
		return false, e
	}
	if state != "dispatch" {
		return false, nil
	}
	if remoteErr != nil {
		receipt["unconfirmed"] = true
		e = s.completeEngineering(ctx, finish, i, "fail", "拨测未返回受理编号，需核对提供方", receipt)
	} else {
		receipt["checks"] = []any{portalInput{"provider": "gaia", "reportId": report}}
		if legacyStart != nil {
			armHistoricalStartDocument(legacyStart, report)
		}
		e = s.scheduleEngineeringWatch(ctx, finish, i, receipt, "等待拨测报告")
		if e == nil && legacyStart != nil {
			e = writeHistoricalStartDocument(ctx, finish, i.service, legacyEngineeringStatus{startup: legacyStart})
		}
	}
	if e != nil {
		return false, e
	}
	return true, finish.Commit()
}

func acceptedEngineeringResponse(doc portalInput) bool {
	code := portalText(doc, "code")
	return code == "" || code == "200" || code == "0" || code == "0000" || strings.EqualFold(code, "SUCCESS")
}

func engineeringPollSeconds(i engineeringItem) int64 {
	seconds := engineeringStageSeconds(i.config, i.stage, "interval")
	if interval := engineeringInt(i.receipt["historicalTestInterval"]); i.stage == "test" && interval > 0 {
		seconds = interval
	}
	if seconds < 1 || seconds > 604800 {
		return 2
	}
	return seconds
}

func engineeringStageSeconds(inputs portalInput, stage, key string) int64 {
	document := mapField(inputs, stage)
	if stage == "start" {
		if value := mapField(document, "config")[key]; value != nil {
			return engineeringInt(value)
		}
	}
	return engineeringInt(document[key])
}
