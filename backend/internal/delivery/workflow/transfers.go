package workflow

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/lib/pq"

	"hiops/internal/execution"
	"hiops/internal/store"
)

// ArtifactInput 描述一次制品下发。目标列表只用于步骤展开，不在每台主机派发时重复解码。
type ArtifactInput struct {
	Action      string `json:"action,omitempty"`
	VersionID   string `json:"versionId"`
	ArtifactID  string `json:"artifactId"`
	Filename    string `json:"filename"`
	Product     string `json:"product"`
	Version     string `json:"version"`
	ServiceName string `json:"serviceName"`
	StageRoot   string `json:"stageRoot"`
	Timeout     int    `json:"timeout"`
}

// PendingPrerequisite identifies one decision. Resolve other files on the same
// host only after refreshing the plan item and confirming the next file.
type PendingPrerequisite struct {
	Kind         string `json:"kind" enum:"script,sendArtifact" label:"前置步骤类型"`
	Name         string `json:"name" label:"前置步骤名称"`
	TargetID     string `json:"targetId" label:"前置步骤目标编号"`
	AttemptCount int    `json:"attemptCount" label:"前置步骤尝试次数"`
	ArtifactID   string `json:"artifactId" label:"制品编号"`
	Filename     string `json:"filename" label:"文件名"`
	Count        int    `json:"count" label:"待核对步骤数"`
}

const prerequisiteTargetsFrom = `
 FROM exec_steps s
 JOIN exec_runs r ON r.id=s.run_id
 JOIN exec_steps stage ON stage.run_id=s.run_id AND ` + hostPrerequisiteSQL + `
   AND s.depends_on ? stage.step_key
 JOIN exec_targets t ON t.step_id=stage.id AND t.run_id=stage.run_id
 WHERE s.id=ANY($1::text[]) AND s.executor_type='script' AND r.environment_id=$2
   AND r.kind='delivery_plan' AND r.source_ref=$3 AND t.target_kind='host'`

// The plan item stays bound to its script throughout staging. A transfer
// decision targets one direct prerequisite, never that unsent script. Use
// the same order for the detail, the preflight and the locked command.
const pendingPrerequisiteTargets = `
 SELECT DISTINCT ON (s.id,t.target_kind,t.target_key,t.service_name)
   s.id AS script_id,s.run_id,t.target_kind,t.target_key,t.service_name,stage.id AS stage_id,
   t.id,t.attempt_count,stage.executor_type,stage.name,coalesce(stage.input_json->>'artifactId','') AS artifact_id,
   coalesce(stage.input_json->>'filename','') AS filename,t.status,
   coalesce(nullif(t.error_message,''),stage.error_message,'') AS message,
   count(*) OVER (PARTITION BY s.id,t.target_kind,t.target_key,t.service_name) AS total
` + prerequisiteTargetsFrom + `
   AND t.status IN ('unconfirmed','manual_intervention')
 ORDER BY s.id,t.target_kind,t.target_key,t.service_name,stage.position,stage.id,t.id`

// A sibling file may already have failed. Locking the plan item alone
// cannot distinguish that failure from a fully settled transfer group.
func requireResolvedPrerequisites(ctx context.Context, q queryRunner, envID, projectID, scriptID, host, service string) error {
	var unresolved bool
	if err := q.QueryRowContext(ctx, `WITH pending AS (`+pendingPrerequisiteTargets+`)
 SELECT EXISTS(SELECT 1 FROM pending WHERE target_key=$4 AND service_name=$5)`, pq.StringArray{scriptID}, envID, projectID, host, service).Scan(&unresolved); err != nil {
		return err
	}
	if unresolved {
		return &GateError{Status: http.StatusConflict, Message: "还有部署前置步骤待核对，不能跳过或豁免"}
	}
	return nil
}

func populatePendingPrerequisites(ctx context.Context, q queryRunner, envID, projectID string, items []PlanItem) error {
	steps, targets := indexPlanItems(items, func(it *PlanItem) bool {
		if it.TargetKind != execution.TargetHost || it.Waived {
			return false
		}
		// 一个前置步骤先失败或取消时，其余步骤仍可能在等待核对。
		switch it.ExecutionStatus {
		case execution.StatusUnconfirmed, execution.StatusManualIntervention, execution.StatusFailed, execution.StatusCancelled:
			return true
		}
		return false
	})
	if len(steps) == 0 {
		return nil
	}
	return store.EachRow(ctx, q, func(row *sql.Rows) error {
		var key planBinding
		var status, message string
		var pending PendingPrerequisite
		if err := row.Scan(&key.run, &key.step, &key.kind, &key.key, &key.service, &pending.TargetID, &pending.AttemptCount, &pending.Kind, &pending.Name, &pending.ArtifactID, &pending.Filename, &pending.Count, &status, &message); err != nil {
			return err
		}
		if it := targets[key]; it != nil {
			it.PendingPrerequisite = &pending
			it.ExecutionStatus, it.LastError = status, message
		}
		return nil
	}, `WITH pending AS (`+pendingPrerequisiteTargets+`)
 SELECT run_id,script_id,target_kind,target_key,service_name,id,attempt_count,executor_type,name,artifact_id,filename,total,status,message FROM pending`, steps, envID, projectID)
}
