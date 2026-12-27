package workflow

import (
	"context"
	"net/http"

	"github.com/lib/pq"

	"hiops/internal/execution"
)

// PendingTransfer identifies one decision. Resolve other files on the same
// host only after refreshing the plan item and confirming the next file.
type PendingTransfer struct {
	TargetID     string `json:"targetId" label:"分发目标编号"`
	AttemptCount int    `json:"attemptCount" label:"分发尝试次数"`
	ArtifactID   string `json:"artifactId" label:"制品编号"`
	Filename     string `json:"filename" label:"文件名"`
	Count        int    `json:"count" label:"待核对制品数"`
}

// The plan item stays bound to its script throughout staging. A transfer
// decision targets one direct prerequisite, never that unsent script. Use
// the same order for the detail, the preflight and the locked command.
const pendingTransferTargets = `
 SELECT DISTINCT ON (s.id,t.target_kind,t.target_key)
   s.id AS script_id,s.run_id,t.target_kind,t.target_key,stage.id AS stage_id,
   t.id,t.attempt_count,coalesce(stage.input_json->>'artifactId','') AS artifact_id,
   coalesce(stage.input_json->>'filename','') AS filename,t.status,
   coalesce(nullif(t.error_message,''),stage.error_message,'') AS message,
   count(*) OVER (PARTITION BY s.id,t.target_kind,t.target_key) AS total
 FROM exec_steps s
 JOIN exec_runs r ON r.id=s.run_id
 JOIN exec_steps stage ON stage.run_id=s.run_id AND stage.executor_type='sendArtifact'
   AND s.depends_on ? stage.step_key
 JOIN exec_targets t ON t.step_id=stage.id AND t.run_id=stage.run_id
 WHERE s.id=ANY($1::text[]) AND s.executor_type='script' AND r.environment_id=$2
   AND r.kind='delivery_plan' AND r.source_ref=$3 AND t.target_kind='host'
   AND t.status IN ('unconfirmed','manual_intervention')
 ORDER BY s.id,t.target_kind,t.target_key,stage.position,stage.id,t.id`

// A sibling file may already have failed. Locking the plan item alone
// cannot distinguish that failure from a fully settled transfer group.
func requireResolvedTransfers(ctx context.Context, q queryRunner, envID, projectID, scriptID, host string) error {
	var unresolved bool
	if err := q.QueryRowContext(ctx, `WITH pending AS (`+pendingTransferTargets+`)
 SELECT EXISTS(SELECT 1 FROM pending WHERE target_key=$4)`, pq.StringArray{scriptID}, envID, projectID, host).Scan(&unresolved); err != nil {
		return err
	}
	if unresolved {
		return &GateError{Status: http.StatusConflict, Message: "还有制品分发待核对，不能跳过或豁免"}
	}
	return nil
}

func populatePendingTransfers(ctx context.Context, q queryRunner, envID, projectID string, items []PlanItem) error {
	var steps pq.StringArray
	seen := make(map[string]bool)
	byTarget := make(map[receiptKey]*PlanItem)
	for i := range items {
		it := &items[i]
		if it.TargetKind != "host" || it.ExecutionStepID == "" || it.ExecutionID == "" || it.Waived {
			continue
		}
		switch it.ExecutionStatus {
		case execution.StatusUnconfirmed, execution.StatusManualIntervention, execution.StatusFailed, execution.StatusCancelled:
			// Another prerequisite can have failed or cancelled the dependent
			// script while an earlier host operation still has no receipt.
		default:
			continue
		}
		if !seen[it.ExecutionStepID] {
			seen[it.ExecutionStepID] = true
			steps = append(steps, it.ExecutionStepID)
		}
		byTarget[receiptKey{it.ExecutionStepID, it.TargetKind, it.TargetKey}] = it
	}
	if len(steps) == 0 {
		return nil
	}
	rows, err := q.QueryContext(ctx, `WITH pending AS (`+pendingTransferTargets+`)
 SELECT script_id, run_id,target_kind,target_key,id,attempt_count,artifact_id,filename,total,status,message FROM pending`, steps, envID, projectID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key receiptKey
		var run, status, message string
		var pending PendingTransfer
		if err := rows.Scan(&key.owner, &run, &key.kind, &key.key, &pending.TargetID, &pending.AttemptCount, &pending.ArtifactID, &pending.Filename, &pending.Count, &status, &message); err != nil {
			return err
		}
		if it := byTarget[key]; it != nil && it.ExecutionID == run {
			it.PendingTransfer = &pending
			it.ExecutionStatus, it.LastError = status, message
		}
	}
	return rows.Err()
}
