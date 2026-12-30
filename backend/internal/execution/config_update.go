package execution

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"hiops/internal/execution/hoststep"
)

// ConfigChanges describes committed work. Only keys of environment parameters
// explicitly published by the template are returned, never their values.
type ConfigChanges struct {
	Count          int      `json:"count" label:"已处理配置项" required:"true"`
	Changed        int      `json:"changed" label:"实际变更数" required:"true"`
	ParameterNames []string `json:"parameterNames,omitempty" label:"登记或核对的环境参数名"`
}

func (c ConfigChanges) valid() bool {
	return c.Count > 0 && c.Changed >= 0 && c.Changed <= c.Count && len(c.ParameterNames) <= c.Count
}

// ConfigUpdateTx is strictly local PostgreSQL work. It runs under the kernel's
// execution lock. Errors must be safe for users to read.
type ConfigUpdateTx func(context.Context, *sql.Tx, DispatchRequest) (ConfigChanges, error)

type configUpdateExecutor struct{ delegatedStepExecutor }

func (e configUpdateExecutor) Validate(_ context.Context, input json.RawMessage) error {
	var plan struct {
		Sealed []byte `json:"sealed"`
	}
	if e.adapter.UpdateConfig == nil || json.Unmarshal(input, &plan) != nil || len(plan.Sealed) == 0 {
		return errors.New("请先按部署模板校验配置更新")
	}
	return nil
}

func (e configUpdateExecutor) IdempotencyKey(req DispatchRequest) string {
	req.AttemptNo = 0
	return DefaultIdempotencyKey(req)
}

func (e configUpdateExecutor) Dispatch(context.Context, DispatchRequest) (DispatchResult, error) {
	return DispatchResult{}, errors.New("配置更新只能由运行事务提交")
}

type configReceipt struct {
	TargetID string `json:"targetId"`
	Key      string `json:"batchId"`
	ConfigChanges
}

func (r configReceipt) matches(targetID, key string) bool {
	return targetID != "" && key != "" && r.TargetID == targetID && r.Key == key && r.valid()
}

// ConfigChanges aggregates successful target receipts, even if a later step
// failed. A skipped or manually resolved step cannot imply a configuration write.
func (run *Run) ConfigChanges() *ConfigChanges {
	if run.Kind != KindTemplate {
		return nil
	}
	var out ConfigChanges
	for i := range run.Steps {
		st := &run.Steps[i]
		if st.RunID != run.ID || st.ExecutorType != "updateConfig" || st.Status != StatusSucceeded || len(st.Targets) != 1 {
			continue
		}
		t := &st.Targets[0]
		if t.StepID != st.ID || t.RunID != run.ID || t.TargetKind != TargetExternal || t.Status != StatusSucceeded {
			continue
		}
		key := configUpdateExecutor{}.IdempotencyKey(DispatchRequest{EnvID: run.EnvID, RunID: run.ID, StepKey: st.StepKey, TargetKind: t.TargetKind, TargetKey: t.TargetKey})
		var receipt configReceipt
		if json.Unmarshal(t.Receipt, &receipt) != nil || !receipt.matches(t.ID, key) {
			continue
		}
		out.Count += receipt.Count
		out.Changed += receipt.Changed
		out.ParameterNames = append(out.ParameterNames, receipt.ParameterNames...)
	}
	if out.Count == 0 {
		return nil
	}
	slices.Sort(out.ParameterNames)
	out.ParameterNames = slices.Compact(out.ParameterNames)
	return &out
}

// Write the batch, receipt and terminal target in the same first-phase
// transaction. No in-flight external operation can survive a database abort.
func (e configUpdateExecutor) apply(ctx context.Context, tx *sql.Tx, run Run, step Step, target Target, key string, attempt int, now time.Time) error {
	if run.Kind != KindTemplate || run.Actor == "" || len(step.Targets) != 1 || target.TargetKind != TargetExternal || key == "" {
		return errors.New("配置更新执行身份或目标无效")
	}
	req := DispatchRequest{EnvID: run.EnvID, RunID: run.ID, Actor: run.Actor, StepID: step.ID, StepKey: step.StepKey, StepInput: step.Input,
		TargetID: target.ID, TargetKind: target.TargetKind, TargetKey: target.TargetKey, IdempotencyKey: key, AttemptNo: attempt}
	var prior configReceipt
	if len(target.Receipt) > 0 && json.Unmarshal(target.Receipt, &prior) != nil {
		return errors.New("配置更新回执无效")
	}
	state, msg := StatusSucceeded, ""
	receipt := target.Receipt
	if prior.TargetID != "" {
		if !prior.matches(target.ID, key) {
			return errors.New("配置更新回执不匹配")
		}
		msg = fmt.Sprintf("已核对原批次，共 %d 项，未重复写入", prior.Count)
	} else {
		if _, err := tx.ExecContext(ctx, "SAVEPOINT config_update"); err != nil {
			return err
		}
		var result ConfigChanges
		var err error
		if e.adapter.UpdateConfig == nil {
			err = errors.New("配置更新执行器未启用")
		} else {
			result, err = e.adapter.UpdateConfig(ctx, tx, req)
		}
		if err != nil || !result.valid() {
			if _, rollbackErr := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT config_update"); rollbackErr != nil {
				return rollbackErr
			}
			state, msg = StatusFailed, "配置更新未提交"
			if err != nil {
				msg = err.Error()
			}
		} else {
			receipt, _ = json.Marshal(configReceipt{TargetID: target.ID, Key: key, ConfigChanges: result})
			msg = fmt.Sprintf("已处理 %d 项配置，变更 %d 项", result.Count, result.Changed)
		}
		if _, err := tx.ExecContext(ctx, "RELEASE SAVEPOINT config_update"); err != nil {
			return err
		}
	}
	if err := finishAttemptTx(ctx, tx, target.ID, attempt, state, msg, nil, now); err != nil {
		return err
	}
	// A rejected write requires an explicit retry after rechecking the target.
	res, err := tx.ExecContext(ctx, `UPDATE exec_targets SET status=$2,receipt_json=$3,
 error_message=$4,finished_at=$5,updated_at=$5,max_attempts=attempt_count,next_retry_at=NULL
 WHERE id=$1 AND run_id=$6 AND step_id=$7 AND status='running' AND attempt_count=$8`,
		target.ID, state, defaultJSON(receipt, "{}"), errMsgIfFailed(state, msg), now, run.ID, step.ID, attempt)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errors.New("配置更新回执保存失败")
	}
	return appendEventTx(ctx, tx, run.ID, run.EnvID, step.ID, target.ID, "target."+state, state, msg, nil)
}

// StepOpsCommand is set by the registered-command endpoint only.
const StepOpsCommand = "command-exec"

// StepOpsFile identifies text and repository files admitted by operations.
const StepOpsFile = "file-dispatch"

// Do not expose the sealed admission envelope through stack detail, live run
// queries or event snapshots. It is meaningful only inside the worker.
func (s Step) MarshalJSON() ([]byte, error) {
	type wire Step
	if hoststep.Fields(s.ExecutorType) != nil || s.ExecutorType == "updateConfig" || s.ExecutorType == APICallType ||
		(s.ExecutorType == "script" && s.StepKey == StepOpsCommand) ||
		(s.ExecutorType == "sendFile" && s.StepKey == StepOpsFile) {
		s.Input = nil
	}
	return json.Marshal(wire(s))
}
