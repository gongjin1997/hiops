package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"time"
)

const csbWriteGrace = 30 * time.Second

type csbOrderCall struct {
	order, task, actor, phase, attempt, receipt string
	payload                                     []byte
}

type csbWriteResult struct {
	status  string
	receipt string
}

func csbResourceKey(reader *CSBOrderReader, kind, id string) string {
	return resourceNetworkID("csb-service-order-v1", reader.site, reader.connection.ProviderApp, kind, id)
}

func (s service) csbOwner(app, order, task string) string {
	return resourceNetworkID("csb-order-owner-v1", s.parameterEnvironment, app, order, task)
}

func claimCSBNumber(ctx context.Context, tx *sql.Tx, reader *CSBOrderReader, owner, number string) (bool, error) {
	if !validHistoricalEC2ID(number) {
		return false, nil
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO liveops_elb_resource_owner(resource_key,owner_key) VALUES($1,$2)
ON CONFLICT(resource_key) DO UPDATE SET owner_key=EXCLUDED.owner_key
WHERE liveops_elb_resource_owner.owner_key=EXCLUDED.owner_key`, csbResourceKey(reader, "order", number), owner)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

// The original stack name has a millisecond suffix. Keep that wire format even
// when different environments on the same physical site submit in one tick.
func reserveCSBStackName(ctx context.Context, tx *sql.Tx, reader *CSBOrderReader, owner string, now time.Time) (string, error) {
	for ms := now.UnixMilli(); ; ms++ {
		name := "liveops开通服务" + strconv.FormatInt(ms, 10)
		result, err := tx.ExecContext(ctx, `INSERT INTO liveops_elb_resource_owner(resource_key,owner_key) VALUES($1,$2)
ON CONFLICT(resource_key) DO NOTHING`, csbResourceKey(reader, "stack-name", name), owner)
		if err != nil {
			return "", err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return "", err
		}
		if n == 1 {
			return name, nil
		}
	}
}

func (s service) modifyNativeCSB(r *http.Request, tx *sql.Tx, next string, order document) (reply, error) {
	actor := r.Header.Get("userid")
	allowed, err := s.canDeployStack(r.Context(), tx, actor, CSBOrderPath, true)
	if err != nil {
		return reply{}, err
	}
	if !allowed {
		return reply{}, modelError("当前账号没有本环境资源开通权限")
	}
	status := order.string("status")
	if status == next {
		return reply{Code: "200"}, nil
	}
	if next == "stop" && status == "running" {
		order["status"], order["stopScope"], order["pausedPhase"] = "stop", "scheduler", order["providerPhase"]
	} else if next == "running" && status == "stop" && order.string("stopScope") == "scheduler" {
		delete(order, "stopScope")
		delete(order, "pausedPhase")
		order["status"] = "running"
		switch order.string("providerPhase") {
		case csbSaveUnknown, csbReceiptConflict, "csb-rejected", "csb-timeout":
			return reply{}, modelError("本次订单已结束或回执待核对，不能重新派发")
		}
	} else {
		return reply{}, modelError("本次订单已结束或回执待核对，不能重新派发")
	}
	if order.string("executor") == csbAppExecutor && order.string("providerPhase") == csbDeployRunning {
		if err := s.changeCSBJobSchedule(r.Context(), tx, order, next); err != nil {
			return reply{}, err
		}
	}
	delete(order, "workerCheckedAt")
	order["lastUpdateBy"], order["lastUpdateTime"] = actor, time.Now().Format(timeFormat)
	err = saveDocument(r.Context(), tx, resourceOrderFamily, order.string("id"), order)
	return reply{Code: "200"}, err
}

func (s service) nativeCSBPair(ctx context.Context, tx *sql.Tx, reader *CSBOrderReader, app, id, actor string) (document, document, error) {
	if reader == nil {
		return nil, nil, nil
	}
	return s.boundCSBPair(ctx, tx, reader.writeScope, app, id, actor)
}

func (s service) boundCSBPair(ctx context.Context, tx *sql.Tx, binding, app, id, actor string) (document, document, error) {
	order, err := findDocument(ctx, tx, resourceOrderFamily, id, "id", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if binding == "" || order.string("csbScope") != binding ||
		!isNativeCSB(order.string("executor")) || order.string("createBy") != actor || order.string("csbActor") != actor ||
		id != resourceNetworkID("csb-order-v1", s.parameterEnvironment, app, order.string("orderId")) {
		return nil, nil, nil
	}
	taskID := resourceNetworkID("csb-create-ec2-v1", id)
	if order.string("csbTaskId") != taskID {
		return nil, nil, nil
	}
	step, err := findDocument(ctx, tx, resourceTaskFamily, taskID, "taskId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if step.string("opsId") != id || step.string("taskType") != "createEC2" || step.string("createBy") != actor {
		return nil, nil, nil
	}
	return order, step, nil
}

func nativeCSBState(order, step document, phase, observation, state string, now time.Time) {
	stamp := now.Format(timeFormat)
	order["providerPhase"], order["providerStatus"], order["lastUpdateTime"] = phase, observation, stamp
	step["providerPhase"], step["providerStatus"], step["lastUpdateTime"] = phase, observation, stamp
	if state != "" {
		step["status"] = state
		if state == "success" || state == "fail" || state == "timeout" {
			step["endDate"] = stamp
		}
	}
	if order.string("status") == "stop" {
		order["pausedPhase"] = phase
	} else if state == "fail" || state == "timeout" {
		order["status"], order["endTime"] = state, stamp
	}
}

func csbOwnsNumber(ctx context.Context, tx *sql.Tx, reader *CSBOrderReader, owner, id string) (bool, error) {
	if !validHistoricalEC2ID(id) {
		return false, nil
	}
	var ok bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_elb_resource_owner WHERE resource_key=$1 AND owner_key=$2)`,
		csbResourceKey(reader, "order", id), owner).Scan(&ok)
	return ok, err
}

// Commit the send decision before doing network I/O. An interrupted save
// has no trusted supplier number. An interrupted execute can be observed by
// the already owned number, without issuing another execute.
func (s service) prepareNativeCSB(ctx context.Context, reader *CSBOrderReader, app string, item environmentWork) (*csbOrderCall, error) {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	order, step, err := s.nativeCSBPair(ctx, tx, reader, app, item.id, item.actor)
	if err != nil || order == nil || order.string("workerCheckedAt") != item.claimAt {
		return nil, err
	}
	status, phase := order.string("status"), order.string("providerPhase")
	if status != "running" && status != "stop" {
		return nil, nil
	}
	now := time.Now()
	call := &csbOrderCall{order: item.id, task: step.string("taskId"), actor: item.actor, phase: phase,
		receipt: order.string("providerJobId"), attempt: order.string("csbAttempt")}
	persist := func() (*csbOrderCall, error) {
		if err := saveCSBOrder(ctx, tx, order, step); err != nil {
			return nil, err
		}
		return nil, tx.Commit()
	}
	if phase == csbSaveSending || phase == csbExecuteSending {
		start, err := time.Parse(time.RFC3339Nano, order.string("csbAttemptAt"))
		if err != nil || now.Sub(start) < csbWriteGrace {
			return nil, nil
		}
		if phase == csbSaveSending {
			step["csbSaveStatus"] = "unconfirmed"
			body := objectField(step, "execBody")
			delete(body, "sealedCredential")
			step["execBody"] = body
			nativeCSBState(order, step, csbSaveUnknown, "unconfirmed", "fail", now)
		} else {
			step["csbExecuteStatus"] = "unconfirmed"
			nativeCSBState(order, step, csbExecuteUnknown, "unconfirmed", "running", now)
		}
		return persist()
	}
	allowed, err := s.canDeployStack(ctx, tx, item.actor, CSBOrderPath, true)
	if err != nil || !allowed {
		return nil, err
	}
	if phase != csbSaveQueued {
		if step.string("csbOrderReceipt") != call.receipt {
			return nil, nil
		}
		ok, err := csbOwnsNumber(ctx, tx, reader, s.csbOwner(app, item.id, call.task), call.receipt)
		if err != nil || !ok {
			return nil, err
		}
	}
	if phase == csbDonePhase || phase == csbAwaitNodes {
		if status == "stop" {
			return nil, nil
		}
		if csbNodeExpired(order, step, now) {
			stamp := now.Format(timeFormat)
			order["status"], order["providerPhase"], order["providerStatus"], order["endTime"] = "timeout", "csb-node-timeout", "timeout", stamp
			if id := order.string("csbNodeTaskId"); id != "" {
				node, err := findDocument(ctx, tx, resourceTaskFamily, id, "taskId", app, false)
				if err != nil {
					return nil, err
				}
				node["status"], node["endDate"] = "timeout", stamp
				if err := saveDocument(ctx, tx, resourceTaskFamily, id, node); err != nil {
					return nil, err
				}
			}
			return persist()
		}
		return call, tx.Commit()
	}
	if csbReviewExpired(order, step, now) {
		nativeCSBState(order, step, "csb-timeout", "timeout", "timeout", now)
		return persist()
	}
	if phase == csbPollPhase || phase == csbExecuteUnknown {
		return call, tx.Commit()
	}
	if status == "stop" {
		return nil, nil
	}
	switch phase {
	case csbSaveQueued:
		call.payload, err = s.csbSaveBody(app, order, step)
		if err != nil {
			return nil, err
		}
		call.phase = csbSaveSending
		step["csbSaveStatus"] = "sending"
	case csbExecuteQueued:
		call.phase, call.payload = csbExecuteSending, []byte("{}")
		step["csbExecuteStatus"] = "sending"
	default:
		return nil, nil
	}
	call.attempt = uuid()
	order["csbAttempt"], order["csbAttemptAt"] = call.attempt, workerTimestamp(now)
	nativeCSBState(order, step, call.phase, "dispatching", "running", now)
	if err := saveCSBOrder(ctx, tx, order, step); err != nil {
		return nil, err
	}
	return call, tx.Commit()
}

func (reader *CSBOrderReader) write(ctx context.Context, call csbOrderCall) csbWriteResult {
	op := reader.connection.ExecuteKey
	if call.phase == csbSaveSending {
		op = reader.connection.SaveKey
	}
	data := reader.request(ctx, http.MethodPost, op, call.receipt, call.payload)
	accepted, ok := data["success"].(bool)
	if !ok || call.phase == csbExecuteSending && !csbEchoesOrder(data, call.receipt) {
		return csbWriteResult{status: "unconfirmed"}
	}
	if !accepted {
		return csbWriteResult{status: "rejected"}
	}
	if call.phase == csbExecuteSending {
		// A scalar acknowledgement carrying a different order number is
		// inconclusive. Only the already saved number can be observed.
		if echo, ok := data["result"].(string); ok && echo != "" && echo != call.receipt {
			return csbWriteResult{status: "unconfirmed"}
		}
		return csbWriteResult{status: "accepted"}
	}
	receipt, ok := data["result"].(string)
	if !ok || !validHistoricalEC2ID(receipt) || !csbEchoesOrder(data, receipt) {
		return csbWriteResult{status: "unconfirmed"}
	}
	return csbWriteResult{status: "accepted", receipt: receipt}
}

// The original HTTP operation need not echo the supplier number. When an
// explicit identity is present it must describe the order requested.
func csbEchoesOrder(data document, number string) bool {
	for _, object := range []document{data, csbObject(data["result"])} {
		for _, key := range []string{"id", "orderId", "order_id", "stackId"} {
			if id, exists := object[key]; exists && id != number {
				return false
			}
		}
	}
	return true
}

func (s service) reconcileNativeCSB(ctx context.Context, app string, item environmentWork) error {
	reader := s.provider.csbReader()
	call, err := s.prepareNativeCSB(ctx, reader, app, item)
	if err != nil || call == nil {
		return err
	}
	if call.phase == csbAwaitNodes {
		return s.reconcileCSBNodes(ctx, reader, app, item, *call)
	}
	if call.phase == csbPollPhase || call.phase == csbExecuteUnknown || call.phase == csbDonePhase {
		detail := reader.detail(ctx, call.receipt)
		return s.finishNativeCSBDetail(ctx, reader, app, item, *call, detail)
	}
	result := reader.write(ctx, *call)
	// The provider may already have accepted while the process was stopping.
	// Record the result independently of the original request's cancellation.
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return s.finishNativeCSBWrite(finish, reader, app, *call, result)
}

func (s service) finishNativeCSBWrite(ctx context.Context, reader *CSBOrderReader, app string, call csbOrderCall, result csbWriteResult) error {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	order, step, err := s.nativeCSBPair(ctx, tx, reader, app, call.order, call.actor)
	if err != nil || order == nil || order.string("csbAttempt") != call.attempt {
		return err
	}
	current := order.string("providerPhase")
	if current != call.phase {
		// A worker suspended longer than the write grace can still return the
		// original response. Never replace later detail or node observations.
		if result.status == "unconfirmed" {
			return nil
		}
		switch {
		case current == csbSaveUnknown && call.phase == csbSaveSending && step.string("csbSaveStatus") == "unconfirmed":
			if order.string("status") == "fail" {
				order["status"] = "running"
				delete(order, "endTime")
			}
			delete(step, "endDate")
		case current == csbExecuteUnknown && call.phase == csbExecuteSending && step.string("csbExecuteStatus") == "unconfirmed":
		case call.phase == csbExecuteSending && step.string("csbExecuteStatus") == "unconfirmed":
			step["csbExecuteStatus"] = result.status
			if err := saveDocument(ctx, tx, resourceTaskFamily, call.task, step); err != nil {
				return err
			}
			return tx.Commit()
		default:
			return nil
		}
	}
	now := time.Now()
	phase, status, state := csbPollPhase, result.status, "running"
	if call.phase == csbSaveSending {
		if status == "accepted" {
			other, err := csbReceiptClaimed(ctx, tx, app, reader.connection.SourceApp, call.task, result.receipt)
			if err != nil {
				return err
			}
			owned := false
			if !other {
				owned, err = claimCSBNumber(ctx, tx, reader, s.csbOwner(app, call.order, call.task), result.receipt)
				if err != nil {
					return err
				}
			}
			if owned {
				order["providerJobId"], step["csbOrderReceipt"] = result.receipt, result.receipt
				step["execResult"] = document{"data": document{"success": true, "result": result.receipt}}
				phase = csbExecuteQueued
			} else {
				phase, status, state = csbReceiptConflict, "unconfirmed", "fail"
			}
		} else {
			phase, state = csbSaveUnknown, "fail"
		}
		step["csbSaveStatus"] = status
		// No automatic or manual replay of this write uses the root password.
		body := objectField(step, "execBody")
		delete(body, "sealedCredential")
		step["execBody"] = body
	} else {
		step["csbExecuteStatus"] = status
		if status == "unconfirmed" {
			phase = csbExecuteUnknown
		}
	}
	if status == "rejected" {
		phase, state = "csb-rejected", "fail"
	}
	nativeCSBState(order, step, phase, status, state, now)
	delete(order, "workerCheckedAt")
	if err := saveCSBOrder(ctx, tx, order, step); err != nil {
		return err
	}
	return tx.Commit()
}

func (s service) finishNativeCSBDetail(ctx context.Context, reader *CSBOrderReader, app string, item environmentWork, call csbOrderCall, result csbOrderResult) error {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	order, step, err := s.nativeCSBPair(ctx, tx, reader, app, call.order, call.actor)
	if err != nil || order == nil || order.string("workerCheckedAt") != item.claimAt ||
		order.string("providerPhase") != call.phase || order.string("providerJobId") != call.receipt ||
		step.string("csbOrderReceipt") != call.receipt {
		return err
	}
	allowed, err := s.canDeployStack(ctx, tx, item.actor, CSBOrderPath, true)
	if err != nil || !allowed {
		return err
	}
	phase, state := call.phase, "running"
	now := time.Now()
	if call.phase == csbDonePhase && result.status != "complete" {
		// Compute already completed. A delayed or incomplete detail read
		// cannot revoke that result or publish unverified host information.
		order["csbHostCheckAt"] = workerTimestamp(now.Add(time.Minute))
		if err := saveDocument(ctx, tx, resourceOrderFamily, call.order, order); err != nil {
			return err
		}
		return tx.Commit()
	}
	switch result.status {
	case "complete":
		step["csbOutputCount"] = result.outputs
		phase, state = csbDonePhase, "success"
		if order.string("csbNodeStartedAt") == "" {
			order["csbNodeStartedAt"] = workerTimestamp(now)
		}
		attached, err := attachCSBNodes(ctx, tx, app, order, step, result.hosts, now)
		if err != nil {
			return err
		}
		if attached {
			phase = csbAwaitNodes
			delete(order, "csbHostCheckAt")
			delete(order, "workerCheckedAt")
		} else {
			order["csbHostCheckAt"] = workerTimestamp(now.Add(time.Minute))
		}
	case "doing":
		phase = csbPollPhase
	case "rejected":
		phase, state = "csb-rejected", "fail"
	}
	nativeCSBState(order, step, phase, result.status, state, now)
	if err := saveCSBOrder(ctx, tx, order, step); err != nil {
		return err
	}
	return tx.Commit()
}
