package platform

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"
)

func (s *Server) cancelRelease(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "operator")
	if !ok {
		return
	}
	project, id := r.PathValue("project"), r.PathValue("release")
	if err := s.cancelReleaseTransaction(r.Context(), project, id, actor.ID); err != nil {
		respondReleaseError(w, err)
		return
	}
	s.writeReleaseDetail(w, r, id, http.StatusOK)
}

func (s *Server) cancelReleaseTransaction(ctx context.Context, project, id, actor string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockReleaseProject(ctx, tx, project); err != nil {
		return err
	}
	if err := authorizeChange(ctx, tx, project, actor, "operator"); err != nil {
		return err
	}
	var status string
	var already bool
	var application string
	if err := tx.QueryRowContext(ctx, `SELECT status,cancel_requested,application FROM relay_releases WHERE id=$1 AND project_id=$2`, id, project).Scan(&status, &already, &application); err != nil {
		return err
	}
	if err := allowDeploy(ctx, tx, project, application, actor); err != nil {
		return err
	}
	if already {
		return tx.Commit()
	}
	if status != "queued" && status != "running" {
		return releaseConflict("发布已结束")
	}
	if _, err := tx.ExecContext(ctx, `UPDATE relay_releases SET cancel_requested=true,updated_at=clock_timestamp() WHERE id=$1`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
WITH changed AS (
	UPDATE relay_release_tasks SET status='cancelled',message='尚未安装，已取消',updated_at=clock_timestamp()
	WHERE release_id=$1 AND status='queued' AND NOT result_uncertain
	RETURNING id,node_id,progress,message
) INSERT INTO relay_release_events(release_id,task_id,node_id,kind,status,progress,message)
SELECT $1,id,node_id,'task.cancelled','cancelled',progress,message FROM changed`, id); err != nil {
		return err
	}
	if err := addReleaseEvent(ctx, tx, id, "", "", "release.cancel_requested", status, 0, "已登记取消，正在确认在途节点"); err != nil {
		return err
	}
	if err := refreshRelease(ctx, tx, id); err != nil {
		return err
	}
	if err := audit(ctx, tx, project, actor, "release.cancel", id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Server) retryRelease(w http.ResponseWriter, r *http.Request) {
	s.deriveRelease(w, r, "retry")
}

func (s *Server) rollbackRelease(w http.ResponseWriter, r *http.Request) {
	s.deriveRelease(w, r, "rollback")
}

func (s *Server) deriveRelease(w http.ResponseWriter, r *http.Request, operation string) {
	actor, ok := s.project(w, r, "operator")
	if !ok {
		return
	}
	key, err := releaseRequestKey(r)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	project, source := r.PathValue("project"), r.PathValue("release")
	id, created, err := s.deriveReleaseTransaction(r.Context(), project, source, actor.ID, operation, key)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	s.writeReleaseDetail(w, r, id, status)
}

func (s *Server) deriveReleaseTransaction(ctx context.Context, project, source, actor, operation, key string) (string, bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()
	if err := lockReleaseProject(ctx, tx, project); err != nil {
		return "", false, err
	}
	if err := authorizeChange(ctx, tx, project, actor, "operator"); err != nil {
		return "", false, err
	}
	fingerprint := releaseHash([]byte(operation + ":" + source))
	if existing, err := findReleaseRequest(ctx, tx, project, actor, key, fingerprint); err != nil || existing != "" {
		return existing, false, err
	}
	parent, err := readRelease(tx.QueryRowContext(ctx, `SELECT `+releaseColumns+` FROM relay_releases WHERE project_id=$1 AND id=$2`, project, source))
	if err != nil {
		return "", false, err
	}
	if parent.Status == "queued" || parent.Status == "running" {
		return "", false, releaseConflict("请等待原发布结束")
	}
	var payloadID = source
	targets, previous, err := deriveTargets(ctx, tx, parent, operation)
	if err != nil {
		return "", false, err
	}
	if operation == "rollback" {
		payloadID = previous
	}
	payload, err := storedReleasePayload(ctx, tx, project, payloadID)
	if err != nil {
		return "", false, err
	}
	name := "重试 " + parent.Name
	if operation == "rollback" {
		name = "回滚 " + parent.Name
	}
	for len(name) > 160 {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	input := releaseInput{Name: name, Application: parent.Application, Environment: parent.Environment}
	id, err := insertRelease(ctx, tx, project, actor, key, fingerprint, operation, source, input, payload, targets)
	if err != nil {
		return "", false, err
	}
	return id, true, tx.Commit()
}

func storedReleasePayload(ctx context.Context, tx *sql.Tx, project, id string) (releasePayload, error) {
	var p releasePayload
	err := tx.QueryRowContext(ctx, `SELECT artifact_id,artifact_name,artifact_version,artifact_filename,artifact_sha256,artifact_size,config_version_id,config_content,config_sha256,package_format
FROM relay_releases WHERE project_id=$1 AND id=$2`, project, id).Scan(&p.ArtifactID, &p.ArtifactName, &p.ArtifactVersion, &p.Filename, &p.SHA256, &p.Size, &p.ConfigVersionID, &p.Config, &p.ConfigSHA256, &p.PackageFormat)
	return p, err
}

func deriveTargets(ctx context.Context, tx *sql.Tx, source releaseRecord, operation string) ([]releaseTarget, string, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT t.node_id,n.name,t.id,t.status,COALESCE(t.previous_release_id,''),COALESCE(i.task_id,''),n.environment,
       EXISTS(SELECT 1 FROM relay_release_tasks q JOIN relay_releases qr ON qr.id=q.release_id
          WHERE q.node_id=t.node_id AND q.queue_seq>t.queue_seq AND qr.application=$2 AND qr.environment=$3)
FROM relay_release_tasks t JOIN nodes n ON n.id=t.node_id AND n.project_id=$4
LEFT JOIN relay_release_installations i ON i.node_id=t.node_id AND i.application=$2 AND i.environment=$3
WHERE t.release_id=$1 ORDER BY t.queue_seq`, source.ID, source.Application, source.Environment, source.ProjectID)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	targets := []releaseTarget{}
	previous := ""
	for rows.Next() {
		var target releaseTarget
		var task, status, prior, installedTask, environment string
		var newer bool
		if err := rows.Scan(&target.ID, &target.Name, &task, &status, &prior, &installedTask, &environment, &newer); err != nil {
			return nil, "", err
		}
		if operation == "retry" && status != "failed" && status != "cancelled" || operation == "rollback" && status != "succeeded" {
			continue
		}
		if environment != source.Environment {
			return nil, "", releaseConflict("节点环境已改变")
		}
		if newer {
			return nil, "", releaseConflict("节点已有更新的同应用发布")
		}
		if operation == "rollback" {
			if prior == "" || installedTask != task {
				return nil, "", releaseConflict("节点当前安装已改变，或缺少可回滚版本")
			}
			if previous != "" && previous != prior {
				return nil, "", releaseConflict("节点的上一安装不同，请分别发起相应版本的发布")
			}
			previous, target.ExpectedTask = prior, task
		}
		targets = append(targets, target)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	if len(targets) == 0 {
		return nil, "", releaseConflict("当前发布没有可执行此操作的节点")
	}
	return targets, previous, nil
}

func refreshRelease(ctx context.Context, tx *sql.Tx, id string) error {
	var current string
	var cancel bool
	var total, queued, running, succeeded, failed, cancelled int
	if err := tx.QueryRowContext(ctx, `
SELECT r.status,r.cancel_requested,count(t.id),count(*) FILTER(WHERE t.status='queued'),count(*) FILTER(WHERE t.status='running'),
count(*) FILTER(WHERE t.status='succeeded'),count(*) FILTER(WHERE t.status='failed'),count(*) FILTER(WHERE t.status='cancelled')
FROM relay_releases r LEFT JOIN relay_release_tasks t ON t.release_id=r.id WHERE r.id=$1 GROUP BY r.id`, id).
		Scan(&current, &cancel, &total, &queued, &running, &succeeded, &failed, &cancelled); err != nil {
		return err
	}
	next := releaseAggregate(current, cancel, total, queued, running, succeeded, failed, cancelled)
	if _, err := tx.ExecContext(ctx, `UPDATE relay_releases SET status=$2,updated_at=clock_timestamp() WHERE id=$1`, id, next); err != nil {
		return err
	}
	if next != current {
		return addReleaseEvent(ctx, tx, id, "", "", "release.status", next, 0, "发布状态已更新")
	}
	return nil
}

func releaseAggregate(current string, cancel bool, total, queued, running, succeeded, failed, cancelled int) string {
	switch {
	case total == 0:
		return current
	case succeeded == total:
		return "succeeded"
	case running > 0 || queued > 0 && queued < total || queued > 0 && current == "running":
		return "running"
	case queued == total:
		if cancel {
			return "running"
		}
		return "queued"
	case failed > 0:
		return "failed"
	case cancelled > 0:
		return "cancelled"
	default:
		return current
	}
}

func releaseConflictIfMissing(err error, message string) error {
	if errors.Is(err, sql.ErrNoRows) {
		return releaseConflict(message)
	}
	return err
}

func conciseReleaseMessage(message string) string {
	message = strings.TrimSpace(message)
	if message == "" {
		return "节点已上报状态"
	}
	return message
}
