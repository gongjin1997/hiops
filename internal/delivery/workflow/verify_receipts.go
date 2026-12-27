package workflow

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"hiops/internal/delivery/version"
	"hiops/internal/execution"
)

type verifyStepInputMeta struct {
	ServiceName string            `json:"serviceName"`
	Check       version.CheckSpec `json:"check"`
	CheckIndex  int               `json:"checkIndex"`
	TotalChecks int               `json:"totalChecks"`
}

func verifyStepMeta(step *execution.Step) (verifyStepInputMeta, bool) {
	var meta verifyStepInputMeta
	if len(step.Input) > 0 && json.Unmarshal(step.Input, &meta) != nil {
		return meta, false
	}
	if meta.TotalChecks == 0 {
		meta.TotalChecks = 1
	}
	return meta, meta.CheckIndex >= 0 && meta.CheckIndex < meta.TotalChecks
}

func (meta verifyStepInputMeta) outcome(target *execution.Target) CheckOutcome {
	var out CheckOutcome
	if len(target.Output) > 0 {
		_ = json.Unmarshal(target.Output, &out)
	}
	if strings.TrimSpace(out.Name) == "" {
		out.Name = meta.Check.Name
	}
	if strings.TrimSpace(out.Kind) == "" {
		out.Kind = meta.Check.Kind
	}
	if strings.TrimSpace(out.Execution) == "" {
		out.Execution = meta.Check.Execution
	}
	if strings.TrimSpace(out.Target) == "" {
		out.Target = meta.Check.Target
	}
	out.Passed = execution.IsSuccessLikeStatus(target.Status)
	if strings.TrimSpace(out.Message) == "" {
		if strings.TrimSpace(target.ErrorMessage) != "" {
			out.Message = target.ErrorMessage
		} else if out.Passed {
			out.Message = "服务检查通过"
		} else {
			out.Message = "服务检查失败"
		}
	}
	if out.LatencyMS == 0 && target.StartedAt != nil && target.FinishedAt != nil {
		out.LatencyMS = target.FinishedAt.Sub(*target.StartedAt).Milliseconds()
	}

	return out
}

type recordedCheck struct {
	CheckOutcome
	CheckIndex *int `json:"checkIndex,omitempty"`
	Attempt    int  `json:"attempt,omitempty"`
}

type verificationDetails struct {
	Checks    []recordedCheck `json:"checks"`
	CheckedAt time.Time       `json:"checkedAt"`
}

// Check labels need not be unique. Use the frozen index within this
// target's check list. Only old receipts without an index need a label
// lookup, and even then two endpoints must not overwrite each other.
func (d *verificationDetails) record(meta verifyStepInputMeta, out CheckOutcome, attempt int) bool {
	idx := -1
	for i, c := range d.Checks {
		if c.CheckIndex != nil {
			if *c.CheckIndex == meta.CheckIndex {
				idx = i
				break
			}
		} else if c.Name == out.Name && c.Kind == out.Kind && (c.Target == out.Target || meta.TotalChecks == 1) {
			idx = i
		}
	}
	position := meta.CheckIndex
	record := recordedCheck{CheckOutcome: out, CheckIndex: &position, Attempt: attempt}
	if idx >= 0 {
		old := d.Checks[idx]
		if old.Attempt > attempt || old.CheckIndex != nil && old.Attempt == attempt && old.CheckOutcome == out {
			return false
		}
		d.Checks[idx] = record
	} else {
		d.Checks = append(d.Checks, record)
	}
	// Keep partial results in manifest order even when checks finish in
	// the reverse order. Unmatched older records keep their relative order.
	slices.SortStableFunc(d.Checks, func(a, b recordedCheck) int {
		switch {
		case a.CheckIndex != nil && b.CheckIndex != nil:
			return *a.CheckIndex - *b.CheckIndex
		case a.CheckIndex != nil:
			return -1
		case b.CheckIndex != nil:
			return 1
		default:
			return 0
		}
	})
	d.CheckedAt = time.Now().UTC()
	return true
}

func (d verificationDetails) status(expected int) string {
	for _, c := range d.Checks {
		if !c.Passed {
			return "failed"
		}
	}
	if len(d.Checks) == expected {
		return "passed"
	}
	return "running"
}

func (s *Service) applyVerifyTargetResultTx(ctx context.Context, tx *sql.Tx, run execution.Run, step execution.Step, target execution.Target) error {
	projectID := strings.TrimSpace(run.SourceRef)
	if projectID == "" || !ownsTarget(&run, &step, &target) || !execution.IsTerminalStatus(target.Status) {
		return nil
	}
	proj, err := s.lockProjectRowTx(ctx, tx, run.EnvID, projectID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if proj.VerifyRunID != run.ID || (proj.Status != StatusVerifying && proj.Status != StatusVerifyFailed && proj.Status != StatusStopped) {
		return nil
	}
	meta, ok := verifyStepMeta(&step)
	if !ok {
		return nil
	}
	svcName := strings.TrimSpace(meta.ServiceName)
	if svcName == "" {
		svcName = strings.TrimSpace(target.ServiceName)
	}
	if svcName == "" {
		return nil
	}

	var itemID string
	var existingRaw []byte
	if err := tx.QueryRowContext(ctx, `SELECT id, coalesce(check_details,'{}'::jsonb)
FROM delivery_v2_plan_items
WHERE project_id=$1 AND service_name=$2 AND target_key=$3 AND env_id=$4 FOR UPDATE`, projectID, svcName, target.TargetKey, run.EnvID).Scan(&itemID, &existingRaw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}

	var stored verificationDetails
	if err := json.Unmarshal(existingRaw, &stored); err != nil {
		return planWriteError()
	}
	out := meta.outcome(&target)
	if !stored.record(meta, out, target.AttemptCount) {
		return nil
	}
	checkStatus := stored.status(meta.TotalChecks)
	rawDetails, err := json.Marshal(stored)
	if err != nil {
		return planWriteError()
	}
	if err := writePlanRows(ctx, tx, 1, `UPDATE delivery_v2_plan_items SET check_status=$2, check_details=$3 WHERE id=$1`, itemID, checkStatus, rawDetails); err != nil {
		return err
	}
	if checkStatus == "passed" || checkStatus == "failed" {
		if _, err := tx.ExecContext(ctx, `UPDATE delivery_live_inventory
 SET last_check_status=$3, last_check_at=now(), updated_at=now()
 WHERE env_id=$1 AND service_name=$2 AND target_key=$4`, run.EnvID, svcName, checkStatus, target.TargetKey); err != nil {
			return err
		}
	}
	return s.appendEventTx(ctx, tx, projectID, run.EnvID, "item.updated", "verify", checkStatus,
		fmt.Sprintf("%s [%s] 检查 %s：%s", svcName, target.TargetKey, out.Name, out.Message), "",
		map[string]any{
			"planItemId":  itemID,
			"serviceName": svcName,
			"targetKey":   target.TargetKey,
			"checkStatus": checkStatus,
			"checkName":   out.Name,
			"message":     out.Message,
		})
}
