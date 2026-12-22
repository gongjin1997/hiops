package engineering

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/recordformat"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
	auditpkg "hiops/internal/audit"
	"hiops/internal/delivery/wire"
	"hiops/internal/deploy"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/node"
	"hiops/internal/release"
	"hiops/internal/store"
)

//go:embed runs.sql
var engineeringRunSchema string

// VisitRunsTx reads scoped engineering runs and their provider receipts.
// A run started before the window may still launch a child inside it.
func VisitRunsTx(ctx context.Context, tx *sql.Tx, w execution.TrendWindow, visit func(execution.TrendRecord), link func(kind, id string)) error {
	rows, err := tx.QueryContext(ctx, `SELECT r.id,r.started,r.ended,
 CASE WHEN r.ended IS NULL AND EXISTS(SELECT 1 FROM delivery_engineering_items i WHERE i.run_id=r.id AND i.state='unconfirmed')
 THEN 'unconfirmed' ELSE r.state END,r.project,COALESCE(p.name,r.project),r.actor,r.stage,r.level
 FROM delivery_engineering_runs r LEFT JOIN delivery_projects p ON p.id=r.project
 WHERE r.started>=$1 AND r.started<$2`, w.From, w.Until)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var r execution.TrendRecord
		var stage, level string
		if err := rows.Scan(&r.ID, &r.StartedAt, &r.FinishedAt, &r.Status, &r.Object, &r.Name, &r.Actor, &stage, &level); err != nil {
			return err
		}
		r.Name += " (" + stage + "/" + level + ")"
		r.Summary = "阶段 " + stage + " · 层级 " + level
		visit(r)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	refs, err := tx.QueryContext(ctx, `SELECT ref->>'provider',ref->>'releaseId',ref->>'jobId',ref->>'id'
 FROM delivery_engineering_items i JOIN delivery_engineering_runs r ON r.id=i.run_id
 CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN i.receipt->>'provider'='checks'
 AND jsonb_typeof(i.receipt->'checks')='array' THEN i.receipt->'checks' ELSE jsonb_build_array(i.receipt) END) ref
 WHERE r.started<$2 AND (r.ended IS NULL OR r.ended>=$1)`, w.From, w.Until)
	if err != nil {
		return err
	}
	defer refs.Close()
	for refs.Next() {
		var provider, rel, job, id sql.NullString
		if err := refs.Scan(&provider, &rel, &job, &id); err != nil {
			return err
		}
		switch provider.String {
		case "appDeploy":
			link("stack", job.String)
		case "appDeployGroup":
			if id.String == "" {
				id = job
			}
			link("group", id.String)
		case httpx.LegacyWatchProvider, recordformat.V1().Receipt.Provider:
			link("release", rel.String)
		}
	}
	return refs.Err()
}

// ReadExecutionDetailTx returns the historical execution and associated service receipts.
func ReadExecutionDetailTx(ctx context.Context, tx *sql.Tx, id string, normalize func(string) string) (execution.RecordDetail, error) {
	var result execution.RecordDetail
	var project, stage, level, actor string
	var start time.Time
	var end sql.NullTime
	if err := tx.QueryRowContext(ctx, `SELECT project,stage,level,state,actor,started,ended FROM delivery_engineering_runs WHERE id=$1`, id).
		Scan(&project, &stage, &level, &result.Status, &actor, &start, &end); err != nil {
		return result, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT service,position,state,detail,receipt FROM delivery_engineering_items WHERE run_id=$1 ORDER BY position`, id)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var service, status, detail string
		var pos int
		var receipt json.RawMessage
		if err := rows.Scan(&service, &pos, &status, &detail, &receipt); err != nil {
			return result, err
		}
		if !end.Valid && status == execution.StatusUnconfirmed {
			result.Status = status
		}
		items = append(items, map[string]any{"serviceId": service, "position": pos, "status": normalize(status), "rawStatus": status, "detail": detail, "receipt": receipt})
	}
	result.Fields = map[string]any{"projectId": project, "stage": stage, "level": level, "actor": actor, "startedAt": start, "endedAt": end.Time, "items": items}
	return result, rows.Err()
}

const engineeringAPI = httpx.LegacyPrefix + "/model/api/deploy/project/allnew"

type engineeringRunInput struct {
	project, stage, level, kind string
	action                      string
	request                     *http.Request
	scheduled                   bool
	retryDeploy                 bool
	services, stops             []string
}

func (s *Service) RegisterEngineeringRuns(m *http.ServeMux, access func(http.Handler) http.Handler) {
	route := func(method, path string, fn http.HandlerFunc) {
		m.Handle(method+" "+engineeringAPI+path, access(fn))
	}
	route("GET", "/taskid/list", s.engineeringRunStatus)
	s.registerEngineeringServices(m, access)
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
	var invalid *httpx.ReleaseError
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
func Key(kind, project, id string) string {
	if kind == "batch" {
		return "batchTaskId_" + project
	}
	return "singleTaskId_" + id
}
func (s *Service) engineeringRunStatus(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/list") {
		rows, err := s.DB.QueryContext(r.Context(), "SELECT task_key FROM delivery_engineering_runs WHERE ended IS NULL ORDER BY started,task_key")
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
		engineeringResult(w, r, nil, iam.PolicyError("缺少工程或服务编号"))
		return
	}
	var exists bool
	err := s.DB.QueryRowContext(r.Context(), "SELECT EXISTS(SELECT 1 FROM delivery_engineering_runs WHERE project=$1 AND task_key=$2 AND ended IS NULL)", q.Get("projectId"), Key(kind, q.Get("projectId"), q.Get("id"))).Scan(&exists)
	engineeringResult(w, r, exists, err)
}
func (s *Service) submitEngineeringRun(w http.ResponseWriter, r *http.Request) {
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
			engineeringResult(w, r, nil, iam.PolicyError("请求需要服务编号列表"))
			return
		}
	}
	if stop := strings.TrimSpace(q.Get("finishStopIds")); stop != "" {
		in.stops = strings.Split(stop, ",")
	}
	_, e := s.createEngineeringRun(r.Context(), in, r.Header.Get("userid"))
	engineeringResult(w, r, nil, e)
}
func (s *Service) createEngineeringRun(ctx context.Context, in engineeringRunInput, actor string) (string, error) {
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
func (s *Service) queueEngineeringTx(ctx context.Context, tx *sql.Tx, in engineeringRunInput, actor string) (string, error) {
	var err error
	if in.project == "" || len(in.services) == 0 {
		return "", iam.PolicyError("工程和服务不能为空")
	}
	if in.level != "M1" && in.level != "M2" && in.level != "M3" {
		return "", iam.PolicyError("部署层级无效")
	}
	if in.stage != "deploy" && in.stage != "start" && in.stage != "test" {
		return "", iam.PolicyError("执行阶段无效")
	}
	stop := map[string]bool{}
	for _, id := range in.stops {
		if id = strings.TrimSpace(id); id != "" {
			stop[id] = true
		}
	}
	// Repeated or blank service ids are dropped (keeping the first order) rather than
	// rejecting the whole submission: listing a service twice means running it once.
	seen := map[string]bool{}
	services := make([]string, 0, len(in.services))
	for _, id := range in.services {
		if id = strings.TrimSpace(id); id == "" || seen[id] {
			continue
		}
		seen[id] = true
		services = append(services, id)
	}
	if len(services) == 0 {
		return "", iam.PolicyError("工程和服务不能为空")
	}
	in.services = services
	for id := range stop {
		if !seen[id] {
			return "", iam.PolicyError("暂停点不属于本次任务")
		}
	}
	if err = release.AuthorizeChange(ctx, tx, s.LegacyProject(), actor, "operator"); err != nil {
		return "", err
	}
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext($1))", "legacy-delivery/service-project/"+in.project); err != nil {
		return "", err
	}
	if in.scheduled {
		var active bool
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM delivery_project_schedules WHERE project_id=$1 AND run_type='runBatch')", in.project).Scan(&active); err != nil {
			return "", err
		}
		if !active {
			return "", iam.PolicyError("工程调度已暂停")
		}
	}
	var project, projectStatus string
	if err = tx.QueryRowContext(ctx, "SELECT id, coalesce(status,'') FROM delivery_projects WHERE id=$1 FOR UPDATE", in.project).Scan(&project, &projectStatus); err != nil {
		return "", err
	}
	switch strings.ToLower(strings.TrimSpace(projectStatus)) {
	case "sucess", "success", "fail", "failed", "cancel", "canceled", "cancelled":
		return "", iam.PolicyError("部署工程已结束，不能再发起执行")
	}
	run := store.UID()
	key := Key(in.kind, in.project, in.services[0])
	if _, err = tx.ExecContext(ctx, "INSERT INTO delivery_engineering_runs(id,project,task_key,stage,level,actor) VALUES($1,$2,$3,$4,$5,$6)", run, in.project, key, in.stage, in.level, actor); err != nil {
		return "", err
	}
	for idx, id := range in.services {
		var status, level, app, currentStage string
		var inputs []byte
		err = tx.QueryRowContext(ctx, `SELECT status,coalesce(deploy_level,''),app_id,coalesce(nullif(stage,''),'deploy'),jsonb_build_object('kind',deploy_type,'model',service_id,'app',app_id,'serviceName',service_name,'name',coalesce(template_name,service_name),
 'params',coalesce(nullif(deploy_parameter,''),'{}')::jsonb,'start',coalesce(nullif(start_result,''),'{}')::jsonb,'test',coalesce(nullif(dialing_test,''),'{}')::jsonb,
 'previous',coalesce(nullif(callback_parameter,''),'{}')::jsonb) FROM delivery_service_logs WHERE id=$1 AND project_id=$2 FOR UPDATE`, id, in.project).Scan(&status, &level, &app, &currentStage, &inputs)
		if err != nil {
			return "", err
		}
		if level != in.level {
			return "", iam.PolicyError("服务不属于所选部署层级")
		}
		if status == "unconfirmed" {
			return "", iam.PolicyError("上一项任务结果待核对，请先核对或确认放弃后再执行")
		}
		if status == "run" || status == "running" || status == "create" || status == "inplan" && !in.scheduled {
			if in.retryDeploy {
				return "", iam.PolicyError("部署任务处于执行中状态，不能重试")
			}
			return "", iam.PolicyError("服务已在执行中")
		}
		if in.scheduled && (status != "inplan" || currentStage != in.stage) {
			return "", iam.PolicyError("服务调度状态已经变化")
		}
		var snapshot httpx.PortalInput
		if err = json.Unmarshal(inputs, &snapshot); err != nil {
			return "", err
		}
		if in.stage == "deploy" {
			if prevReceipt := s.latestDeployReceiptTx(ctx, tx, id, mapField(snapshot, "previous")); len(prevReceipt) > 0 {
				if prevState, _, rErr := s.engineeringReceipt(ctx, tx, prevReceipt); rErr == nil && prevState == "run" {
					return "", iam.PolicyError("上一次关联的部署作业仍在执行中，请先终止或等待其结束后再提交")
				}
			}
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
				params = httpx.PortalInput{}
				snapshot["params"] = params
			}
			deployMode := strings.ToLower(strings.TrimSpace(httpx.PortalText(params, "deployMode")))
			if deployMode == "" && mapField(params, "goRelease") != nil {
				deployMode = "release"
			}
			if deployMode == "release" {
				goRel := mapField(params, "goRelease")
				declaredTarget := strings.TrimSpace(httpx.PortalText(goRel, "environment"))
				var nodeIDs []string
				if rawIDs, ok := goRel["nodeIds"].([]any); ok {
					for _, item := range rawIDs {
						if nid, ok := item.(string); ok && strings.TrimSpace(nid) != "" {
							nodeIDs = append(nodeIDs, strings.TrimSpace(nid))
						}
					}
				}
				if len(nodeIDs) == 0 {
					return "", &httpx.ReleaseError{Status: http.StatusUnprocessableEntity, Message: "没有解析出要部署的主机"}
				}
				if err := node.RequireHostsInEnvironment(ctx, s.controlDB(), s.LegacyProject(), nodeIDs, s.DB); err != nil {
					return "", err
				}
				_ = declaredTarget
			} else {
				targetEnv := strings.TrimSpace(httpx.PortalText(params, "targetEnvironment"))
				if targetEnv == "" {
					targetEnv = strings.TrimSpace(httpx.PortalText(params, "environment"))
				}
				changePlanID := strings.TrimSpace(httpx.PortalText(params, "changePlanId"))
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
				var hasHostSteps, hasDynamicHosts bool
				if strings.EqualFold(httpx.PortalText(snapshot, "kind"), "appdeploy") {
					modelApp := historicalText(params, "appid", "appId")
					if modelApp == "" {
						modelApp = s.LegacyAppID()
					}
					modelID := httpx.PortalText(params, "id")
					if modelID == "" {
						modelID = httpx.PortalText(snapshot, "model")
					}
					if modelID != "" {
						isGroup := strings.EqualFold(httpx.PortalText(params, "templateType"), "groupModel")
						previewScope := s.runtimeDeliveryScope(engineeringItem{stage: in.stage, config: snapshot})
						h, hasSteps, dynHosts, hErr := deploy.ResolveDeliveryPlanHosts(ctx, tx, modelApp, actor, modelID, isGroup, splitEngineeringInput(params["serviceConfig"]), previewScope)
						if hErr != nil {
							return "", fmt.Errorf("解析部署计划主机失败: %w", hErr)
						}
						hosts, hasHostSteps, hasDynamicHosts = h, hasSteps, dynHosts
					}
				}
				if hasHostSteps && len(hosts) == 0 && !hasDynamicHosts {
					return "", &httpx.ReleaseError{Status: http.StatusUnprocessableEntity, Message: "没有解析出要部署的主机"}
				}
				if err := node.RequireHostsInEnvironment(ctx, s.controlDB(), s.LegacyProject(), hosts, s.DB); err != nil {
					return "", err
				}
				if targetEnv != "" {
					params["targetEnvironment"] = targetEnv
				}
				_ = changePlanID
				deployTimeoutSec := s.resolveEngineeringDeployTimeoutTx(ctx, tx, app, snapshot, params)
				snapshot["deploy"] = httpx.PortalInput{"timeout": deployTimeoutSec}
			}
			if _, hasDeployCfg := snapshot["deploy"]; !hasDeployCfg {
				deployTimeoutSec := s.resolveEngineeringDeployTimeoutTx(ctx, tx, app, snapshot, params)
				snapshot["deploy"] = httpx.PortalInput{"timeout": deployTimeoutSec}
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
		inputs = []byte(Marshal(snapshot))
		delay := engineeringStageSeconds(snapshot, in.stage, "delay")
		if delay < 0 || delay > 604800 {
			return "", iam.PolicyError("检测延迟无效")
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO delivery_engineering_items(run_id,service,position,stop_after,inputs,due,receipt)
 VALUES($1,$2,$3,$4,$5,clock_timestamp()+make_interval(secs=>$6::double precision),'{}')`, run, id, idx, stop[id], inputs, delay); err != nil {
			return "", err
		}
		if err = writeEngineeringLog(ctx, tx, id, in.stage, "create", "待执行", actor, nil); err != nil {
			return "", err
		}
	}
	if err = auditpkg.Record(ctx, tx, s.LegacyProject(), actor, "delivery."+in.stage, key); err != nil {
		return "", err
	}
	return run, nil
}
func writeEngineeringLog(ctx context.Context, tx *sql.Tx, id, stage, state, message, user string, receipt httpx.PortalInput) error {
	col := map[string]string{"deploy": "deploy_result", "start": "start_result", "test": "dialing_test"}[stage]
	if col == "" {
		return iam.PolicyError("执行阶段无效")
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
	if stage != "deploy" && receipt != nil && httpx.PortalText(receipt, "provider") == "service_check" {
		summaryObj := httpx.PortalInput{
			"runId":       receipt["runId"],
			"verdict":     receipt["verdict"],
			"totalItems":  receipt["totalItems"],
			"passedItems": receipt["passedItems"],
			"passRate":    receipt["passRate"],
			"summary":     receipt["summary"],
			"checkItems":  receipt["checkItems"],
		}
		extra := httpx.PortalInput{}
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
	_, err := tx.ExecContext(ctx, `UPDATE delivery_service_logs SET stage=$2::text,status=$3::text,last_updated_by=$5::text,last_updated_time=clock_timestamp(),
 begin_time=CASE WHEN $3='run' AND begin_time IS NULL AND status NOT IN ('run','running') THEN clock_timestamp() WHEN $3='create' AND $2='deploy' THEN NULL ELSE begin_time END,
 end_time=CASE WHEN $3 IN ('success','fail','cancel') THEN clock_timestamp() ELSE NULL END,
 callback_parameter=CASE WHEN $2='deploy' THEN coalesce($6,callback_parameter) ELSE callback_parameter END,`+col+`=(coalesce(nullif(`+col+`,''),'{}')::jsonb||jsonb_build_object('status',$3::text,'message',$4::text)||CASE WHEN $2<>'deploy' AND $6 IS NOT NULL THEN jsonb_build_object('result',$6::text::jsonb) ELSE '{}'::jsonb END||$7::text::jsonb)::text WHERE id=$1`, id, stage, state, message, user, callback, extraJSON)
	return err
}
func (s *Service) manageEngineeringRun(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	project, id := q.Get("projectId"), q.Get("id")
	skip := strings.HasSuffix(r.URL.Path, "/stop")
	single := strings.HasSuffix(r.URL.Path, "/single")
	if project == "" || (skip || single) && id == "" {
		engineeringResult(w, r, nil, iam.PolicyError("缺少工程或服务编号"))
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		engineeringResult(w, r, nil, err)
		return
	}
	defer tx.Rollback()
	if err = release.AuthorizeChange(r.Context(), tx, s.LegacyProject(), r.Header.Get("userid"), "operator"); err != nil {
		engineeringResult(w, r, nil, err)
		return
	}
	kind := "batch"
	if single {
		kind = "single"
	}
	var run, stage string
	err = tx.QueryRowContext(r.Context(), "SELECT id,stage FROM delivery_engineering_runs WHERE project=$1 AND task_key=$2 AND ended IS NULL FOR UPDATE", project, Key(kind, project, id)).Scan(&run, &stage)
	if errors.Is(err, sql.ErrNoRows) && !single && !skip {
		// No batch is running for this project, so it is already stopped: cancelling it again
		// (a repeated click, or a batch that finished meanwhile) succeeds instead of erroring.
		engineeringResult(w, r, nil, nil)
		return
	}
	if errors.Is(err, sql.ErrNoRows) && single && !skip {
		var status string
		err = tx.QueryRowContext(r.Context(), "SELECT status,coalesce(nullif(stage,''),'deploy') FROM delivery_service_logs WHERE project_id=$1 AND id=$2 FOR UPDATE", project, id).Scan(&status, &stage)
		if err == nil && stage == "deploy" && (status == "run" || status == "running") {
			err = iam.PolicyError("部署正在进行中")
		}
		if err == nil && status != "success" && status != "cancel" {
			err = writeEngineeringLog(r.Context(), tx, id, stage, "cancel", "已取消", r.Header.Get("userid"), nil)
		}
	} else if err == nil && skip {
		res, e := tx.ExecContext(r.Context(), `UPDATE delivery_engineering_items SET stop_after=false,state=CASE WHEN state='held' THEN 'success' ELSE state END
 WHERE run_id=$1 AND service=$2 AND stop_after`, run, id)
		err = e
		if err == nil {
			var n int64
			n, err = res.RowsAffected()
			if n == 0 && err == nil {
				err = iam.PolicyError("暂停点不在当前批次中")
			}
		}
	} else if err == nil {
		if single {
			var processing bool
			err = tx.QueryRowContext(r.Context(), "SELECT EXISTS(SELECT 1 FROM delivery_engineering_items WHERE run_id=$1 AND state IN('dispatch','watch','unconfirmed'))", run).Scan(&processing)
			if err == nil && processing {
				err = iam.PolicyError("任务处于部署运行中或待核对状态，不能取消")
			}
		}
		if err == nil {
			_, err = tx.ExecContext(r.Context(), "UPDATE delivery_engineering_runs SET state='cancelling' WHERE id=$1", run)
		}
		if err == nil && !single {
			err = s.cancelEngineeringNativeReleases(r.Context(), tx, run, r.Header.Get("userid"))
		}
		if err == nil {
			rows, e := tx.QueryContext(r.Context(), "UPDATE delivery_engineering_items SET state='cancel',stop_after=false WHERE run_id=$1 AND state IN ('waiting','held') RETURNING service", run)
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
		err = auditpkg.Record(r.Context(), tx, s.LegacyProject(), r.Header.Get("userid"), "delivery.task.control", Key(kind, project, id))
	}
	if err == nil {
		err = tx.Commit()
	}
	engineeringResult(w, r, nil, err)
}
func finishEngineeringRun(ctx context.Context, tx *sql.Tx, run string) error {
	_, err := tx.ExecContext(ctx, `UPDATE delivery_engineering_runs r SET ended=clock_timestamp(),
 state=CASE WHEN r.state='cancelling' THEN 'cancel' WHEN EXISTS(SELECT 1 FROM delivery_engineering_items WHERE run_id=r.id AND state='fail') THEN 'fail' WHEN EXISTS(SELECT 1 FROM delivery_engineering_items WHERE run_id=r.id AND state='cancel') THEN 'cancel' ELSE 'success' END
 WHERE id=$1 AND ended IS NULL AND NOT EXISTS(SELECT 1 FROM delivery_engineering_items WHERE run_id=r.id AND state IN('waiting','dispatch','watch','unconfirmed','held'))`, run)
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
func Int(v any) int64 {
	if number, ok := v.(float64); ok {
		if math.Trunc(number) != number || number < math.MinInt64 || number >= math.MaxInt64 {
			return 0
		}
		return int64(number)
	}
	n, _ := strconv.ParseInt(strings.TrimSpace(httpx.PortalText(httpx.PortalInput{"value": v}, "value")), 10, 64)
	return n
}

func historicalText(row httpx.PortalInput, keys ...string) string {
	for _, key := range keys {
		if value := httpx.PortalText(row, key); value != "" {
			return value
		}
	}
	return ""
}

// UpdateServiceDeployModeRequest updates a delivery engineering service's deploy mode (G01/G05).
type UpdateServiceDeployModeRequest struct {
	DeployMode        string         `json:"deployMode" label:"部署方式" required:"true" enum:"template,release"`
	GoRelease         map[string]any `json:"goRelease,omitempty" label:"发布配置"`
	TargetEnvironment string         `json:"targetEnvironment,omitempty" label:"部署目标"`
	ChangePlanID      string         `json:"changePlanId,omitempty" label:"关联变更编号"`
}

// ReconcileServiceRequest reconciles or abandons an in-flight delivery engineering service execution (G01/G05).
type ReconcileServiceRequest struct {
	Action  string `json:"action,omitempty" label:"核对动作" enum:"check,abandon"`
	Abandon bool   `json:"abandon,omitempty" label:"放弃当前运行"`
	Reason  string `json:"reason,omitempty" label:"核对理由" maxLength:"500"`
}

func (s *Service) RegisterDeliveryServiceDeployModeRoute(m *http.ServeMux) {
	s.registerDeclared(m, httpx.RouteSpec{
		Method:     http.MethodPut,
		Pattern:    "/environments/{project}/delivery/projects/{projectId}/services/{serviceId}/deploy-mode",
		Permission: perm.PermDeliveryProjectWrite,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Tag:        "delivery",
		Summary:    "设置交付工程服务的部署方式",
		Request:    UpdateServiceDeployModeRequest{},
	}, s.updateDeliveryServiceDeployMode)
	s.registerDeclared(m, httpx.RouteSpec{
		Method:     http.MethodPost,
		Pattern:    "/environments/{project}/delivery/projects/{projectId}/services/{serviceId}/reconcile",
		Permission: perm.PermDeliveryProjectExecute,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Tag:        "delivery",
		Summary:    "核对或放弃交付工程服务的在途执行",
		Request:    ReconcileServiceRequest{},
	}, s.reconcileDeliveryService)
}

func (s *Service) latestDeployReceiptTx(ctx context.Context, tx *sql.Tx, serviceID string, callbackParam httpx.PortalInput) httpx.PortalInput {
	if isTrackableDeployReceipt(callbackParam) {
		return callbackParam
	}
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT i.receipt FROM delivery_engineering_items i
 JOIN delivery_engineering_runs r ON r.id=i.run_id
 WHERE i.service=$1 AND r.stage='deploy' AND i.receipt IS NOT NULL AND i.receipt <> '{}'::jsonb
 ORDER BY r.started DESC, i.position DESC LIMIT 1`, serviceID).Scan(&raw)
	if err != nil || len(raw) == 0 {
		return nil
	}
	var rec httpx.PortalInput
	if json.Unmarshal(raw, &rec) != nil {
		return nil
	}
	if isTrackableDeployReceipt(rec) {
		return rec
	}
	return nil
}

func isTrackableDeployReceipt(rec httpx.PortalInput) bool {
	if len(rec) == 0 {
		return false
	}
	switch httpx.PortalText(rec, "provider") {
	case "appDeploy":
		return httpx.PortalText(rec, "jobId") != ""
	case "appDeployGroup":
		return historicalText(rec, "id", "jobId") != ""
	case httpx.LegacyWatchProvider, recordformat.V1().Receipt.Provider:
		return httpx.PortalText(rec, "releaseId") != ""
	default:
		return false
	}
}

func (s *Service) resolveEngineeringDeployTimeoutTx(ctx context.Context, tx *sql.Tx, app string, snapshot, params httpx.PortalInput) int64 {
	for _, key := range []string{"deployTimeout", "timeOut", "timeout"} {
		if t := Int(params[key]); t >= 1 && t <= 604800 {
			return t
		}
	}
	serviceName := strings.TrimSpace(httpx.PortalText(snapshot, "serviceName"))
	if serviceName != "" {
		var catalogTimeout sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT deploy_timeout FROM delivery_services
 WHERE service_name=$1 AND ($2='' OR app_id=$2) AND deploy_timeout IS NOT NULL
 ORDER BY id LIMIT 1`, serviceName, app).Scan(&catalogTimeout)
		if errors.Is(err, sql.ErrNoRows) && app != "" {
			err = tx.QueryRowContext(ctx, `SELECT deploy_timeout FROM delivery_services
 WHERE service_name=$1 AND deploy_timeout IS NOT NULL
 ORDER BY id LIMIT 1`, serviceName).Scan(&catalogTimeout)
		}
		if err == nil && catalogTimeout.Valid && catalogTimeout.Int64 >= 1 && catalogTimeout.Int64 <= 604800 {
			return catalogTimeout.Int64
		}
	}
	if strings.EqualFold(httpx.PortalText(snapshot, "kind"), "appdeploy") {
		modelApp := historicalText(params, "appid", "appId")
		if modelApp == "" {
			modelApp = app
		}
		if modelApp == "" {
			modelApp = s.LegacyAppID()
		}
		modelID := httpx.PortalText(params, "id")
		if modelID == "" {
			modelID = httpx.PortalText(snapshot, "model")
		}
		if modelID != "" {
			isGroup := strings.EqualFold(httpx.PortalText(params, "templateType"), "groupModel")
			if estimated, err := deploy.EstimateDeliveryTemplateTimeout(ctx, tx, modelApp, modelID, isGroup); err == nil && estimated >= 1 && estimated <= 604800 {
				return estimated
			}
		}
	}
	return 3600
}

// updateDeliveryServiceDeployMode lets operators explicitly choose "template" (按模板部署)
// or "release" (按发布部署) for a service inside a delivery project (方案 6.7).
func (s *Service) updateDeliveryServiceDeployMode(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("project")
	deliveryProjectID := strings.TrimSpace(r.PathValue("projectId"))
	serviceID := strings.TrimSpace(r.PathValue("serviceId"))
	var in UpdateServiceDeployModeRequest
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
		httpx.FailField(w, "deployMode", "服务部署方式仅支持 template（按模板部署）或 release（按发布部署）")
		return
	}
	if mode == "release" {
		if len(in.GoRelease) == 0 ||
			strings.TrimSpace(httpx.PortalText(in.GoRelease, "artifactId")) == "" ||
			strings.TrimSpace(httpx.PortalText(in.GoRelease, "environment")) == "" {
			httpx.FailField(w, "goRelease", "按发布部署必须提供有效的发布配置（制品、部署目标与目标节点；配置版本留空时沿用上次成功发布的配置）")
			return
		}
		if nodes, ok := in.GoRelease["nodeIds"].([]any); !ok || len(nodes) == 0 {
			httpx.FailField(w, "goRelease.nodeIds", "按发布部署必须提供至少一个目标节点")
			return
		}
	}

	envDB, cleanup, err := s.OpenEnvDB(r.Context(), project)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer cleanup()

	tx, err := envDB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()

	var svcStatus, rawParam string
	err = tx.QueryRowContext(r.Context(), `SELECT coalesce(status,''), coalesce(deploy_parameter, '{}') FROM delivery_service_logs WHERE id=$1 AND project_id=$2 FOR UPDATE`, serviceID, deliveryProjectID).Scan(&svcStatus, &rawParam)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "交付工程服务记录不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	var hasActiveItem bool
	if err := tx.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM delivery_engineering_items i
 JOIN delivery_engineering_runs r ON r.id=i.run_id
 WHERE i.service=$1 AND r.ended IS NULL AND i.state IN ('waiting','dispatch','watch','unconfirmed','held'))`, serviceID).Scan(&hasActiveItem); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if hasActiveItem || svcStatus == "run" || svcStatus == "running" || svcStatus == "create" || svcStatus == "unconfirmed" {
		httpx.Fail(w, http.StatusConflict, "服务正在执行或处于待核对状态，不能修改部署方式")
		return
	}
	params := map[string]any{}
	if strings.TrimSpace(rawParam) != "" {
		if err := json.Unmarshal([]byte(rawParam), &params); err != nil {
			httpx.Fail(w, http.StatusUnprocessableEntity, "现有部署参数 JSON 格式无效，请先修复后再修改部署方式")
			return
		}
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
	if _, err := tx.ExecContext(r.Context(), `UPDATE delivery_service_logs SET deploy_parameter=$1, last_updated_by=$2, last_updated_time=now() WHERE id=$3 AND project_id=$4`, string(updatedRaw), actor.ID, serviceID, deliveryProjectID); err != nil {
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
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"projectId":  deliveryProjectID,
		"serviceId":  serviceID,
		"deployMode": mode,
		"params":     params,
	})
}

// reconcileDeliveryService inspects the associated deployment job/release for an
// engineering service (especially when "unconfirmed") and either writes back its
// actual terminal outcome or, when explicitly requested with abandon=true while
// still unresolved, terminates/marks the item failed and cancels subsequent items
// in the same M1/M2 batch (方案 3.8, 问题 25).
func (s *Service) reconcileDeliveryService(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("project")
	deliveryProjectID := strings.TrimSpace(r.PathValue("projectId"))
	serviceID := strings.TrimSpace(r.PathValue("serviceId"))
	var in ReconcileServiceRequest
	if r.Body != nil && r.ContentLength != 0 {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil && !errors.Is(err, io.EOF) {
			httpx.Fail(w, http.StatusBadRequest, "核对请求体格式无效")
			return
		}
	}
	action := strings.ToLower(strings.TrimSpace(in.Action))
	if in.Abandon {
		action = "abandon"
	}
	if action == "" {
		action = "check"
	}
	if action != "check" && action != "abandon" {
		httpx.FailField(w, "action", "核对动作仅支持 check 或 abandon")
		return
	}

	envDB, cleanup, err := s.OpenEnvDB(r.Context(), project)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer cleanup()

	tx, err := envDB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()

	var svcApp, svcStage, svcStatus, rawCallback string
	err = tx.QueryRowContext(r.Context(), `SELECT coalesce(app_id,''), coalesce(nullif(stage,''),'deploy'), coalesce(status,''), coalesce(callback_parameter,'{}')
 FROM delivery_service_logs WHERE id=$1 AND project_id=$2 FOR UPDATE`, serviceID, deliveryProjectID).Scan(&svcApp, &svcStage, &svcStatus, &rawCallback)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "交付工程服务记录不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defaultApp := svcApp
	if defaultApp == "" {
		defaultApp = s.LegacyAppID()
	}

	var item engineeringItem
	var rawInputs, rawReceipt []byte
	itemErr := tx.QueryRowContext(r.Context(), `SELECT r.id,r.project,r.actor,r.stage,r.level,r.state,i.service,i.state,i.stop_after,i.inputs,i.receipt
 FROM delivery_engineering_runs r JOIN delivery_engineering_items i ON i.run_id=r.id
 WHERE r.project=$1 AND i.service=$2 AND r.ended IS NULL
 ORDER BY r.started DESC LIMIT 1 FOR UPDATE OF r,i`, deliveryProjectID, serviceID).Scan(
		&item.run, &item.project, &item.actor, &item.stage, &item.level, &item.runState, &item.service, &item.state, &item.stop, &rawInputs, &rawReceipt)
	if itemErr != nil && !errors.Is(itemErr, sql.ErrNoRows) {
		httpx.InternalError(w, itemErr)
		return
	}

	if itemErr == nil {
		if item.state != "watch" && item.state != "unconfirmed" && item.state != "dispatch" {
			httpx.Fail(w, http.StatusConflict, "当前服务不处于执行中或待核对状态，无需核对")
			return
		}
		_ = json.Unmarshal(rawInputs, &item.config)
		_ = json.Unmarshal(rawReceipt, &item.receipt)
		if item.receipt == nil {
			item.receipt = httpx.PortalInput{}
		}
		var realState, realMsg string
		var rErr error
		if httpx.PortalText(item.receipt, "provider") != "" {
			realState, realMsg, rErr = s.engineeringReceiptForEnv(r.Context(), tx, project, defaultApp, item.receipt)
		} else {
			rErr = errors.New("缺少外部回执")
		}
		if rErr == nil && realState != "run" {
			delete(item.receipt, "unconfirmed")
			item.receipt["reconciled"] = true
			item.receipt["reconciledBy"] = actor.ID
			if err := s.advanceEngineeringCheck(r.Context(), tx, item, realState, realMsg); err != nil {
				httpx.InternalError(w, err)
				return
			}
			if err := tx.Commit(); err != nil {
				httpx.InternalError(w, err)
				return
			}
			_ = auditpkg.RecordEnv(r.Context(), s.controlDB(), auditpkg.Event{
				ProjectID: project, ActorID: actor.ID, ActorName: actor.ID,
				Action: "delivery.service.reconcile", ResourceType: "delivery.service",
				ResourceID: deliveryProjectID + "/" + serviceID, Outcome: "success",
				Detail: map[string]any{"action": action, "resolvedState": realState},
			})
			httpx.WriteJSON(w, http.StatusOK, map[string]any{
				"projectId":  deliveryProjectID,
				"serviceId":  serviceID,
				"state":      realState,
				"reconciled": true,
				"message":    realMsg,
				"receipt":    item.receipt,
			})
			return
		}
		if action == "abandon" {
			_ = s.stopSingleEngineeringReceipt(r.Context(), tx, project, defaultApp, actor.ID, item.receipt)
			delete(item.receipt, "unconfirmed")
			item.receipt["abandoned"] = true
			item.receipt["abandonedBy"] = actor.ID
			msg := "人工核对确认放弃"
			if reason := strings.TrimSpace(in.Reason); reason != "" {
				msg += "：" + reason
			}
			if err := s.completeEngineering(r.Context(), tx, item, "fail", msg, item.receipt); err != nil {
				httpx.InternalError(w, err)
				return
			}
			if err := tx.Commit(); err != nil {
				httpx.InternalError(w, err)
				return
			}
			_ = auditpkg.RecordEnv(r.Context(), s.controlDB(), auditpkg.Event{
				ProjectID: project, ActorID: actor.ID, ActorName: actor.ID,
				Action: "delivery.service.reconcile_abandon", ResourceType: "delivery.service",
				ResourceID: deliveryProjectID + "/" + serviceID, Outcome: "success",
				Detail: map[string]any{"reason": strings.TrimSpace(in.Reason)},
			})
			httpx.WriteJSON(w, http.StatusOK, map[string]any{
				"projectId":  deliveryProjectID,
				"serviceId":  serviceID,
				"state":      "fail",
				"reconciled": true,
				"abandoned":  true,
				"message":    msg,
				"receipt":    item.receipt,
			})
			return
		}
		if err := tx.Commit(); err != nil {
			httpx.InternalError(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"projectId":    deliveryProjectID,
			"serviceId":    serviceID,
			"state":        item.state,
			"receiptState": "run",
			"reconciled":   false,
			"message":      "关联作业仍在执行中或暂不可读，保持当前状态",
			"receipt":      item.receipt,
		})
		return
	}

	// No active engineering item: inspect callback_parameter on delivery_service_logs.
	var cb httpx.PortalInput
	_ = json.Unmarshal([]byte(rawCallback), &cb)
	receipt := s.latestDeployReceiptTx(r.Context(), tx, serviceID, cb)
	if len(receipt) > 0 {
		realState, realMsg, rErr := s.engineeringReceiptForEnv(r.Context(), tx, project, defaultApp, receipt)
		if rErr == nil && realState != "run" && realState != svcStatus {
			delete(receipt, "unconfirmed")
			receipt["reconciled"] = true
			receipt["reconciledBy"] = actor.ID
			if err := writeEngineeringLog(r.Context(), tx, serviceID, svcStage, realState, realMsg, actor.ID, receipt); err != nil {
				httpx.InternalError(w, err)
				return
			}
			if err := tx.Commit(); err != nil {
				httpx.InternalError(w, err)
				return
			}
			_ = auditpkg.RecordEnv(r.Context(), s.controlDB(), auditpkg.Event{
				ProjectID: project, ActorID: actor.ID, ActorName: actor.ID,
				Action: "delivery.service.reconcile", ResourceType: "delivery.service",
				ResourceID: deliveryProjectID + "/" + serviceID, Outcome: "success",
				Detail: map[string]any{"action": action, "resolvedState": realState},
			})
			httpx.WriteJSON(w, http.StatusOK, map[string]any{
				"projectId":  deliveryProjectID,
				"serviceId":  serviceID,
				"state":      realState,
				"reconciled": true,
				"message":    realMsg,
				"receipt":    receipt,
			})
			return
		}
	}
	if action == "abandon" && svcStatus == "unconfirmed" {
		if receipt == nil {
			receipt = httpx.PortalInput{}
		}
		delete(receipt, "unconfirmed")
		receipt["abandoned"] = true
		receipt["abandonedBy"] = actor.ID
		msg := "人工核对确认放弃"
		if reason := strings.TrimSpace(in.Reason); reason != "" {
			msg += "：" + reason
		}
		if err := writeEngineeringLog(r.Context(), tx, serviceID, svcStage, "fail", msg, actor.ID, receipt); err != nil {
			httpx.InternalError(w, err)
			return
		}
		if err := tx.Commit(); err != nil {
			httpx.InternalError(w, err)
			return
		}
		_ = auditpkg.RecordEnv(r.Context(), s.controlDB(), auditpkg.Event{
			ProjectID: project, ActorID: actor.ID, ActorName: actor.ID,
			Action: "delivery.service.reconcile_abandon", ResourceType: "delivery.service",
			ResourceID: deliveryProjectID + "/" + serviceID, Outcome: "success",
			Detail: map[string]any{"reason": strings.TrimSpace(in.Reason)},
		})
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"projectId":  deliveryProjectID,
			"serviceId":  serviceID,
			"state":      "fail",
			"reconciled": true,
			"abandoned":  true,
			"message":    msg,
			"receipt":    receipt,
		})
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"projectId":  deliveryProjectID,
		"serviceId":  serviceID,
		"state":      svcStatus,
		"reconciled": false,
		"message":    "当前服务无待核对的在途任务",
		"receipt":    receipt,
	})
}
