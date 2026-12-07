package legacyappmodel

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type csbTerminalReport struct {
	app, order, actor, service, task, accountVersion, claimAt, attempt, key, root, leaf, outcome string
	payload                                                                                      []byte
	target                                                                                       *csbReportTarget
}

func csbReportOutcome(order document) string {
	switch order.string("status") {
	case "success":
		if order.string("providerPhase") == csbFinished {
			return "success"
		}
	case "fail":
		// A disconnected save may subsequently deliver its original number.
		// Do not report an irreversible failure while that can still change.
		if order.string("providerPhase") != csbSaveUnknown {
			return "fail"
		}
	case "timeout":
		return "timeout"
	case "stop":
		if order.string("providerPhase") == csbDeployStopped {
			return "stop"
		}
	}
	return ""
}

func (s service) csbReportPair(ctx context.Context, tx *sql.Tx, app, id string) (document, document, *csbReportTarget, error) {
	order, err := findDocument(ctx, tx, resourceOrderFamily, id, "id", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil, nil
	}
	if err != nil {
		return nil, nil, nil, err
	}
	svc := order.string("subscriptionService")
	task := resourceNetworkID("csb-report-task-v1", id)
	reader := s.provider.csbReader()
	if reader == nil || reader.reports[svc] == nil || !isNativeCSB(order.string("executor")) || order.string("csbReportTaskId") != task ||
		order.string("ingressActor") != order.string("csbActor") ||
		order.string("ingressScope") != csbSubscriptionScope || order.string("ingressService") != svc ||
		id != resourceNetworkID("csb-order-v1", s.parameterEnvironment, app, order.string("orderId")) {
		return nil, nil, nil, nil
	}
	step, err := findDocument(ctx, tx, resourceTaskFamily, task, "taskId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil, nil
	}
	if err != nil {
		return nil, nil, nil, err
	}
	target := reader.reports[svc]
	body := objectField(step, "execBody")
	if step.string("opsId") != id || step.string("taskType") != csbReportKind || step.string("createBy") != order.string("csbActor") ||
		order.string("createBy") != order.string("csbActor") || body.string("binding") != target.binding ||
		body.string("computeScope") == "" || body.string("computeScope") != order.string("csbScope") ||
		body.string("computeSite") != resourceNetworkID(reader.site, reader.connection.ProviderApp) {
		return nil, nil, nil, nil
	}
	return order, step, target, nil
}

func (s service) csbReportPermitted(ctx context.Context, tx *sql.Tx, app string, order document, stable bool) (bool, error) {
	actor := order.string("csbActor")
	identity := environmentWork{actor: actor, ingressActor: order.string("ingressActor"), ingressScope: order.string("ingressScope"),
		ingressService: order.string("ingressService"), family: resourceOrderFamily, executor: order.string("executor")}
	if !s.provider.allowsQueuedIngress(s.parameterEnvironment, app, identity) {
		return false, nil
	}
	return s.canDeployStack(ctx, tx, actor, CSBOrderPath, stable)
}

func reportOwned(ctx context.Context, tx *sql.Tx, key, owner string) (bool, error) {
	var owned bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_elb_resource_owner WHERE resource_key=$1 AND owner_key=$2)`, key, owner).Scan(&owned)
	return owned, err
}

// Resolve the local terminal state back to the accepted computation and,
// when relevant, the original initAgent task. A summary on the order alone
// is insufficient evidence for an externally visible terminal notification.
func (s service) csbReportFulfilled(ctx context.Context, tx *sql.Tx, app string, order document) (bool, error) {
	reader := s.provider.csbReader()
	id, actor := order.string("id"), order.string("csbActor")
	_, compute, err := s.boundCSBPair(ctx, tx, order.string("csbScope"), app, id, actor)
	if err != nil || compute == nil {
		return false, err
	}
	number := order.string("providerJobId")
	if number != "" {
		if compute.string("csbOrderReceipt") != number {
			return false, nil
		}
		owned, err := csbOwnsNumber(ctx, tx, reader, s.csbOwner(app, id, compute.string("taskId")), number)
		if err != nil || !owned {
			return false, err
		}
	}
	phase := order.string("providerPhase")
	switch phase {
	case "csb-rejected", csbReceiptConflict:
		return order.string("status") == "fail" && compute.string("status") == "fail", nil
	case "csb-timeout":
		return order.string("status") == "timeout" && compute.string("status") == "timeout", nil
	case csbFinished, csbDeployFailed, csbDeployTimeout, csbDeployStopped, "csb-node-failed", "csb-node-timeout":
	default:
		return false, nil
	}
	if number == "" || compute.string("status") != "success" {
		return false, nil
	}
	nodeID := order.string("csbNodeTaskId")
	if nodeID == "" {
		return phase == "csb-node-timeout" && order.string("status") == "timeout", nil
	}
	if nodeID != resourceNetworkID("csb-init-agent-v1", id, number) {
		return false, nil
	}
	node, err := findDocument(ctx, tx, resourceTaskFamily, nodeID, "taskId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if node.string("opsId") != id || node.string("taskType") != "initAgent" || node.string("createBy") != actor ||
		objectField(node, "execBody").string("receipt") != number {
		return false, nil
	}
	if order.string("executor") == csbAppExecutor && (phase == csbFinished || phase == csbDeployFailed || phase == csbDeployTimeout || phase == csbDeployStopped) {
		if _, ok := csbDeploymentHosts(order, node); !ok {
			return false, nil
		}
		step, err := csbDeploymentTask(ctx, tx, app, order)
		if err != nil || step == nil || step.string("status") != order.string("status") {
			return false, err
		}
		job, err := csbDeploymentJob(ctx, tx, app, order, step)
		return job != nil && csbCompletedJobStatus(job) == order.string("status"), err
	}
	if node.string("status") != order.string("status") {
		return false, nil
	}
	return phase != csbFinished || node.string("status") == "success" && node.string("requiredNodes") == order.string("macNum") && node.string("confirmedNodes") == order.string("macNum"), nil
}

// The first transaction freezes the result body. It can be repeated while
// obtaining a token without changing the result's timestamp or delivery key.
func (s service) prepareCSBReport(ctx context.Context, app string, item environmentWork) (*csbTerminalReport, document, error) {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	order, step, target, err := s.csbReportPair(ctx, tx, app, item.id)
	if err != nil || order == nil || order.string("workerCheckedAt") != item.claimAt || item.actor != order.string("csbActor") {
		return nil, nil, err
	}
	outcome := csbReportOutcome(order)
	if outcome == "" {
		return nil, nil, nil
	}
	state := order.string("subscriptionReportStatus")
	if state == "sending" {
		sent, err := time.Parse(time.RFC3339Nano, order.string("csbReportSentAt"))
		if err != nil || time.Since(sent) < csbWriteGrace {
			return nil, nil, nil
		}
		setCSBReportResult(order, step, "unconfirmed", 0)
		if err := saveCSBOrder(ctx, tx, order, step); err != nil {
			return nil, nil, err
		}
		return nil, nil, tx.Commit()
	}
	if state != "queued" {
		return nil, nil, nil
	}
	fulfilled, err := s.csbReportFulfilled(ctx, tx, app, order)
	if err != nil || !fulfilled {
		return nil, nil, err
	}
	allowed, err := s.csbReportPermitted(ctx, tx, app, order, true)
	if err != nil || !allowed {
		return nil, nil, err
	}
	body := objectField(step, "execBody")
	call := &csbTerminalReport{app: app, order: item.id, actor: item.actor, service: order.string("subscriptionService"), task: step.string("taskId"), target: target,
		claimAt: item.claimAt, outcome: outcome}
	clear, err := s.openCSBReport(app, call.order, call.service, "subscription", body.string("subscription"))
	if err != nil {
		return nil, nil, err
	}
	doc, err := decodeESImportObject(clear)
	if err != nil {
		return nil, nil, err
	}
	sub, err := parseCSBSubscription(doc)
	if err != nil {
		return nil, nil, err
	}
	sub.Target = target
	if key := csbReportNumber(sub); key != body.string("key") {
		return nil, nil, nil
	}
	owned, err := reportOwned(ctx, tx, body.string("key"), s.csbOwner(app, call.order, call.task))
	if err != nil || !owned {
		return nil, nil, err
	}
	call.root, call.leaf = sub.Root, sub.Leaf
	call.key = resourceNetworkID("csb-result-v1", s.parameterEnvironment, app, call.order, call.service, target.binding, call.root, call.leaf, outcome)
	if first := body.string("payload"); first != "" {
		if body.string("deliveryKey") != call.key || body.string("outcome") != outcome {
			return nil, nil, modelError("订单终态与已封存的回报不一致")
		}
		call.payload, err = s.openCSBReport(app, call.order, call.service, "terminal", first)
		if err != nil {
			return nil, nil, err
		}
	} else {
		now := time.Now().UTC()
		call.payload, err = buildCSBReportBody(sub, order, outcome == "success", now)
		if err != nil {
			return nil, nil, err
		}
		sealed, err := s.sealCSBReport(app, call.order, call.service, "terminal", call.payload)
		if err != nil {
			return nil, nil, err
		}
		body["payload"], body["outcome"], body["deliveryKey"] = sealed, outcome, call.key
		step["execBody"] = body
		step["providerStatus"], step["lastUpdateTime"] = "queued", now.Format(timeFormat)
		if err := saveDocument(ctx, tx, resourceTaskFamily, call.task, step); err != nil {
			return nil, nil, err
		}
	}
	account, err := s.csbReportAccount(ctx, tx, app, target)
	if err != nil {
		return nil, nil, err
	}
	if body.string("accountScope") != csbReportAccountScope(account) {
		return nil, nil, nil
	}
	call.accountVersion = modelEC2AccountVersion(account)
	return call, account, tx.Commit()
}

// Commit the unique send attempt after token acquisition and a fresh,
// transactionally fenced local permission and account check.
func (s service) startCSBReport(ctx context.Context, call *csbTerminalReport) (bool, error) {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	order, step, target, err := s.csbReportPair(ctx, tx, call.app, call.order)
	if err != nil || order == nil || target.binding != call.target.binding || order.string("workerCheckedAt") != call.claimAt ||
		order.string("subscriptionReportStatus") != "queued" || csbReportOutcome(order) != call.outcome || step.string("createBy") != call.actor {
		return false, err
	}
	body := objectField(step, "execBody")
	if body.string("deliveryKey") != call.key {
		return false, nil
	}
	fulfilled, err := s.csbReportFulfilled(ctx, tx, call.app, order)
	if err != nil || !fulfilled {
		return false, err
	}
	owned, err := reportOwned(ctx, tx, body.string("key"), s.csbOwner(call.app, call.order, call.task))
	if err != nil || !owned {
		return false, err
	}
	account, err := s.csbReportAccount(ctx, tx, call.app, target)
	if err != nil || modelEC2AccountVersion(account) != call.accountVersion || body.string("accountScope") != csbReportAccountScope(account) {
		return false, err
	}
	ok, err := s.csbReportPermitted(ctx, tx, call.app, order, true)
	if err != nil || !ok {
		return false, err
	}
	prior, err := strconv.Atoi(step.string("reportAttempts"))
	if err != nil && step["reportAttempts"] != nil {
		return false, err
	}
	now := time.Now()
	call.attempt = uuid()
	order["subscriptionReportStatus"], order["csbReportSentAt"] = "sending", workerTimestamp(now)
	step["status"], step["providerStatus"], step["reportAttempts"], step["lastUpdateTime"] = "running", "sending", prior+1, now.Format(timeFormat)
	body["attempt"] = call.attempt
	step["execBody"] = body
	if err := saveCSBOrder(ctx, tx, order, step); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func setCSBReportResult(order, step document, state string, httpStatus int) {
	now := time.Now().Format(timeFormat)
	order["subscriptionReportStatus"], step["providerStatus"], step["lastUpdateTime"] = state, state, now
	delete(order, "csbReportSentAt")
	if httpStatus > 0 {
		step["reportHTTPStatus"] = httpStatus
	}
	switch state {
	case "confirmed":
		step["status"], step["endDate"] = "success", now
	case "rejected":
		step["status"], step["endDate"] = "fail", now
	default:
		step["status"] = "unconfirmed"
	}
}

func (s service) finishCSBReport(ctx context.Context, call *csbTerminalReport, state string, httpStatus int) error {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	order, step, _, err := s.csbReportPair(ctx, tx, call.app, call.order)
	if err != nil || order == nil {
		return err
	}
	body := objectField(step, "execBody")
	status := order.string("subscriptionReportStatus")
	if call.attempt == "" || body.string("attempt") != call.attempt || body.string("deliveryKey") != call.key || status != "sending" && status != "unconfirmed" {
		return nil
	}
	setCSBReportResult(order, step, state, httpStatus)
	if err := saveCSBOrder(ctx, tx, order, step); err != nil {
		return err
	}
	return tx.Commit()
}

func (s service) reconcileCSBSubscriptionReport(ctx context.Context, app string, item environmentWork) error {
	call, account, err := s.prepareCSBReport(ctx, app, item)
	if err != nil || call == nil {
		return err
	}
	credential, err := s.openManualCloudCredential(app, account)
	if err != nil {
		return err
	}
	token, err := call.target.cloud.requestToken(ctx, account, credential)
	if err != nil {
		return err
	}
	ok, err := s.startCSBReport(ctx, call)
	if err != nil || !ok {
		return err
	}
	state, code := call.send(ctx, token)
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return s.finishCSBReport(finish, call, state, code)
}

func (call *csbTerminalReport) send(ctx context.Context, token string) (string, int) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, call.target.cloud.endpoint, bytes.NewReader(call.payload))
	if err != nil {
		return "unconfirmed", 0
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("appKey", call.target.key)
	req.Header.Set("appid", call.target.appID)
	req.Header.Set("userid", call.actor)
	req.Header.Set("Authorization", token)
	req.Header.Set("subscriptionId", call.root)
	req.Header.Set("Idempotency-Key", call.key)
	// net/http treats an Idempotency-Key as permission to replay a request
	// on a broken reused connection if GetBody can rewind it. Only the
	// persisted, explicitly authorized retry path may send another report.
	req.GetBody = nil
	res, err := call.target.cloud.client.Do(req)
	if err != nil {
		return "unconfirmed", 0
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, csbReplyLimit+1))
	if err != nil || len(raw) > csbReplyLimit {
		return "unconfirmed", res.StatusCode
	}
	switch res.StatusCode {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusUnprocessableEntity:
		return "rejected", res.StatusCode
	case http.StatusOK:
		return call.classifyCSBReceipt(raw), res.StatusCode
	default:
		return "unconfirmed", res.StatusCode
	}
}

func (call *csbTerminalReport) classifyCSBReceipt(raw []byte) string {
	clean := bytes.TrimSpace(raw)
	if len(clean) == 0 || strings.EqualFold(string(clean), "ok") {
		return "confirmed"
	}
	data, err := decodeESImportObject(clean)
	if err != nil || data == nil {
		return "unconfirmed"
	}
	entries := []document{data}
	for _, key := range []string{"data", "result"} {
		switch raw := data[key].(type) {
		case map[string]any:
			entries = append(entries, raw)
		case []any:
			for _, item := range raw {
				entry, ok := item.(map[string]any)
				if !ok {
					return "unconfirmed"
				}
				entries = append(entries, entry)
			}
		}
	}
	expected := map[string]string{"subscription_id": call.root, "subId": call.root, "subscriptionId": call.root,
		"sub_subscription_id": call.leaf, "childSubId": call.leaf, "subSubscriptionId": call.leaf,
		"idempotencyKey": call.key, "idempotency_key": call.key}
	outcome, _ := subscriptionOutcome(call.outcome)
	pending, rejected := false, false
	for _, entry := range entries {
		for _, obj := range []document{entry, objectField(entry, "attributes")} {
			for label, want := range expected {
				if value, present := obj[label]; present && value != want {
					return "unconfirmed"
				}
			}
			switch state := obj.string("status"); state {
			case "1", "2":
				if state != outcome {
					return "unconfirmed"
				}
			case "pending", "processing", "accepted":
				pending = true
			}
			code := obj.string("code")
			if code == "202" {
				pending = true
			}
			if code != "" && code != "200" && code != "202" || obj.string("success") == "false" || reportHasErrors(obj["errors"]) {
				rejected = true
			}
		}
	}
	if pending {
		return "unconfirmed"
	}
	if rejected {
		return "rejected"
	}
	return "confirmed"
}

func reportHasErrors(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	case string:
		return v != ""
	default:
		return true
	}
}
