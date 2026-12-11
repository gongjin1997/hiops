package engineering

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/lib/pq"
	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/release"
	"hiops/internal/scheduler"
)

const engineeringServiceAPI = httpx.LegacyPrefix + "/model/api/deploy/project/service"

func (s *Service) registerEngineeringServices(m *http.ServeMux) {
	for _, name := range []string{"retry", "retry/batch", "dialingstart", "dialingtest", "dialingtest/all", "goon", "start", "schedule"} {
		m.Handle("POST "+engineeringServiceAPI+"/"+name, s.LegacyAccess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var out any
			var err error
			ctx := r.Context()
			user := r.Header.Get("userid")
			q := r.URL.Query()
			switch name {
			case "start":
				err = s.enableEngineeringSchedule(ctx, q.Get("projectId"), user)
			case "schedule":
				var taskID int64
				taskID, _, err = scheduler.Enqueue(ctx, s.DB, scheduler.EnqueueInput{
					Kind:      KindEngineeringRun,
					Env:       s.LegacyProject(),
					DedupeKey: "poll:" + s.LegacyProject(),
					Payload:   map[string]any{"trigger": "manual", "actor": user},
				})
				if err == nil {
					out = map[string]any{"queued": true, "taskId": taskID}
				}
			case "dialingtest/all":
				err = s.testAllEngineeringServices(ctx, q.Get("projectId"), user)
			case "goon":
				out, err = s.refreshEngineeringServiceMode(ctx, q.Get("id"), user, true, true)
			default:
				ids := []string{q.Get("id")}
				stage := "deploy"
				if name == "retry/batch" {
					var extra any
					d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
					if e := d.Decode(&ids); e != nil || d.Decode(&extra) != io.EOF || len(ids) == 0 {
						err = iam.PolicyError("缺少服务编号列表")
					}
				} else if name == "dialingstart" {
					stage = "start"
				} else if name == "dialingtest" {
					stage = "test"
				}
				if err == nil {
					issues := []string{}
					for _, id := range ids {
						e := s.retryEngineeringService(ctx, id, user, stage)
						if e != nil {
							if name != "retry/batch" {
								err = e
								break
							}
							issues = append(issues, "部署服务id["+id+"]执行失败，"+engineeringErrorMessage(e))
						}
					}
					if len(issues) > 0 {
						err = iam.PolicyError(strings.Join(issues, ", "))
					}
				}
			}
			engineeringResult(w, r, out, err)
		})))
	}
}
func (s *Service) retryEngineeringService(ctx context.Context, id, user, stage string) error {
	if id == "" {
		return iam.PolicyError("服务编号不能为空")
	}
	var project, level, currentStage, status string
	err := s.DB.QueryRowContext(ctx, "SELECT project_id,coalesce(deploy_level,''),coalesce(stage,'deploy'),status FROM delivery_service_logs WHERE id=$1", id).
		Scan(&project, &level, &currentStage, &status)
	if err != nil {
		return err
	}
	if stage == "deploy" {
		alreadySucceeded, err := s.reconcilePreviousDeployBeforeRetry(ctx, id, user)
		if err != nil {
			return err
		}
		if alreadySucceeded {
			return nil
		}
		_, err = s.createEngineeringRun(ctx, engineeringRunInput{
			project: project, stage: stage, level: level, kind: "single", services: []string{id}, retryDeploy: true,
			action: engineeringServiceAPI + "/retry",
		}, user)
		return err
	}
	if currentStage == stage && (status == "run" || status == "running") {
		if _, err = s.refreshEngineeringService(ctx, id, user); err != nil {
			return err
		}
		if err = s.DB.QueryRowContext(ctx, "SELECT status FROM delivery_service_logs WHERE id=$1", id).Scan(&status); err != nil {
			return err
		}
		if status == "success" {
			return nil
		}
		if status == "run" || status == "running" {
			return iam.PolicyError("上一项任务仍在执行，等待已登记回执")
		}
	}
	action := engineeringServiceAPI + "/dialingtest"
	if stage == "start" {
		action = engineeringServiceAPI + "/dialingstart"
	}
	_, err = s.createEngineeringRun(ctx, engineeringRunInput{project: project, stage: stage, level: level, kind: "single", services: []string{id}, action: action}, user)
	return err
}
func (s *Service) testAllEngineeringServices(ctx context.Context, project, user string) error {
	if project == "" {
		return iam.PolicyError("工程编号不能为空")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext($1))", "legacy-delivery/service-project/"+project); err != nil {
		return err
	}
	var p string
	if err = tx.QueryRowContext(ctx, "SELECT id FROM delivery_projects WHERE id=$1 FOR UPDATE", project).Scan(&p); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, "SELECT id,coalesce(deploy_level,'') FROM delivery_service_logs WHERE project_id=$1 ORDER BY batch_id,id", project)
	if err != nil {
		return err
	}
	var selected [][2]string
	for rows.Next() {
		var id, level string
		if err = rows.Scan(&id, &level); err != nil {
			rows.Close()
			return err
		}
		selected = append(selected, [2]string{id, level})
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, item := range selected {
		_, err = s.queueEngineeringTx(ctx, tx, engineeringRunInput{project: project, level: item[1], kind: "single", stage: "test", services: []string{item[0]}, action: engineeringServiceAPI + "/dialingtest/all"}, user)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}
func (s *Service) enableEngineeringSchedule(ctx context.Context, project, user string) error {
	if project == "" {
		return iam.PolicyError("工程编号不能为空")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = release.AuthorizeChange(ctx, tx, s.LegacyProject(), user, "operator"); err != nil {
		return err
	}
	var p string
	if err = tx.QueryRowContext(ctx, "SELECT id FROM delivery_projects WHERE id=$1 FOR UPDATE", project).Scan(&p); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE delivery_service_logs l SET status=CASE WHEN EXISTS(SELECT 1 FROM delivery_engineering_items i JOIN delivery_engineering_runs r ON r.id=i.run_id WHERE i.service=l.id AND r.ended IS NULL) THEN 'create' ELSE 'inplan' END,stage=coalesce(nullif(l.stage,''),'deploy'),last_updated_by=$2,last_updated_time=clock_timestamp() WHERE project_id=$1 AND status='suspend'`, project, user)
	if err == nil {
		_, err = tx.ExecContext(ctx, "INSERT INTO delivery_project_schedules VALUES($1,'runBatch') ON CONFLICT(project_id) DO UPDATE SET run_type='runBatch'", project)
	}
	if err == nil {
		_, err = tx.ExecContext(ctx, "INSERT INTO delivery_engineering_schedules(project,actor) VALUES($1,$2) ON CONFLICT(project) DO UPDATE SET actor=$2", project, user)
	}
	if err == nil {
		err = auditpkg.Record(ctx, tx, s.LegacyProject(), user, "delivery.schedule.start", project)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Service) scheduleNextEngineering(ctx context.Context) (bool, error) {
	var project, actor, level, stage string
	var ids []string
	err := s.DB.QueryRowContext(ctx, `WITH candidates AS(
 SELECT l.project_id,l.batch_id,coalesce(l.deploy_level,'') level,coalesce(nullif(l.stage,''),'deploy') stage,s.actor,l.id,min(l.batch_id) OVER(PARTITION BY l.project_id) first_batch
 FROM delivery_engineering_schedules s JOIN delivery_project_schedules sched ON sched.project_id=s.project AND sched.run_type='runBatch'
 JOIN delivery_service_logs l ON l.project_id=s.project AND l.status='inplan'
 WHERE NOT EXISTS(SELECT 1 FROM delivery_engineering_runs r WHERE r.project=s.project AND r.ended IS NULL)
 AND NOT EXISTS(SELECT 1 FROM delivery_service_logs p WHERE p.project_id=l.project_id AND p.batch_id<=l.batch_id
 AND p.status IN('run','running','create','unconfirmed')))
 SELECT project_id,actor,level,stage,array_agg(id ORDER BY id) FROM candidates WHERE batch_id=first_batch
 GROUP BY project_id,actor,level,stage ORDER BY project_id,CASE stage WHEN 'test' THEN 0 WHEN 'start' THEN 1 ELSE 2 END,level LIMIT 1`).Scan(&project, &actor, &level, &stage, pq.Array(&ids))
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_, err = s.createEngineeringRun(ctx, engineeringRunInput{project: project, level: level, kind: "batch", stage: stage, services: ids, scheduled: true}, actor)
	if err != nil {
		var invalid *httpx.ReleaseError
		if errors.As(err, &invalid) {
			// A revoked actor or an invalid binding must not starve other environments or projects.
			_, pauseErr := s.DB.ExecContext(ctx, `UPDATE delivery_project_schedules SET run_type='paused/runBatch' WHERE project_id=$1 AND run_type='runBatch'
			 AND EXISTS(SELECT 1 FROM delivery_engineering_schedules WHERE project=$1 AND actor=$2)`, project, actor)
			return pauseErr == nil, pauseErr
		}
	}
	return err == nil, err
}
func (s *Service) refreshEngineeringService(ctx context.Context, id, actor string) (any, error) {
	return s.refreshEngineeringServiceMode(ctx, id, actor, false, false)
}

func (s *Service) refreshEngineeringServiceMode(ctx context.Context, id, actor string, manual, _ bool) (any, error) {
	if id == "" {
		return nil, iam.PolicyError("服务编号不能为空")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var project, app, stage, document string
	err = tx.QueryRowContext(ctx, `SELECT project_id,app_id,coalesce(stage,'deploy'),
 coalesce(nullif(CASE stage WHEN 'test' THEN dialing_test WHEN 'start' THEN start_result ELSE deploy_result END,''),'{}')
 FROM delivery_service_logs WHERE id=$1`, id).Scan(&project, &app, &stage, &document)
	if err != nil {
		return nil, err
	}
	if err = release.AuthorizeChange(ctx, tx, s.LegacyProject(), actor, "operator"); err != nil {
		return nil, err
	}
	if err = iam.AllowDeploy(ctx, tx, s.LegacyProject(), app, actor); err != nil {
		return nil, err
	}
	var item engineeringItem
	var raw, inputs []byte
	err = tx.QueryRowContext(ctx, `SELECT r.id,r.project,r.stage,r.level,r.actor,r.state,i.service,i.state,i.stop_after,i.receipt,i.inputs
 FROM delivery_engineering_runs r JOIN delivery_engineering_items i ON r.id=i.run_id WHERE r.project=$2 AND i.service=$1 AND i.state IN ('watch','unconfirmed') ORDER BY r.started DESC LIMIT 1 FOR UPDATE OF r,i`, id, project).Scan(&item.run, &item.project, &item.stage, &item.level, &item.actor, &item.runState, &item.service, &item.state, &item.stop, &raw, &inputs)
	if err == nil {
		if err = json.Unmarshal(raw, &item.receipt); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(inputs, &item.config); err != nil {
			return nil, err
		}
		state, msg, e := s.engineeringReceipt(ctx, tx, item.receipt)
		if e != nil {
			return nil, e
		}
		if state != "run" {
			if err = s.advanceEngineeringCheck(ctx, tx, item, state, msg); err != nil {
				return nil, err
			}
		}
		if document, err = readEngineeringServiceStage(ctx, tx, id, item.stage); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	var out httpx.PortalInput
	if err = json.Unmarshal([]byte(document), &out); err != nil {
		return nil, err
	}
	if manual && stage == "deploy" {
		if result := mapField(out, "result"); httpx.PortalText(result, "status") != "" && result["data"] != nil {
			out = result
		}
	}
	return out, tx.Commit()
}

func readEngineeringServiceStage(ctx context.Context, tx *sql.Tx, id, stage string) (string, error) {
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT coalesce(nullif(CASE $2 WHEN 'test' THEN dialing_test
 WHEN 'start' THEN start_result ELSE deploy_result END,''),'{}')
 FROM delivery_service_logs WHERE id=$1`, id, stage).Scan(&raw)
	return raw, err
}

// reconcilePreviousDeployBeforeRetry enforces 方案 6.7 / 问题 26: before starting a
// deploy retry, inspect the previous associated deployment job/release. If it is
// still running, reject the retry; if it already succeeded while the service log
// recorded a non-success/unconfirmed status, write back success instead of
// launching a duplicate deployment.
func (s *Service) reconcilePreviousDeployBeforeRetry(ctx context.Context, id, user string) (bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	var project, app, status, rawCallback string
	err = tx.QueryRowContext(ctx, `SELECT project_id,coalesce(app_id,''),coalesce(status,''),coalesce(callback_parameter,'{}')
 FROM delivery_service_logs WHERE id=$1 FOR UPDATE`, id).Scan(&project, &app, &status, &rawCallback)
	if err != nil {
		return false, err
	}
	if err = release.AuthorizeChange(ctx, tx, s.LegacyProject(), user, "operator"); err != nil {
		return false, err
	}
	if err = iam.AllowDeploy(ctx, tx, s.LegacyProject(), app, user); err != nil {
		return false, err
	}

	var item engineeringItem
	var rawInputs, rawReceipt []byte
	itemErr := tx.QueryRowContext(ctx, `SELECT r.id,r.project,r.actor,r.stage,r.level,r.state,i.service,i.state,i.stop_after,i.inputs,i.receipt
 FROM delivery_engineering_runs r JOIN delivery_engineering_items i ON r.id=i.run_id
 WHERE r.project=$1 AND i.service=$2 AND r.ended IS NULL
 ORDER BY r.started DESC LIMIT 1 FOR UPDATE OF r,i`, project, id).Scan(
		&item.run, &item.project, &item.actor, &item.stage, &item.level, &item.runState, &item.service, &item.state, &item.stop, &rawInputs, &rawReceipt)
	if itemErr == nil {
		if item.state != "unconfirmed" {
			return false, iam.PolicyError("部署任务处于执行中状态，不能重试")
		}
		_ = json.Unmarshal(rawInputs, &item.config)
		_ = json.Unmarshal(rawReceipt, &item.receipt)
		if httpx.PortalText(item.receipt, "provider") == "" {
			return false, iam.PolicyError("上一项任务结果待核对，请先核对或确认放弃后再重试")
		}
		prevState, prevMsg, rErr := s.engineeringReceipt(ctx, tx, item.receipt)
		if rErr != nil || prevState == "run" {
			return false, iam.PolicyError("上一次关联的部署作业仍在执行中或待核对，请先终止或等待其结束后再重试")
		}
		delete(item.receipt, "unconfirmed")
		item.receipt["reconciled"] = true
		if err = s.advanceEngineeringCheck(ctx, tx, item, prevState, prevMsg); err != nil {
			return false, err
		}
		if err = tx.Commit(); err != nil {
			return false, err
		}
		return prevState == "success", nil
	} else if !errors.Is(itemErr, sql.ErrNoRows) {
		return false, itemErr
	}

	var cb httpx.PortalInput
	_ = json.Unmarshal([]byte(rawCallback), &cb)
	prevReceipt := s.latestDeployReceiptTx(ctx, tx, id, cb)
	if len(prevReceipt) > 0 {
		prevState, prevMsg, rErr := s.engineeringReceipt(ctx, tx, prevReceipt)
		if rErr == nil {
			if prevState == "run" {
				return false, iam.PolicyError("上一次关联的部署作业仍在执行中，请先终止或等待其结束后再重试")
			}
			if prevState == "success" && status != "success" {
				delete(prevReceipt, "unconfirmed")
				prevReceipt["reconciled"] = true
				if err = writeEngineeringLog(ctx, tx, id, "deploy", "success", prevMsg, user, prevReceipt); err != nil {
					return false, err
				}
				return true, tx.Commit()
			}
		} else if status == "unconfirmed" {
			return false, iam.PolicyError("上一项任务结果待核对，请先核对或确认放弃后再重试")
		}
	}
	if status == "unconfirmed" {
		return false, iam.PolicyError("上一项任务结果待核对，请先核对或确认放弃后再重试")
	}
	return false, nil
}
