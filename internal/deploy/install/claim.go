package install

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
	"hiops/internal/store"
)

type modelInstallReceipt struct {
	Job    string
	Order  contract.IACInstallOrder
	Target contract.IACInstallTarget
}

func (r modelInstallReceipt) fingerprint() string {
	o, h := r.Order, r.Target
	return contract.ResourceNetworkID("model-install-v1-receipt", r.Job, o.Project, o.App, o.Actor, o.Action, o.ModelJob, o.ModelTask, o.MasterIP, o.MasterBinding,
		contract.WorkerTimestamp(o.Deadline), h.ID, h.Name, h.Address, h.AssetID)
}

func readModelInstallProjection(ctx context.Context, tx *sql.Tx, app, targetID string) (modelInstallReceipt, contract.Document, error) {
	var r modelInstallReceipt
	var parentRaw, subRaw []byte
	err := tx.QueryRowContext(ctx, `SELECT p.payload,c.payload FROM `+store.LegacyTablePrefix+`deployment_doc c JOIN `+store.LegacyTablePrefix+`deployment_doc p
 ON p.family=$1 AND p.id=c.payload->>'parentJobId' AND p.payload->>'project'=c.payload->>'project'
 WHERE c.family=$2 AND c.id=$3 AND p.payload->>'appid'=$4 AND c.payload->>'appid'=$4 AND p.payload->>'executor'=$5
 AND c.payload->>'type'='installMinion' AND p.payload->>'type'='installMinion'`, contract.IACJobFamily, contract.IACSubJobFamily, targetID, app, contract.IACInstallMinionExecutor).Scan(&parentRaw, &subRaw)
	if err != nil {
		return r, nil, err
	}
	parent, err := contract.DecodeDocument(parentRaw)
	if err != nil {
		return r, nil, err
	}
	sub, err := contract.DecodeDocument(subRaw)
	if err != nil {
		return r, nil, err
	}
	deadline, err := time.Parse(time.RFC3339Nano, parent.String("deadline"))
	if err != nil {
		return r, nil, contract.ModelError("模型安装回执期限无效")
	}
	r.Job = parent.String("id")
	if r.Job != sub.String("parentJobId") || sub.String("id") != targetID || !strings.HasPrefix(r.Job, contract.ModelInstallJobPrefix) {
		return r, nil, contract.ModelError("模型安装回执归属无效")
	}
	r.Order = contract.IACInstallOrder{Project: parent.String("project"), App: app, Actor: parent.String("createdBy"), Agent: "go", Action: parent.String("modelAction"),
		ModelJob: parent.String("modelJob"), ModelTask: parent.String("modelTask"), MasterIP: parent.String("masterIp"), MasterBinding: parent.String("masterBinding"), Deadline: deadline}
	r.Target = contract.IACInstallTarget{ID: targetID, Name: sub.String("host"), Address: sub.String("hostIp"), AssetID: sub.String("assetId")}
	return r, sub, nil
}

// ModelInstallClaimAllowed runs in the selected environment transaction. A
// taken graph lock or a paused graph makes the lease retryable. Rewritten
// public task documents cannot mint or lengthen a private admission.
func ModelInstallClaimAllowed(ctx context.Context, tx *sql.Tx, app, actor, action, modelJob, modelTask, targetID string, providers ...*contract.Provider) (bool, bool, error) {
	if app == "" || actor == "" || action == "" || modelJob == "" || modelTask == "" || !strings.HasPrefix(targetID, contract.ModelInstallIDPrefix) {
		return false, false, nil
	}
	var locked bool
	err := tx.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock(hashtextextended(current_schema() || ':hiops-appmodel',0))").Scan(&locked)
	if err != nil || !locked {
		return false, !locked, err
	}
	receipt, sub, err := readModelInstallProjection(ctx, tx, app, targetID)
	if errors.Is(err, sql.ErrNoRows) || InstallBusinessFailure(err) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	order := receipt.Order
	if order.ModelJob != modelJob || order.ModelTask != modelTask || order.Actor != actor || order.Action != action || !time.Now().Before(order.Deadline) || sub.String("status") != "running" {
		return false, false, nil
	}
	var owned bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`appmodel_runtime_work
 WHERE job_id=$1 AND app_id=$2 AND actor=$3 AND action=$4 AND pending_task=$5 AND pending_item=0 AND pending_attempt=$6 AND pending_request IS NOT NULL)`, modelJob, app, actor, action, modelTask, receipt.fingerprint()).Scan(&owned)
	if err != nil || !owned {
		return false, false, err
	}
	return runconfig.ModelStepGraphClaimAllowed(ctx, tx, order.Project, app, actor, modelJob, modelTask, "installMinion", providers...)
}
