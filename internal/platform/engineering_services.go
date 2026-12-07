package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/lib/pq"
)

const engineeringServiceAPI = "/liveops/model/api/deploy/project/service"

func (s *Server) registerEngineeringServices(m *http.ServeMux) {
	for _, name := range []string{"retry", "retry/batch", "dialingstart", "dialingtest", "dialingtest/all", "goon", "start", "schedule"} {
		m.Handle("POST "+engineeringServiceAPI+"/"+name, s.legacyAccess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var out any
			var err error
			ctx := r.Context()
			user := r.Header.Get("userid")
			q := r.URL.Query()
			switch name {
			case "start":
				err = s.enableEngineeringSchedule(ctx, q.Get("projectId"), user)
			case "schedule":
				_, err = s.processEngineering(ctx)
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
						err = policyError("缺少服务编号列表")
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
						err = policyError(strings.Join(issues, ", "))
					}
				}
			}
			engineeringResult(w, r, out, err)
		})))
	}
}
func (s *Server) retryEngineeringService(ctx context.Context, id, user, stage string) error {
	if id == "" {
		return policyError("服务编号不能为空")
	}
	var project, level, currentStage, status string
	err := s.DB.QueryRowContext(ctx, "SELECT project_id,coalesce(deploy_level,''),coalesce(stage,'deploy'),status FROM legacy_deploy_service_log WHERE id=$1", id).
		Scan(&project, &level, &currentStage, &status)
	if err != nil {
		return err
	}
	if stage == "deploy" {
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
		if err = s.DB.QueryRowContext(ctx, "SELECT status FROM legacy_deploy_service_log WHERE id=$1", id).Scan(&status); err != nil {
			return err
		}
		if status == "success" {
			return nil
		}
		if status == "run" || status == "running" {
			return policyError("上一项任务仍在执行，等待已登记回执")
		}
	}
	action := engineeringServiceAPI + "/dialingtest"
	if stage == "start" {
		action = engineeringServiceAPI + "/dialingstart"
	}
	_, err = s.createEngineeringRun(ctx, engineeringRunInput{project: project, stage: stage, level: level, kind: "single", services: []string{id}, action: action}, user)
	return err
}
func (s *Server) testAllEngineeringServices(ctx context.Context, project, user string) error {
	if project == "" {
		return policyError("工程编号不能为空")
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
	if err = tx.QueryRowContext(ctx, "SELECT id FROM legacy_deploy_project WHERE id=$1 FOR UPDATE", project).Scan(&p); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, "SELECT id,coalesce(deploy_level,'') FROM legacy_deploy_service_log WHERE project_id=$1 ORDER BY batch_id,id", project)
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
func (s *Server) enableEngineeringSchedule(ctx context.Context, project, user string) error {
	if project == "" {
		return policyError("工程编号不能为空")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = authorizeChange(ctx, tx, s.legacyProject(), user, "operator"); err != nil {
		return err
	}
	var p string
	if err = tx.QueryRowContext(ctx, "SELECT id FROM legacy_deploy_project WHERE id=$1 FOR UPDATE", project).Scan(&p); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE legacy_deploy_service_log l SET status=CASE WHEN EXISTS(SELECT 1 FROM liveops_engineering_items i JOIN liveops_engineering_runs r ON r.id=i.run_id WHERE i.service=l.id AND r.ended IS NULL) THEN 'create' ELSE 'inplan' END,stage=coalesce(nullif(l.stage,''),'deploy'),last_updated_by=$2,last_updated_time=clock_timestamp() WHERE project_id=$1 AND status='suspend'`, project, user)
	if err == nil {
		_, err = tx.ExecContext(ctx, "INSERT INTO legacy_deploy_schedule VALUES($1,'runBatch') ON CONFLICT(project_id) DO UPDATE SET run_type='runBatch'", project)
	}
	if err == nil {
		_, err = tx.ExecContext(ctx, "INSERT INTO liveops_engineering_schedules(project,actor) VALUES($1,$2) ON CONFLICT(project) DO UPDATE SET actor=$2", project, user)
	}
	if err == nil {
		err = audit(ctx, tx, s.legacyProject(), user, "delivery.schedule.start", project)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Server) scheduleNextEngineering(ctx context.Context) (bool, error) {
	var project, actor, level, stage string
	var ids []string
	err := s.DB.QueryRowContext(ctx, `WITH candidates AS(
 SELECT l.project_id,l.batch_id,coalesce(l.deploy_level,'') level,coalesce(nullif(l.stage,''),'deploy') stage,s.actor,l.id,min(l.batch_id) OVER(PARTITION BY l.project_id) first_batch
 FROM liveops_engineering_schedules s JOIN legacy_deploy_schedule sched ON sched.project_id=s.project AND sched.run_type='runBatch'
 JOIN legacy_deploy_service_log l ON l.project_id=s.project AND l.status='inplan'
 WHERE NOT EXISTS(SELECT 1 FROM liveops_engineering_runs r WHERE r.project=s.project AND r.ended IS NULL)
 AND NOT EXISTS(SELECT 1 FROM legacy_deploy_service_log p WHERE p.project_id=l.project_id AND p.batch_id<=l.batch_id
 AND p.status IN('run','running','create')))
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
		var invalid *releaseError
		if errors.As(err, &invalid) {
			// A revoked actor or an invalid binding must not starve other environments or projects.
			_, pauseErr := s.DB.ExecContext(ctx, `UPDATE legacy_deploy_schedule SET run_type='paused/runBatch' WHERE project_id=$1 AND run_type='runBatch'
			 AND EXISTS(SELECT 1 FROM liveops_engineering_schedules WHERE project=$1 AND actor=$2)`, project, actor)
			return pauseErr == nil, pauseErr
		}
	}
	return err == nil, err
}
func (s *Server) refreshEngineeringService(ctx context.Context, id, actor string) (any, error) {
	return s.refreshEngineeringServiceMode(ctx, id, actor, false, false)
}

func (s *Server) refreshEngineeringServiceMode(ctx context.Context, id, actor string, manual, activateSingle bool) (any, error) {
	if id == "" {
		return nil, policyError("服务编号不能为空")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var history engineeringHistory
	var active bool
	err = tx.QueryRowContext(ctx, `SELECT project_id,app_id,deploy_type,coalesce(stage,'deploy'),coalesce(status,''),
 coalesce(callback_parameter,''),coalesce(nullif(CASE stage WHEN 'test' THEN dialing_test WHEN 'start' THEN start_result ELSE deploy_result END,''),'{}'),
 coalesce(begin_time>=clock_timestamp()-interval '5 seconds',false),
 EXISTS(SELECT 1 FROM liveops_engineering_runs r JOIN liveops_engineering_items i ON i.run_id=r.id
  WHERE r.project=l.project_id AND i.service=l.id AND r.ended IS NULL)
 FROM legacy_deploy_service_log l WHERE id=$1`, id).Scan(&history.project, &history.app, &history.kind, &history.stage, &history.state, &history.callback, &history.result, &history.recentDeployment, &active)
	if err != nil {
		return nil, err
	}
	project, document := history.project, history.result
	// Do not hold membership or project locks while the old report is read.
	// The historical write path checks the latest permission under lock.
	deferredAuth := !active && history.stage == "start" && (history.state == "run" || history.state == "running")
	if !deferredAuth {
		if err = authorizeChange(ctx, tx, s.legacyProject(), actor, "operator"); err != nil {
			return nil, err
		}
	}
	if err = allowDeploy(ctx, tx, s.legacyProject(), history.app, actor); err != nil {
		return nil, err
	}
	var item engineeringItem
	var raw, inputs []byte
	err = tx.QueryRowContext(ctx, `SELECT r.id,r.project,r.stage,r.level,r.actor,r.state,i.service,i.state,i.stop_after,i.receipt,i.inputs
 FROM liveops_engineering_runs r JOIN liveops_engineering_items i ON r.id=i.run_id WHERE r.project=$2 AND i.service=$1 AND i.state='watch' ORDER BY r.started DESC LIMIT 1 FOR UPDATE OF r,i`, id, project).Scan(&item.run, &item.project, &item.stage, &item.level, &item.actor, &item.runState, &item.service, &item.state, &item.stop, &raw, &inputs)
	if err == nil {
		if deferredAuth {
			// A protected queue entry appeared after the history snapshot.
			return nil, policyError("服务已由当前执行队列接管")
		}
		if err = json.Unmarshal(raw, &item.receipt); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(inputs, &item.config); err != nil {
			return nil, err
		}
		if mapField(item.receipt, "oldStartup") != nil {
			status, e := s.readQueuedHistoricalStart(ctx, item)
			if e != nil {
				return nil, e
			}
			if err = s.queuedHistoricalStart(ctx, tx, item, status); err != nil {
				return nil, err
			}
		} else {
			state, msg, e := s.engineeringReceipt(ctx, tx, item.receipt)
			if e != nil {
				return nil, e
			}
			if state != "run" {
				if err = s.advanceEngineeringCheck(ctx, tx, item, state, msg); err != nil {
					return nil, err
				}
			}
		}
		if document, err = readEngineeringServiceStage(ctx, tx, id, item.stage); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	} else if manual && history.state == "create" {
		document, err = s.resumeImportedEngineeringStage(ctx, tx, history, id, actor)
		if err != nil {
			return nil, err
		}
	} else if document, err = checkHistoricalEngineering(ctx, tx, history, id, actor, s, manual); err != nil {
		return nil, err
	}
	var out portalInput
	if err = json.Unmarshal([]byte(document), &out); err != nil {
		return nil, err
	}
	if manual && history.stage == "deploy" {
		if result := mapField(out, "result"); portalText(result, "status") != "" && result["data"] != nil {
			out = result
		}
	}
	if activateSingle {
		if deferredAuth {
			if err = authorizeChange(ctx, tx, s.legacyProject(), actor, "operator"); err != nil {
				return nil, err
			}
			if err = allowDeploy(ctx, tx, s.legacyProject(), history.app, actor); err != nil {
				return nil, err
			}
		}
		if err = registerEngineeringSingleSchedule(ctx, tx, project, id, actor); err != nil {
			return nil, err
		}
	}
	return out, tx.Commit()
}
