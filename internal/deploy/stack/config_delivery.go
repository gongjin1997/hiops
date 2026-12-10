package stack

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/store"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/modelfile"
	"hiops/internal/deploy/runconfig"
)

func (s Service) stackConfigRule(app string, stack, command contract.Document) (string, contract.IACFileRule, error) {
	var selected string
	var result contract.IACFileRule
	source, target, err := StackConfigSelection(command.String("script"), stack.String("workPath"))
	if err != nil {
		return "", result, err
	}
	user := stack.String("runUser")
	for k, rule := range s.IACAgent.Files {
		if rule.Source != contract.StackConfigSource || rule.Environment != s.ParameterEnvironment || rule.App != app || rule.Reference != source || rule.Destination != target || user != "" && rule.User != user {
			continue
		}
		if selected != "" {
			return "", result, contract.ModelError("配置目标存在多个登记账号，请指定堆栈运行用户")
		}
		selected, result = k, rule
	}
	if selected == "" {
		return "", result, contract.ModelError("该配置、目标文件和执行账号未在本环境应用登记")
	}
	return selected, result, nil
}

func (s Service) HasStackConfigRule(app string, command contract.Document) bool {
	// A malformed or ambiguous native request must not silently fall over to
	// another connector after naming an explicitly registered configuration.
	fields := strings.Fields(command.String("script"))
	if len(fields) == 0 {
		return false
	}
	for _, r := range s.IACAgent.Files {
		if r.Source == contract.StackConfigSource && r.Environment == s.ParameterEnvironment && r.App == app && r.Reference == fields[0] {
			return true
		}
	}
	return false
}

func stackOperationPending(ctx context.Context, tx *sql.Tx, app, id string) (bool, error) {
	var busy bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`deployment_doc WHERE payload->>'appId'=$1 AND payload->>'stackId'=$2 AND
 ((family=$3 AND payload->>'status' IN ('create','running','dispatching','unconfirmed')) OR (family=$4 AND payload->>'state'='running')))`, app, id, contract.StackLogFamily, contract.StackConfigWorkFamily).Scan(&busy)
	return busy, err
}

// The original status probe has its own expiry path. Also fence it against a
// configuration operation, whose private receipt may outlive its public row.
func stackConfigPending(ctx context.Context, tx *sql.Tx, app, id string) (bool, error) {
	var busy bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'stackId'=$3 AND payload->>'state'='running')`, contract.StackConfigWorkFamily, app, id).Scan(&busy)
	return busy, err
}

func (s Service) DeployStackConfig(r *http.Request, app, actor, id, name string) (contract.Reply, error) {
	ctx := r.Context()
	env := s.ParameterEnvironment
	if env == "" || app != s.ParameterApp || !modelfile.New(s.Service).ModelFileTransportReady() {
		return contract.Reply{}, contract.ModelError("当前环境尚未登记 Go 堆栈配置分发")
	}
	tx, err := s.LockWrites(ctx)
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()
	stack, err := contract.FindDocument(ctx, tx, contract.StackDataFamily, id, "stackId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return contract.Reply{}, contract.ModelError("当前应用中没有此堆栈")
	}
	if err != nil {
		return contract.Reply{}, err
	}
	command, err := selectStackCommand(stack, name)
	if err != nil || command.String("type") != "config" || command.String("builtin") != "" {
		return contract.Reply{}, contract.ModelError("堆栈配置操作已更改")
	}
	registration, rule, err := s.stackConfigRule(app, stack, command)
	if err != nil {
		return contract.Reply{}, err
	}
	allowed, err := runconfig.New(s.Service).CanDeployStack(ctx, tx, actor, contract.StackStatusDeployPath, true)
	if err != nil {
		return contract.Reply{}, err
	}
	if !allowed {
		return contract.Reply{}, contract.ModelError("当前账号无权在本环境发布堆栈配置")
	}
	if pending := stack.String("stackConfigPendingId"); pending != "" {
		if err = s.reconcileStackConfigWork(ctx, tx, app, id, pending); err != nil {
			return contract.Reply{}, err
		}
	}
	busy, err := stackOperationPending(ctx, tx, app, id)
	if err != nil {
		return contract.Reply{}, err
	}
	if busy {
		return contract.Reply{}, contract.ModelError("当前堆栈仍有待确认或运行的操作")
	}
	group := stack.String("groupId")
	if _, err = contract.FindDocument(ctx, tx, contract.StackGroupFamily, group, "groupId", app, false); errors.Is(err, sql.ErrNoRows) {
		return contract.Reply{}, contract.ModelError("堆栈已不属于当前应用内的组")
	} else if err != nil {
		return contract.Reply{}, err
	}
	host, address := stack.String("hostName"), stack.String("hostIp")
	if !contract.ValidCloudComputeID(host) || address == "" {
		return contract.Reply{}, contract.ModelError("堆栈未绑定本环境的有效节点")
	}
	nodes, err := s.IACAgent.ModelFiles.Bind(ctx, tx, env, app, actor, contract.StackStatusDeployPath, []string{host})
	if err != nil {
		return contract.Reply{}, modelfile.ModelFileBusinessError(err)
	}
	node, ok := nodes[host]
	if len(nodes) != 1 || !ok || node.Binding == "" || node.Address != address {
		return contract.Reply{}, contract.ModelError("堆栈节点身份、地址或文件分发授权不符")
	}
	version, err := s.stackConfigVersion(ctx, tx, app, rule.Reference)
	if err != nil {
		return contract.Reply{}, err
	}
	if rule.SHA256 != "" && rule.SHA256 != version.digest {
		return contract.Reply{}, contract.ModelError("配置当前修订与登记的 SHA-256 不符")
	}
	approval, err := s.IACAgent.ModelFiles.Approve(r, tx, env, app, actor)
	if err != nil {
		return contract.Reply{}, modelfile.ModelFileBusinessError(err)
	}
	mode, err := strconv.ParseUint(rule.Mode, 8, 16)
	if err != nil {
		return contract.Reply{}, contract.ModelError("登记文件模式无效")
	}
	logID := contract.UUID()
	now := time.Now()
	const timeout = 1500
	order := contract.ModelFileOrder{IACFileHandoff: contract.IACFileHandoff{IACAgentBatch: contract.IACAgentBatch{ID: contract.ModelFileTransportPrefix + contract.UUID(), Environment: env, App: app, Actor: actor, Timeout: timeout, Hosts: []string{host}, Nodes: nodes},
		Target: rule.Destination, User: rule.User, SHA256: version.digest, Mode: uint32(mode)}, Action: contract.StackStatusDeployPath, Registration: registration, Binding: rule.Fingerprint(), RiskApproval: approval, Deadline: now.Add(timeout * time.Second).UTC(),
		StackConfig: &contract.StackConfigOrigin{StackID: id, LogID: logID, Command: name, ConfigID: rule.Reference, GroupID: group, Host: host, Address: address, WorkPath: stack.String("workPath"), RunUser: stack.String("runUser"), Revision: version.version, Size: version.size}}
	if !s.IACAgent.Files.AdmitsModelFile(order) {
		return contract.Reply{}, contract.ModelError("配置文件登记已更改")
	}
	leases, err := s.IACAgent.ModelFiles.Queue(ctx, tx, order)
	if err != nil {
		return contract.Reply{}, modelfile.ModelFileBusinessError(err)
	}
	if !modelfile.ValidModelFileLeases(order, leases) {
		return contract.Reply{}, contract.ModelError("堆栈文件未获得属于本节点的租约")
	}
	work := StackConfigWork{Order: order, Lease: leases[host], FileName: version.name, ConfigGroup: version.group, Port: stack.String("port"), Started: now.Format(contract.TimeFormat), State: "running"}
	if err = s.saveStackConfigWork(ctx, tx, work); err != nil {
		return contract.Reply{}, err
	}
	if err = contract.SaveDocument(ctx, tx, contract.StackLogFamily, logID, work.log()); err != nil {
		return contract.Reply{}, err
	}
	stack["stackConfigPendingId"] = logID
	if err = contract.SaveDocument(ctx, tx, contract.StackDataFamily, id, stack); err != nil {
		return contract.Reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	s.Record(r, "stack.deploy", logID)
	return contract.Reply{Code: "200", Fields: contract.Document{"jobId": logID}}, nil
}

func (s Service) finishStackConfig(ctx context.Context, tx *sql.Tx, work StackConfigWork, state, message string, receipt *contract.ModelFileReceipt) error {
	if work.State != "running" {
		return nil
	}
	origin := work.Order.StackConfig
	work.State, work.Message, work.Receipt, work.Finished = state, message, receipt, time.Now().Format(contract.TimeFormat)
	if err := s.saveStackConfigWork(ctx, tx, work); err != nil {
		return err
	}
	if err := restoreStackConfigLog(ctx, tx, work); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`deployment_doc SET payload=payload-'stackConfigPendingId'
 WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload->>'stackConfigPendingId'=$4`, contract.StackDataFamily, origin.StackID, work.Order.App, origin.LogID)
	return err
}

// Called in the native transport's result transaction. Its immutable success
// survives a lost HTTP acknowledgement and later catalog or policy changes.
func PublishStackConfigReceipt(ctx context.Context, tx *sql.Tx, order contract.ModelFileOrder, host, target string, out agentproto.OperationResult, credentialKey string) error {
	if order.StackConfig == nil {
		return contract.ModelError("缺少配置发布来源")
	}
	s := New(contract.Service{CredentialKey: credentialKey})
	w, err := s.ReadStackConfigWork(ctx, tx, order.Environment, order.App, order.StackConfig.LogID)
	if err != nil {
		return err
	}
	if !sameStackConfigOrder(w.Order, order) || w.Lease != target || host != order.StackConfig.Host {
		return contract.ModelError("节点回执与原配置发布单不符")
	}
	if w.State != "running" {
		return nil
	}
	if !out.Success {
		return s.finishStackConfig(ctx, tx, w, "fail", "节点报告配置文件未完成", nil)
	}
	receipt := contract.MatchIACFileReceipt(out, order.Target, order.User, order.SHA256, fmt.Sprintf("%04o", order.Mode))
	if receipt == nil {
		return contract.ModelError("节点未确认登记的文件属性与摘要")
	}
	return s.finishStackConfig(ctx, tx, w, "success", "节点已确认配置文件内容、属主、主组及模式", receipt)
}

func (s Service) closeStackConfig(ctx context.Context, tx *sql.Tx, w StackConfigWork, state, reason string) error {
	if w.State != "running" {
		return nil
	}
	if s.IACAgent.ModelFiles.Cancel != nil {
		if err := s.IACAgent.ModelFiles.Cancel(ctx, tx, w.Order); err != nil {
			return modelfile.ModelFileBusinessError(err)
		}
	}
	return s.finishStackConfig(ctx, tx, w, state, reason, nil)
}

func (s Service) reconcileStackConfigWork(ctx context.Context, tx *sql.Tx, app, stack, id string) error {
	w, err := s.ReadStackConfigWork(ctx, tx, s.ParameterEnvironment, app, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if w.Order.StackConfig.StackID != stack {
		return nil
	}
	if w.State != "running" {
		return restoreStackConfigLog(ctx, tx, w)
	}
	current, err := stackConfigCurrent(ctx, tx, w.Order)
	if err != nil {
		return err
	}
	if !current || !s.IACAgent.Files.AdmitsModelFile(w.Order) || s.IACAgent.ModelFiles.Observe == nil {
		return s.closeStackConfig(ctx, tx, w, "fail", "原配置、节点、堆栈操作或文件登记已变更")
	}
	host := w.Order.StackConfig.Host
	results, err := s.IACAgent.ModelFiles.Observe(ctx, tx, w.Order, map[string]string{host: w.Lease})
	var rejection contract.ModelError
	if errors.As(modelfile.ModelFileBusinessError(err), &rejection) {
		return s.closeStackConfig(ctx, tx, w, "fail", "原发布权限、配置登记或租约已失效")
	}
	if err != nil {
		return err
	}
	switch modelfile.ModelFileOutcome(w.Order, results) {
	case "success":
		return s.finishStackConfig(ctx, tx, w, "success", "节点已确认配置文件内容、属主、主组及模式", results[host].Receipt)
	case "timeout":
		return s.closeStackConfig(ctx, tx, w, "timeout", "未在发布期限内收到节点落盘回执")
	case "fail":
		return s.closeStackConfig(ctx, tx, w, "fail", "未收到属于本文件的成功回执")
	}
	if !time.Now().Before(w.Order.Deadline) {
		return s.closeStackConfig(ctx, tx, w, "timeout", "未在发布期限内收到节点落盘回执")
	}
	return restoreStackConfigLog(ctx, tx, w)
}

// Recover a missing or stale public projection only from the authenticated
// work record. The catalog's service-health state is independent of delivery.
func restoreStackConfigLog(ctx context.Context, tx *sql.Tx, w StackConfigWork) error {
	data, err := json.Marshal(w.log())
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO `+store.LegacyTablePrefix+`deployment_doc(family,id,payload) VALUES($1,$2,$3::jsonb)
 ON CONFLICT(family,id) DO UPDATE SET payload=EXCLUDED.payload
 WHERE `+store.LegacyTablePrefix+`deployment_doc.payload->>'appId'=$4 AND `+store.LegacyTablePrefix+`deployment_doc.payload->>'stackId'=$5
 AND `+store.LegacyTablePrefix+`deployment_doc.payload IS DISTINCT FROM EXCLUDED.payload`, contract.StackLogFamily, w.Order.StackConfig.LogID, string(data), w.Order.App, w.Order.StackConfig.StackID)
	return err
}

func (s Service) refreshStackConfig(ctx context.Context, app, stack, log string) error {
	if s.IACAgent.ModelFiles.Observe == nil {
		return nil
	}
	tx, err := s.LockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if log == "" {
		err = tx.QueryRowContext(ctx, `SELECT id FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'stackId'=$3 AND payload->>'state'='running' ORDER BY seq LIMIT 1`,
			contract.StackConfigWorkFamily, app, stack).Scan(&log)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	if err = s.reconcileStackConfigWork(ctx, tx, app, stack, log); err != nil {
		return err
	}
	return tx.Commit()
}

func (s Service) ReconcileStackConfigFiles(ctx context.Context, app string) error {
	if s.IACAgent.ModelFiles.Observe == nil {
		return nil
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT id,payload->>'stackId' FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'state'='running' AND coalesce(payload->>'checkedAt','')<$3
 ORDER BY coalesce(payload->>'checkedAt',''),seq LIMIT 16`, contract.StackConfigWorkFamily, app, contract.WorkerTimestamp(time.Now().Add(-contract.ControlPollDelay)))
	if err != nil {
		return err
	}
	var pending [][2]string
	for rows.Next() {
		var p [2]string
		if err := rows.Scan(&p[0], &p[1]); err != nil {
			rows.Close()
			return err
		}
		pending = append(pending, p)
	}
	rowErr := rows.Err()
	if err := rows.Close(); err != nil {
		return err
	}
	if rowErr != nil {
		return rowErr
	}
	var joined error
	for _, p := range pending {
		err := s.checkQueuedStackConfig(ctx, app, p[0], p[1])
		joined = errors.Join(joined, err)
	}
	return joined
}

func (s Service) checkQueuedStackConfig(ctx context.Context, app, id, stack string) error {
	tx, err := s.LockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = s.reconcileStackConfigWork(ctx, tx, app, stack, id); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`deployment_doc SET payload=jsonb_set(payload,'{checkedAt}',to_jsonb($4::text)) WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload->>'state'='running'`,
		contract.StackConfigWorkFamily, id, app, contract.WorkerTimestamp(time.Now()))
	if err != nil {
		return err
	}
	return tx.Commit()
}
