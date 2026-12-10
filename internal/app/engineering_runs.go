package app

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/lib/pq"
	"hiops/internal/approval"
	auditpkg "hiops/internal/audit"
	"hiops/internal/delivery/wire"
	"hiops/internal/deploy"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/store"
)

//go:embed engineering_runs.sql
var engineeringRunSchema string

const engineeringAPI = httpx.LegacyPrefix + "/model/api/deploy/project/allnew"

type engineeringRunInput struct {
	project, stage, level, kind string
	action                      string
	request                     *http.Request
	scheduled                   bool
	retryDeploy                 bool
	services, stops             []string
}

func (s *Server) registerEngineeringRuns(m *http.ServeMux) {
	route := func(method, path string, fn http.HandlerFunc) {
		m.Handle(method+" "+engineeringAPI+path, s.legacyAccess(fn))
	}
	route("GET", "/taskid/list", s.engineeringRunStatus)
	s.registerEngineeringServices(m)
	for _, kind := range []string{"single", "batch"} {
		route("GET", "/ifrun/"+kind, s.engineeringRunStatus)
		route("POST", "/cancel/"+kind, s.manageEngineeringRun)
		for _, stage := range []string{"deploy", "start", "test"} {
			route("POST", "/start/"+stage+"/"+kind, s.submitEngineeringRun)
		}
	}
	route("POST", "/skip/deploy/stop", s.manageEngineeringRun)
}
func engineeringErrorMessage(err error) string {
	var invalid *releaseError
	var pg *pq.Error
	switch {
	case errors.As(err, &invalid):
		return invalid.Message
	case errors.Is(err, sql.ErrNoRows):
		return "工程或部署任务不存在"
	case errors.As(err, &pg) && pg.Code == "23505":
		return "已有交付任务在执行"
	default:
		return "交付任务操作失败"
	}
}

func engineeringResult(w http.ResponseWriter, r *http.Request, data any, err error) {
	if err != nil {
		wire.Write(w, r, wire.Response{Code: "5000", Message: engineeringErrorMessage(err)})
		return
	}
	wire.Write(w, r, wire.Response{Code: "200", Message: "SUCCESS", Data: data})
}
func engineeringKey(kind, project, id string) string {
	if kind == "batch" {
		return "batchTaskId_" + project
	}
	return "singleTaskId_" + id
}
func (s *Server) engineeringRunStatus(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/list") {
		rows, err := s.DB.QueryContext(r.Context(), "SELECT task_key FROM "+store.LegacyTablePrefix+"engineering_runs WHERE ended IS NULL ORDER BY started,task_key")
		if err != nil {
			engineeringResult(w, r, nil, err)
			return
		}
		defer rows.Close()
		keys := []string{}
		for rows.Next() {
			var v string
			if err = rows.Scan(&v); err != nil {
				engineeringResult(w, r, nil, err)
				return
			}
			keys = append(keys, v)
		}
		engineeringResult(w, r, keys, rows.Err())
		return
	}
	q := r.URL.Query()
	kind := "batch"
	if strings.HasSuffix(r.URL.Path, "/single") {
		kind = "single"
	}
	if q.Get("projectId") == "" || kind == "single" && q.Get("id") == "" {
		engineeringResult(w, r, nil, policyError("缺少工程或服务编号"))
		return
	}
	var exists bool
	err := s.DB.QueryRowContext(r.Context(), "SELECT EXISTS(SELECT 1 FROM "+store.LegacyTablePrefix+"engineering_runs WHERE project=$1 AND task_key=$2 AND ended IS NULL)", q.Get("projectId"), engineeringKey(kind, q.Get("projectId"), q.Get("id"))).Scan(&exists)
	engineeringResult(w, r, exists, err)
}
func (s *Server) submitEngineeringRun(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, engineeringAPI+"/start/"), "/")
	in := engineeringRunInput{project: q.Get("projectId"), level: q.Get("deployLevel"), stage: parts[0], kind: parts[1]}
	if in.stage == "deploy" || in.stage == "test" {
		in.action = r.URL.Path
	}
	if in.stage == "deploy" {
		in.request = r
	}
	if in.kind == "single" {
		in.services = []string{q.Get("id")}
	} else {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		var extra any
		if dec.Decode(&in.services) != nil || dec.Decode(&extra) != io.EOF {
			engineeringResult(w, r, nil, policyError("请求需要服务编号列表"))
			return
		}
	}
	if stop := strings.TrimSpace(q.Get("finishStopIds")); stop != "" {
		in.stops = strings.Split(stop, ",")
	}
	_, e := s.createEngineeringRun(r.Context(), in, r.Header.Get("userid"))
	engineeringResult(w, r, nil, e)
}
func (s *Server) createEngineeringRun(ctx context.Context, in engineeringRunInput, actor string) (string, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	run, err := s.queueEngineeringTx(ctx, tx, in, actor)
	if err != nil {
		return "", err
	}
	return run, tx.Commit()
}
func (s *Server) queueEngineeringTx(ctx context.Context, tx *sql.Tx, in engineeringRunInput, actor string) (string, error) {
	var err error
	if in.project == "" || len(in.services) == 0 {
		return "", policyError("工程和服务不能为空")
	}
	if in.level != "M1" && in.level != "M2" && in.level != "M3" {
		return "", policyError("部署层级无效")
	}
	if in.stage != "deploy" && in.stage != "start" && in.stage != "test" {
		return "", policyError("执行阶段无效")
	}
	stop := map[string]bool{}
	for _, id := range in.stops {
		stop[strings.TrimSpace(id)] = true
	}
	seen := map[string]bool{}
	for _, id := range in.services {
		if id == "" || seen[id] {
			return "", policyError("服务编号无效或重复")
		}
		seen[id] = true
	}
	for id := range stop {
		if !seen[id] {
			return "", policyError("暂停点不属于本次任务")
		}
	}
	if err = authorizeChange(ctx, tx, s.legacyProject(), actor, "operator"); err != nil {
		return "", err
	}
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext($1))", "legacy-delivery/service-project/"+in.project); err != nil {
		return "", err
	}
	if in.scheduled {
		var active bool
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM legacy_deploy_schedule WHERE project_id=$1 AND run_type='runBatch')", in.project).Scan(&active); err != nil {
			return "", err
		}
		if !active {
			return "", policyError("工程调度已暂停")
		}
	}
	var project string
	if err = tx.QueryRowContext(ctx, "SELECT id FROM legacy_deploy_project WHERE id=$1 FOR UPDATE", in.project).Scan(&project); err != nil {
		return "", err
	}
	run := uid()
	key := engineeringKey(in.kind, in.project, in.services[0])
	if _, err = tx.ExecContext(ctx, "INSERT INTO "+store.LegacyTablePrefix+"engineering_runs(id,project,task_key,stage,level,actor) VALUES($1,$2,$3,$4,$5,$6)", run, in.project, key, in.stage, in.level, actor); err != nil {
		return "", err
	}
	for idx, id := range in.services {
		var status, level, app, currentStage string
		var inputs []byte
		err = tx.QueryRowContext(ctx, `SELECT status,coalesce(deploy_level,''),app_id,coalesce(nullif(stage,''),'deploy'),jsonb_build_object('kind',deploy_type,'model',service_id,'app',app_id,'serviceName',service_name,'name',coalesce(template_name,service_name),
 'params',coalesce(nullif(deploy_parameter,''),'{}')::jsonb,'start',coalesce(nullif(start_result,''),'{}')::jsonb,'test',coalesce(nullif(dialing_test,''),'{}')::jsonb,
 'previous',coalesce(nullif(callback_parameter,''),'{}')::jsonb) FROM legacy_deploy_service_log WHERE id=$1 AND project_id=$2 FOR UPDATE`, id, in.project).Scan(&status, &level, &app, &currentStage, &inputs)
		if err != nil {
			return "", err
		}
		if level != in.level {
			return "", policyError("服务不属于所选部署层级")
		}
		if status == "run" || status == "running" || status == "create" || status == "inplan" && !in.scheduled {
			if in.retryDeploy {
				return "", policyError("部署任务处于执行中状态，不能重试")
			}
			return "", policyError("服务已在执行中")
		}
		if in.scheduled && (status != "inplan" || currentStage != in.stage) {
			return "", policyError("服务调度状态已经变化")
		}
		if err = allowDeploy(ctx, tx, s.legacyProject(), app, actor); err != nil {
			return "", err
		}
		var snapshot portalInput
		if err = json.Unmarshal(inputs, &snapshot); err != nil {
			return "", err
		}
		stripEngineeringFileApproval(snapshot)
		if in.retryDeploy {
			if err = resetEngineeringDeployChecks(ctx, tx, id, snapshot); err != nil {
				return "", err
			}
		}
		if in.action != "" {
			snapshot["runtimeWriteAction"] = in.action
		}
		if in.stage == "deploy" {
			params := mapField(snapshot, "params")
			if params == nil {
				params = portalInput{}
				snapshot["params"] = params
			}
			deployMode := strings.ToLower(strings.TrimSpace(portalText(params, "deployMode")))
			if deployMode == "" && mapField(params, "goRelease") != nil {
				deployMode = "release"
			}
			if deployMode == "release" {
				goRel := mapField(params, "goRelease")
				declaredTarget := strings.TrimSpace(portalText(goRel, "environment"))
				var nodeIDs []string
				if rawIDs, ok := goRel["nodeIds"].([]any); ok {
					for _, item := range rawIDs {
						if nid, ok := item.(string); ok && strings.TrimSpace(nid) != "" {
							nodeIDs = append(nodeIDs, strings.TrimSpace(nid))
						}
					}
				}
				if _, _, err := approval.EnforceProtectedTargetHosts(ctx, s.platformServer().DB, s.legacyProject(), declaredTarget, "", nodeIDs, false); err != nil {
					return "", err
				}
			} else {
				targetEnv := strings.TrimSpace(portalText(params, "targetEnvironment"))
				if targetEnv == "" {
					targetEnv = strings.TrimSpace(portalText(params, "environment"))
				}
				changePlanID := strings.TrimSpace(portalText(params, "changePlanId"))
				if in.request != nil {
					if targetEnv == "" {
						targetEnv = strings.TrimSpace(in.request.URL.Query().Get("targetEnvironment"))
					}
					if targetEnv == "" {
						targetEnv = strings.TrimSpace(in.request.Header.Get("X-Target-Environment"))
					}
					if changePlanID == "" {
						changePlanID = strings.TrimSpace(in.request.URL.Query().Get("changePlanId"))
					}
					if changePlanID == "" {
						changePlanID = strings.TrimSpace(in.request.Header.Get("X-Change-Plan-Id"))
					}
				}
				var hosts []string
				var hasHostSteps bool
				if strings.EqualFold(portalText(snapshot, "kind"), "appdeploy") {
					modelApp := historicalText(params, "appid", "appId")
					if modelApp == "" {
						modelApp = s.legacyAppID()
					}
					modelID := portalText(params, "id")
					if modelID == "" {
						modelID = portalText(snapshot, "model")
					}
					if modelID != "" {
						isGroup := strings.EqualFold(portalText(params, "templateType"), "groupModel")
						previewScope := s.runtimeDeliveryScope(engineeringItem{stage: in.stage, config: snapshot})
						h, hasSteps, hErr := deploy.ResolveDeliveryPlanHosts(ctx, tx, modelApp, actor, modelID, isGroup, splitEngineeringInput(params["serviceConfig"]), previewScope)
						if hErr == nil {
							hosts, hasHostSteps = h, hasSteps
						}
					}
				}
				resolvedTarget, verifiedChange, err := approval.EnforceProtectedTargetHosts(ctx, s.platformServer().DB, s.legacyProject(), targetEnv, changePlanID, hosts, !hasHostSteps)
				if err != nil {
					return "", err
				}
				if resolvedTarget != "" {
					params["targetEnvironment"] = resolvedTarget
				}
				if verifiedChange != "" {
					params["changePlanId"] = verifiedChange
				}
			}
		}
		if in.stage == "deploy" && in.action != "" {
			sealed, err := s.sealEngineeringFileApproval(ctx, tx, in.request, run, id, actor, snapshot)
			if err != nil {
				return "", err
			}
			if sealed != "" {
				snapshot[engineeringFileApprovalField] = sealed
			}
		}
		inputs = []byte(marshalEngineering(snapshot))
		delay := engineeringStageSeconds(snapshot, in.stage, "delay")
		if delay < 0 || delay > 604800 {
			return "", policyError("检测延迟无效")
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO `+store.LegacyTablePrefix+`engineering_items(run_id,service,position,stop_after,inputs,due,receipt)
 VALUES($1,$2,$3,$4,$5,clock_timestamp()+make_interval(secs=>$6::double precision),'{}')`, run, id, idx, stop[id], inputs, delay); err != nil {
			return "", err
		}
		if err = writeEngineeringLog(ctx, tx, id, in.stage, "create", "待执行", actor, nil); err != nil {
			return "", err
		}
	}
	if err = audit(ctx, tx, s.legacyProject(), actor, "delivery."+in.stage, key); err != nil {
		return "", err
	}
	return run, nil
}
func writeEngineeringLog(ctx context.Context, tx *sql.Tx, id, stage, state, message, user string, receipt portalInput) error {
	col := map[string]string{"deploy": "deploy_result", "start": "start_result", "test": "dialing_test"}[stage]
	if col == "" {
		return policyError("执行阶段无效")
	}
	var callback any
	if receipt != nil {
		b, e := json.Marshal(receipt)
		if e != nil {
			return e
		}
		callback = string(b)
	}
	var extraJSON string
	if stage != "deploy" && receipt != nil && portalText(receipt, "provider") == "service_check" {
		summaryObj := portalInput{
			"runId":       receipt["runId"],
			"verdict":     receipt["verdict"],
			"totalItems":  receipt["totalItems"],
			"passedItems": receipt["passedItems"],
			"passRate":    receipt["passRate"],
			"summary":     receipt["summary"],
			"checkItems":  receipt["checkItems"],
		}
		extra := portalInput{}
		if stage == "test" {
			extra["testSummary"] = summaryObj
			if receipt["passRate"] != nil {
				extra["successPercentage"] = receipt["passRate"]
			}
		} else if stage == "start" {
			extra["startSummary"] = summaryObj
		}
		if b, e := json.Marshal(extra); e == nil {
			extraJSON = string(b)
		}
	}
	if extraJSON == "" {
		extraJSON = "{}"
	}
	_, err := tx.ExecContext(ctx, `UPDATE legacy_deploy_service_log SET stage=$2::text,status=$3::text,last_updated_by=$5::text,last_updated_time=clock_timestamp(),
 begin_time=CASE WHEN $3='run' AND begin_time IS NULL AND status NOT IN ('run','running') THEN clock_timestamp() WHEN $3='create' AND $2='deploy' THEN NULL ELSE begin_time END,
 end_time=CASE WHEN $3 IN ('success','fail','cancel') THEN clock_timestamp() ELSE NULL END,
 callback_parameter=CASE WHEN $2='deploy' THEN coalesce($6,callback_parameter) ELSE callback_parameter END,`+col+`=(coalesce(nullif(`+col+`,''),'{}')::jsonb||jsonb_build_object('status',$3::text,'message',$4::text)||CASE WHEN $2<>'deploy' AND $6 IS NOT NULL THEN jsonb_build_object('result',$6::text::jsonb) ELSE '{}'::jsonb END||$7::text::jsonb)::text WHERE id=$1`, id, stage, state, message, user, callback, extraJSON)
	return err
}
func (s *Server) manageEngineeringRun(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	project, id := q.Get("projectId"), q.Get("id")
	skip := strings.HasSuffix(r.URL.Path, "/stop")
	single := strings.HasSuffix(r.URL.Path, "/single")
	if project == "" || (skip || single) && id == "" {
		engineeringResult(w, r, nil, policyError("缺少工程或服务编号"))
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		engineeringResult(w, r, nil, err)
		return
	}
	defer tx.Rollback()
	if err = authorizeChange(r.Context(), tx, s.legacyProject(), r.Header.Get("userid"), "operator"); err != nil {
		engineeringResult(w, r, nil, err)
		return
	}
	kind := "batch"
	if single {
		kind = "single"
	}
	var run, stage string
	err = tx.QueryRowContext(r.Context(), "SELECT id,stage FROM "+store.LegacyTablePrefix+"engineering_runs WHERE project=$1 AND task_key=$2 AND ended IS NULL FOR UPDATE", project, engineeringKey(kind, project, id)).Scan(&run, &stage)
	if errors.Is(err, sql.ErrNoRows) && single && !skip {
		var status string
		err = tx.QueryRowContext(r.Context(), "SELECT status,coalesce(nullif(stage,''),'deploy') FROM legacy_deploy_service_log WHERE project_id=$1 AND id=$2 FOR UPDATE", project, id).Scan(&status, &stage)
		if err == nil && stage == "deploy" && (status == "run" || status == "running") {
			err = policyError("部署正在进行中")
		}
		if err == nil && status != "success" && status != "cancel" {
			err = writeEngineeringLog(r.Context(), tx, id, stage, "cancel", "已取消", r.Header.Get("userid"), nil)
		}
	} else if err == nil && skip {
		res, e := tx.ExecContext(r.Context(), `UPDATE `+store.LegacyTablePrefix+`engineering_items SET stop_after=false,state=CASE WHEN state='held' THEN 'success' ELSE state END
 WHERE run_id=$1 AND service=$2 AND stop_after`, run, id)
		err = e
		if err == nil {
			var n int64
			n, err = res.RowsAffected()
			if n == 0 && err == nil {
				err = policyError("暂停点不在当前批次中")
			}
		}
	} else if err == nil {
		if single {
			var processing bool
			err = tx.QueryRowContext(r.Context(), "SELECT EXISTS(SELECT 1 FROM "+store.LegacyTablePrefix+"engineering_items WHERE run_id=$1 AND state IN('dispatch','watch'))", run).Scan(&processing)
			if err == nil && processing {
				err = policyError("任务处于部署运行中状态，不能取消")
			}
		}
		if err == nil {
			_, err = tx.ExecContext(r.Context(), "UPDATE "+store.LegacyTablePrefix+"engineering_runs SET state='cancelling' WHERE id=$1", run)
		}
		if err == nil && !single {
			err = s.cancelEngineeringNativeReleases(r.Context(), tx, run, r.Header.Get("userid"))
		}
		if err == nil {
			rows, e := tx.QueryContext(r.Context(), "UPDATE "+store.LegacyTablePrefix+"engineering_items SET state='cancel',stop_after=false WHERE run_id=$1 AND state IN ('waiting','held') RETURNING service", run)
			err = e
			if e == nil {
				ids := []string{}
				for rows.Next() {
					var sid string
					if err = rows.Scan(&sid); err != nil {
						break
					}
					ids = append(ids, sid)
				}
				if err == nil {
					err = rows.Err()
				}
				rows.Close()
				for _, sid := range ids {
					if err != nil {
						break
					}
					err = writeEngineeringLog(r.Context(), tx, sid, stage, "cancel", "任务已取消", r.Header.Get("userid"), nil)
				}
			}
		}
	}
	if err == nil && run != "" {
		err = finishEngineeringRun(r.Context(), tx, run)
	}
	if err == nil {
		err = audit(r.Context(), tx, s.legacyProject(), r.Header.Get("userid"), "delivery.task.control", engineeringKey(kind, project, id))
	}
	if err == nil {
		err = tx.Commit()
	}
	engineeringResult(w, r, nil, err)
}
func finishEngineeringRun(ctx context.Context, tx *sql.Tx, run string) error {
	_, err := tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`engineering_runs r SET ended=clock_timestamp(),
 state=CASE WHEN r.state='cancelling' THEN 'cancel' WHEN EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`engineering_items WHERE run_id=r.id AND state='fail') THEN 'fail' WHEN EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`engineering_items WHERE run_id=r.id AND state='cancel') THEN 'cancel' ELSE 'success' END
 WHERE id=$1 AND ended IS NULL AND NOT EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`engineering_items WHERE run_id=r.id AND state IN('waiting','dispatch','watch','held'))`, run)
	return err
}
func splitEngineeringInput(v any) []map[string]any {
	items, _ := v.([]any)
	data := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if row, ok := item.(map[string]any); ok {
			data = append(data, row)
		}
	}
	return data
}
func engineeringInt(v any) int64 {
	if number, ok := v.(float64); ok {
		if math.Trunc(number) != number || number < math.MinInt64 || number >= math.MaxInt64 {
			return 0
		}
		return int64(number)
	}
	n, _ := strconv.ParseInt(strings.TrimSpace(portalText(portalInput{"value": v}, "value")), 10, 64)
	return n
}

func historicalText(row portalInput, keys ...string) string {
	for _, key := range keys {
		if value := portalText(row, key); value != "" {
			return value
		}
	}
	return ""
}

func (s *Server) registerDeliveryServiceDeployModeRoute(m *http.ServeMux) {
	s.registerDeclared(m, httpx.RouteSpec{
		Method:     http.MethodPut,
		Pattern:    "/environments/{project}/delivery/projects/{projectId}/services/{serviceId}/deploy-mode",
		Permission: iam.PermDeliveryProjectWrite,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
	}, s.updateDeliveryServiceDeployMode)
}

// updateDeliveryServiceDeployMode lets operators explicitly choose "template" (按模板部署)
// or "release" (按发布部署) for a service inside a delivery project (方案 6.7).
func (s *Server) updateDeliveryServiceDeployMode(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("project")
	deliveryProjectID := strings.TrimSpace(r.PathValue("projectId"))
	serviceID := strings.TrimSpace(r.PathValue("serviceId"))
	var in struct {
		DeployMode        string         `json:"deployMode"`
		GoRelease         map[string]any `json:"goRelease,omitempty"`
		TargetEnvironment string         `json:"targetEnvironment,omitempty"`
		ChangePlanID      string         `json:"changePlanId,omitempty"`
	}
	if !httpx.Decode(w, r, &in) {
		return
	}
	mode := strings.ToLower(strings.TrimSpace(in.DeployMode))
	switch mode {
	case "template", "按模板部署":
		mode = "template"
	case "release", "按发布部署":
		mode = "release"
	default:
		fail(w, http.StatusBadRequest, "服务部署方式仅支持 template（按模板部署）或 release（按发布部署）")
		return
	}
	if mode == "release" {
		if len(in.GoRelease) == 0 ||
			strings.TrimSpace(portalText(in.GoRelease, "artifactId")) == "" ||
			strings.TrimSpace(portalText(in.GoRelease, "configVersionId")) == "" ||
			strings.TrimSpace(portalText(in.GoRelease, "environment")) == "" {
			fail(w, http.StatusBadRequest, "按发布部署必须提供有效的 goRelease（artifactId、configVersionId、environment 与 nodeIds）")
			return
		}
		if nodes, ok := in.GoRelease["nodeIds"].([]any); !ok || len(nodes) == 0 {
			fail(w, http.StatusBadRequest, "按发布部署必须提供至少一个目标节点 nodeIds")
			return
		}
	}

	envScope, cleanup, err := s.openStackOpsScope(r.Context(), project)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer cleanup()

	tx, err := envScope.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()

	var rawParam string
	err = tx.QueryRowContext(r.Context(), `SELECT coalesce(deploy_parameter, '{}') FROM legacy_deploy_service_log WHERE id=$1 AND project_id=$2 FOR UPDATE`, serviceID, deliveryProjectID).Scan(&rawParam)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusNotFound, "交付工程服务记录不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	params := map[string]any{}
	if strings.TrimSpace(rawParam) != "" {
		_ = json.Unmarshal([]byte(rawParam), &params)
	}
	params["deployMode"] = mode
	if mode == "release" {
		params["goRelease"] = in.GoRelease
	} else {
		delete(params, "goRelease")
	}
	if strings.TrimSpace(in.TargetEnvironment) != "" {
		params["targetEnvironment"] = strings.TrimSpace(in.TargetEnvironment)
	}
	if strings.TrimSpace(in.ChangePlanID) != "" {
		params["changePlanId"] = strings.TrimSpace(in.ChangePlanID)
	}
	updatedRaw, err := json.Marshal(params)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if _, err := tx.ExecContext(r.Context(), `UPDATE legacy_deploy_service_log SET deploy_parameter=$1, last_updated_by=$2, last_updated_time=now() WHERE id=$3 AND project_id=$4`,
		string(updatedRaw), actor.ID, serviceID, deliveryProjectID); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	_ = auditpkg.RecordEnv(r.Context(), s.DB, auditpkg.Event{
		ProjectID:    project,
		ActorID:      actor.ID,
		ActorName:    actor.ID,
		Action:       "delivery.service.deploy_mode.update",
		ResourceType: "delivery.service",
		ResourceID:   deliveryProjectID + "/" + serviceID,
		Outcome:      "success",
		Detail:       map[string]any{"deployMode": mode},
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"projectId":  deliveryProjectID,
		"serviceId":  serviceID,
		"deployMode": mode,
		"params":     params,
	})
}
