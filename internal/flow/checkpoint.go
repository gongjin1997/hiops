package flow

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

// DecideCheckpointTx approves or rejects a waiting workflow checkpoint step inside tx,
// owning all writes to flow_steps and flow_events on behalf of the approval center.
func DecideCheckpointTx(ctx context.Context, tx *sql.Tx, project, runID, stepKey, actorID, action, reason string) (string, string, error) {
	if action != "approve" && action != "reject" {
		return "", "", &httpx.ReleaseError{Status: http.StatusUnprocessableEntity, Message: "编排检查点仅支持批准或驳回"}
	}
	if err := store.LockReleaseProject(ctx, tx, project); err != nil {
		return "", "", err
	}
	var runState, owner string
	err := tx.QueryRowContext(ctx, `SELECT state, owner_id FROM flow_runs WHERE project_id=$1 AND id=$2 FOR UPDATE`, project, runID).
		Scan(&runState, &owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", &httpx.ReleaseError{Status: http.StatusNotFound, Message: "编排运行不存在"}
	}
	if err != nil {
		return "", "", err
	}
	if runState != "running" {
		return "", "", &httpx.ReleaseError{Status: http.StatusConflict, Message: "编排当前状态不允许决定检查点"}
	}
	nextStepState := "succeeded"
	if action == "reject" {
		nextStepState = "failed"
	}
	var updatedKey string
	err = tx.QueryRowContext(ctx, `
UPDATE flow_steps SET state=$4, reason=$5
WHERE project_id=$1 AND run_id=$2 AND key=$3 AND state='waiting' AND kind='checkpoint'
RETURNING key`, project, runID, stepKey, nextStepState, reason).Scan(&updatedKey)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", &httpx.ReleaseError{Status: http.StatusConflict, Message: "该检查点未处于待审批状态"}
	}
	if err != nil {
		return "", "", err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO flow_events(project_id,run_id,step,action,actor,reason) VALUES($1,$2,$3,$4,$5,$6)`,
		project, runID, stepKey, action, actorID, reason); err != nil {
		return "", "", err
	}
	if err := audit.RecordEnv(ctx, tx, audit.Event{
		ProjectID:    project,
		ActorID:      actorID,
		Action:       "workflow." + action,
		ResourceType: audit.InferResourceType("workflow." + action),
		ResourceID:   runID + ":" + stepKey,
		Outcome:      "success",
		Detail:       map[string]any{"runId": runID, "step": stepKey, "action": action, "reason": reason},
	}); err != nil {
		return "", "", err
	}
	statusLabel := "approved"
	if action == "reject" {
		statusLabel = "rejected"
	}
	return owner, statusLabel, nil
}
