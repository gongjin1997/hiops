package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"liveops/internal/legacyobject"
)

type basementRequest struct {
	Order   ModelBasementOrder
	Targets []ModelBasementTarget
	Hosts   []document
}

func (r basementRequest) fingerprint() (string, error) {
	raw, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	return resourceNetworkID("model-basement-claim-v1", string(raw)), nil
}

func (s service) readBasementRequest(ctx context.Context, tx *sql.Tx, work runtimeWork, task string) (basementRequest, error) {
	var req basementRequest
	if !work.pendingTask.Valid || work.pendingTask.String != task || !work.pendingItem.Valid || work.pendingItem.Int64 != 0 || !work.pendingAttempt.Valid {
		return req, modelError("基础组件没有对应的待确认步骤")
	}
	raw, err := legacyobject.OpenWorkInput(ctx, tx, s.credentialKey, work.requestBinding(task, 0, work.pendingAttempt.String), work.pendingRequest)
	if err != nil {
		return req, err
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if err = dec.Decode(&req); err != nil {
		return req, err
	}
	key, err := req.fingerprint()
	o := req.Order
	if err != nil || key != work.pendingAttempt.String || o.Project != s.parameterEnvironment || o.App != work.appID ||
		o.ModelJob != work.jobID || o.ModelTask != task || o.Actor != work.actor || o.Action != work.action || work.basementBinding != modelBasementBinding(o.Project, o.App) {
		return req, modelError("基础组件私有工单与原部署不符")
	}
	return req, nil
}

// ModelBasementClaim returns only a supervisor assignment allocated in a
// sealed model work transaction. The target ID locates the task without
// scanning queued jobs. The caller selects the environment before lookup.
func ModelBasementClaim(ctx context.Context, tx *sql.Tx, project, app, targetID, credentialKey string, provider *Provider) (ModelBasementOrder, ModelBasementTarget, bool, bool, error) {
	var order ModelBasementOrder
	var target ModelBasementTarget
	raw, ok := strings.CutPrefix(targetID, ModelBasementTargetPrefix)
	taskID, nonce, separated := strings.Cut(raw, "-")
	if !ok || !separated || len(taskID) != 32 || len(nonce) != 32 || project == "" || app == "" {
		return order, target, false, false, nil
	}
	if _, err := hex.DecodeString(taskID + nonce); err != nil {
		return order, target, false, false, nil
	}
	var locked bool
	err := tx.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock(hashtextextended(current_schema() || ':liveops-appmodel',0))").Scan(&locked)
	if err != nil || !locked {
		return order, target, false, !locked, err
	}
	task, err := findDocument(ctx, tx, taskFamily, taskID, "taskId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return order, target, false, false, nil
	}
	if err != nil {
		return order, target, false, false, err
	}
	if task.string("taskType") != "installBasement" {
		return order, target, false, false, nil
	}
	s := service{credentialKey: credentialKey, parameterEnvironment: project, parameterApp: app}
	work, found, err := s.readRuntimeWork(ctx, tx, task.string("jobId"), app)
	if err != nil {
		return order, target, false, false, err
	}
	step, admitted := work.basementSteps[taskID]
	if !found || !admitted || step.Disabled || step.Result != "" || work.pendingTask.String != taskID {
		return order, target, false, false, nil
	}
	req, err := s.readBasementRequest(ctx, tx, work, taskID)
	if err != nil {
		return order, target, false, false, err
	}
	order = req.Order
	for _, t := range req.Targets {
		if t.ID == targetID {
			target = t
			break
		}
	}
	if target.ID == "" || target.InitiallyHealthy || target.Existing || order.Role != step.Spec.Role || !time.Now().Before(order.Deadline) {
		return order, target, false, false, nil
	}
	allowed, busy, err := modelStepGraphClaimAllowed(ctx, tx, project, app, work.actor, work.jobID, taskID, "installBasement", provider)
	return order, target, allowed, busy, err
}
