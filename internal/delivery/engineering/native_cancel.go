package engineering

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hiops/internal/httpx"

	"hiops/internal/deploy"
	"hiops/internal/store"
)

func (s *Service) cancelEngineeringNativeReleases(ctx context.Context, tx *sql.Tx, run, actor string) error {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT i.receipt->>'releaseId' FROM `+store.LegacyTablePrefix+`engineering_items i
 WHERE i.run_id=$1 AND i.state='watch' AND i.receipt->>'provider'='`+httpx.LegacyWatchProvider+`'
 AND nullif(i.receipt->>'releaseId','') IS NOT NULL`, run)
	if err != nil {
		return err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err = rows.Close(); err != nil {
		return err
	}
	project := s.legacyProject()
	if len(ids) > 0 {
		if err = lockReleaseProject(ctx, tx, project); err != nil {
			return err
		}
		for _, id := range ids {
			var state, app string
			var requested bool
			err = tx.QueryRowContext(ctx, `SELECT status,application,cancel_requested FROM relay_releases
 WHERE id=$1 AND project_id=$2 FOR UPDATE`, id, project).Scan(&state, &app, &requested)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			if requested || (state != "queued" && state != "running") {
				continue
			}
			if err = allowDeploy(ctx, tx, project, app, actor); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, "UPDATE relay_releases SET cancel_requested=true,updated_at=clock_timestamp() WHERE id=$1", id); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `WITH changed AS (
 UPDATE relay_release_tasks SET status='cancelled',message='工程请求取消，节点尚未安装',updated_at=clock_timestamp()
 WHERE release_id=$1 AND status='queued' AND NOT result_uncertain RETURNING id,node_id,progress,message)
 INSERT INTO relay_release_events(release_id,task_id,node_id,kind,status,progress,message)
 SELECT $1,id,node_id,'task.cancelled','cancelled',progress,message FROM changed`, id); err != nil {
				return err
			}
			if err = addReleaseEvent(ctx, tx, id, "", "", "release.cancel_requested", state, 0, "工程已登记取消，等待在途节点回执"); err != nil {
				return err
			}
			if err = refreshRelease(ctx, tx, id); err != nil {
				return err
			}
		}
	}
	return s.cancelEngineeringLocalAppDeploy(ctx, tx, run, actor)
}

func (s *Service) cancelEngineeringLocalAppDeploy(ctx context.Context, tx *sql.Tx, run, actor string) error {
	rows, err := tx.QueryContext(ctx, `SELECT i.service, i.receipt FROM `+store.LegacyTablePrefix+`engineering_items i
 WHERE i.run_id=$1 AND i.state='watch' AND i.receipt->>'provider' IN ('appDeploy','appDeployGroup','checks')`, run)
	if err != nil {
		return err
	}
	type watchRow struct {
		service string
		raw     []byte
	}
	var watched []watchRow
	for rows.Next() {
		var w watchRow
		if err = rows.Scan(&w.service, &w.raw); err != nil {
			rows.Close()
			return err
		}
		watched = append(watched, w)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err = rows.Close(); err != nil {
		return err
	}
	if len(watched) == 0 {
		return nil
	}
	project, defaultApp := s.legacyProject(), s.legacyAppID()
	stopTarget := func(target portalInput) (bool, error) {
		provider := portalText(target, "provider")
		if provider != "appDeploy" && provider != "appDeployGroup" {
			return false, nil
		}
		app := portalText(target, "appId")
		if app == "" {
			app = defaultApp
		}
		if err := allowDeploy(ctx, tx, project, app, actor); err != nil {
			return false, err
		}
		family, id := "dp_appmodel_job_t", portalText(target, "jobId")
		if provider == "appDeployGroup" {
			family = "dp_appmodelgroupjob_t"
			id = historicalText(target, "id", "jobId")
		}
		return deploy.StopLocalDeployment(ctx, tx, app, family, id)
	}
	for _, w := range watched {
		var receipt portalInput
		if err := json.Unmarshal(w.raw, &receipt); err != nil {
			continue
		}
		cancelled := false
		switch portalText(receipt, "provider") {
		case "appDeploy", "appDeployGroup":
			ok, err := stopTarget(receipt)
			if err != nil {
				return err
			}
			cancelled = ok
		case "checks":
			checks, _ := receipt["checks"].([]any)
			for _, item := range checks {
				if check, ok := item.(map[string]any); ok {
					stopped, err := stopTarget(check)
					if err != nil {
						return err
					}
					cancelled = cancelled || stopped
				}
			}
		}
		if cancelled {
			if _, err := tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`engineering_items
 SET receipt=receipt || '{"localCancelled":"true"}'::jsonb, due=clock_timestamp()
 WHERE run_id=$1 AND service=$2 AND state='watch'`, run, w.service); err != nil {
				return err
			}
		}
	}
	return nil
}
