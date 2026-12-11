package transport

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/approval"
	deploy "hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/ops"
	"hiops/internal/store"
)

const modelScriptFingerprintPrefix = "model-script-v1/"

func (s *Service) ModelScriptTransport() deploy.ModelScriptTransport {
	return deploy.ModelScriptTransport{
		Bind:    s.bindModelScriptNodes,
		Approve: s.approveModelScript,
		Queue:   s.queueModelScript,
		Observe: s.observeModelScript,
		Cancel:  s.cancelModelScript,
	}
}

func (s *Service) bindModelScriptNodes(ctx context.Context, tx *sql.Tx, env, app, actor, action string, hosts []string) (map[string]deploy.IACNode, error) {
	allowed, err := s.allowedModelFileAction(ctx, tx, env, app, actor, action)
	if err != nil || !allowed {
		return nil, err
	}
	_, _, merged, err := s.resolveModelFileNodes(ctx, tx, env, app, actor, true, hosts)
	return merged, err
}

func (s *Service) approveModelScript(r *http.Request, tx *sql.Tx, env, app, actor string) (string, error) {
	if env != s.LegacyProject() || app != s.LegacyAppID() || actor == "" {
		return "", deploy.IACScriptRejection("原请求与模型脚本审批范围不符")
	}
	// Check both template.script (primary policy for template script steps) and command.run (legacy fallback).
	requiredOp := ""
	if enabled, err := approval.ReadRiskPolicy(context.Background(), tx, env, approval.RiskTemplateScript); err != nil {
		return "", err
	} else if enabled {
		requiredOp = approval.RiskTemplateScript
	} else if enabled, err := approval.ReadRiskPolicy(context.Background(), tx, env, approval.RiskRunScript); err != nil {
		return "", err
	} else if enabled {
		requiredOp = approval.RiskRunScript
	}
	if requiredOp == "" {
		return "", nil
	}
	if r == nil {
		return "", deploy.IACScriptRejection("模型脚本执行需要原请求中的高危操作审批")
	}
	if r.Header.Get("userid") != actor || r.PathValue("project") != env {
		return "", deploy.IACScriptRejection("原请求与模型脚本审批范围不符")
	}
	id, err := approval.ConsumeOperationRisk(r, tx, actor, env, requiredOp, app)
	var denied *httpx.ReleaseError
	if errors.As(err, &denied) {
		return "", deploy.IACScriptRejection(denied.Message)
	}
	return id, err
}

func modelScriptRiskAllowed(ctx context.Context, tx *sql.Tx, order deploy.ModelScriptOrder) (bool, error) {
	tplEnabled, err := approval.ReadRiskPolicy(ctx, tx, order.Environment, approval.RiskTemplateScript)
	if err != nil {
		return false, err
	}
	cmdEnabled, err := approval.ReadRiskPolicy(ctx, tx, order.Environment, approval.RiskRunScript)
	if err != nil {
		return false, err
	}
	if !tplEnabled && !cmdEnabled {
		return true, nil
	}
	if order.RiskApproval == "" {
		return false, nil
	}
	var matched bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM approval_risk_orders
 WHERE id=$1 AND project_id=$2 AND requester=$3
   AND operation IN ($4, 'command.run', $5)
   AND ($6='' OR resource=$6) AND status='approved'
   AND consumed_at IS NOT NULL AND consumed_at<expires_at)`, order.RiskApproval, order.Environment, order.Actor, approval.RiskTemplateScript, approval.RiskRunScript, order.App).Scan(&matched)
	return matched, err
}

func validModelScriptOrder(order deploy.ModelScriptOrder) bool {
	id, ok := strings.CutPrefix(order.ID, deploy.ModelScriptTransportPrefix)
	raw, err := hex.DecodeString(id)
	if !ok || err != nil || len(raw) != 16 || strings.ToLower(id) != id || order.Deadline.IsZero() ||
		order.Timeout < 1 || order.Timeout > 604800 || len(order.Hosts) == 0 || len(order.Hosts) != len(order.Nodes) ||
		order.ModelJob == "" || order.ModelTask == "" || order.Script == "" || order.Digest == "" {
		return false
	}
	return true
}

func modelScriptFingerprint(order deploy.ModelScriptOrder) (string, []byte, error) {
	meta := struct {
		ID, Environment, App, Actor, Action, ModelJob, ModelTask, User, ScriptType, Digest string
		Parameters                                                                         map[string]string
		Outputs                                                                            []string
		Deadline                                                                           time.Time
		Hosts                                                                              []string
	}{
		ID: order.ID, Environment: order.Environment, App: order.App, Actor: order.Actor,
		Action: order.Action, ModelJob: order.ModelJob, ModelTask: order.ModelTask,
		User: order.User, ScriptType: order.ScriptType, Digest: order.Digest,
		Parameters: order.Parameters, Outputs: order.Outputs, Deadline: order.Deadline.UTC(), Hosts: order.Hosts,
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return "", nil, err
	}
	sum := sha256.Sum256(raw)
	return modelScriptFingerprintPrefix + hex.EncodeToString(sum[:]), raw, nil
}

func modelScriptBuiltinCheck(order deploy.ModelScriptOrder) string {
	if len(order.Outputs) != 0 || (order.ScriptType != "sh" && order.ScriptType != "shell") {
		return ""
	}
	switch strings.TrimSpace(order.Script) {
	case "hostname", "uptime", "uname -s", "uname -m":
		return strings.TrimSpace(order.Script)
	}
	return ""
}

func (s *Service) authorizeModelScriptContent(ctx context.Context, tx *sql.Tx, order deploy.ModelScriptOrder) (bool, error) {
	if err := ops.CheckBasicScriptRules(ctx, tx, order.Script); err != nil {
		return false, deploy.IACScriptRejection(err.Error())
	}
	if modelScriptBuiltinCheck(order) != "" {
		return true, nil
	}
	// 1. Check strict IACScriptRules registry.
	for _, rule := range s.ScriptRules {
		if rule.Environment == order.Environment && rule.App == order.App && rule.User == order.User && rule.Digest == order.Digest {
			ok := true
			for _, name := range order.Outputs {
				if !slices.Contains(rule.Outputs, name) {
					ok = false
					break
				}
			}
			if ok {
				return true, nil
			}
		}
	}
	// 2. Check environment's approved ops_script_t script library with matching digest.
	var registered bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ops_scripts
 WHERE appid=$1 AND lower(type)=$2 AND content=$3
   AND lower(coalesce(script_status,''))='approved'
   AND lower(coalesce(sha256,''))=$4)`, order.App, strings.ToLower(order.ScriptType), order.Script, strings.ToLower(strings.TrimSpace(order.Digest))).Scan(&registered)
	return registered, err
}

func (s *Service) verifyModelScript(ctx context.Context, tx *sql.Tx, order deploy.ModelScriptOrder) (bool, error) {
	allowed, err := s.allowedModelFileAction(ctx, tx, order.Environment, order.App, order.Actor, order.Action)
	if err != nil || !allowed {
		return false, err
	}
	if order.Dictionary {
		if allowed, err := s.AuthorizeDeploymentDictionary(ctx, tx, order.Actor); err != nil || !allowed {
			return false, err
		}
	}
	if order.Global {
		if allowed, err := s.AuthorizeParameterDefaults(ctx, tx, order.Actor); err != nil || !allowed {
			return false, err
		}
	}
	if order.ProtectedDefaults {
		if allowed, err := s.AuthorizeProtectedParameterDefaults(ctx, tx, order.Actor); err != nil || !allowed {
			return false, err
		}
	}
	return modelScriptRiskAllowed(ctx, tx, order)
}

func (s *Service) queueModelScript(ctx context.Context, tx *sql.Tx, order deploy.ModelScriptOrder) (map[string]string, error) {
	denied := deploy.IACScriptRejection("模型脚本登记、审批、节点或部署授权无效")
	if !validModelScriptOrder(order) || !time.Now().Before(order.Deadline) {
		return nil, denied
	}
	allowed, err := s.verifyModelScript(ctx, tx, order)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, denied
	}
	admitted, err := s.authorizeModelScriptContent(ctx, tx, order)
	if err != nil {
		return nil, err
	}
	if !admitted {
		return nil, deploy.IACScriptRejection("模型脚本未在本环境脚本库或 IaC 脚本规则中登记")
	}
	_, _, current, err := s.resolveModelFileNodes(ctx, tx, order.Environment, order.App, order.Actor, true, order.Hosts)
	if err != nil {
		return nil, err
	}
	if !maps.Equal(current, order.Nodes) {
		return nil, denied
	}
	fp, raw, err := modelScriptFingerprint(order)
	if err != nil {
		return nil, err
	}
	work := agentproto.OperationWork{
		User:         order.User,
		ScriptType:   order.ScriptType,
		ScriptDigest: order.Digest,
		Parameters:   maps.Clone(order.Parameters),
		Check:        modelScriptBuiltinCheck(order),
		Timeout:      order.Timeout,
	}
	if work.Check == "" {
		work.IACScript = &agentproto.IACScriptWork{EnvironmentID: order.Environment}
	}
	wire, err := json.Marshal(work)
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO ops_jobs(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,created_by,last_updated_by,created_date,last_updated_date,start_time)
 VALUES($1,'模型脚本执行',$2,'runscript','running',$3,$4,0,$5,$5,clock_timestamp(),clock_timestamp(),clock_timestamp())`, order.ID, order.App, string(wire), order.Timeout, order.Actor); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO ops_basic_jobs(job,kind,parameters,payload,size_bytes,digest,requester,fingerprint,deadline)
 VALUES($1,'runscript',$2::jsonb||jsonb_build_object('modelScript',$8::jsonb),$3,$4,$5,$6,$7,$9)`, order.ID, string(wire), []byte(order.Script), len(order.Script), order.Digest, order.Actor, fp, string(raw), order.Deadline); err != nil {
		return nil, err
	}
	mode := 0
	in := ops.BasicJobInput{Type: "runscript", Timeout: order.Timeout, Mode: &mode}
	for _, host := range order.Hosts {
		in.Servers = append(in.Servers, ops.BasicServer{HostName: host, Address: order.Nodes[host].Address})
	}
	receipts, err := s.OpsService().DispatchBasicJobTx(ctx, tx, order.Environment, order.App, order.Actor, order.ID, "runscript", in, work, true)
	if err != nil {
		var rejected *httpx.ReleaseError
		if errors.As(err, &rejected) {
			return nil, deploy.IACScriptRejection(rejected.Message)
		}
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO ops_job_logs(id,job_oid,running_log,created_date,created_by)
 VALUES($1,$1,jsonb_build_array(jsonb_build_object('taskType','start','message','已核验模型脚本，等待节点执行'))::text,clock_timestamp(),$2)`, order.ID, order.Actor); err != nil {
		return nil, err
	}
	targets := make(map[string]string, len(receipts))
	for _, rec := range receipts {
		targets[rec.HostName] = rec.TargetID
	}
	return targets, nil
}

func (s *Service) observeModelScript(ctx context.Context, tx *sql.Tx, order deploy.ModelScriptOrder, leases map[string]string) (map[string]deploy.ModelScriptObservation, error) {
	denied := deploy.IACScriptRejection("模型脚本回执归属或租约不符")
	if !validModelScriptOrder(order) || order.Environment != s.LegacyProject() || order.App != s.LegacyAppID() || len(leases) != len(order.Hosts) {
		return nil, denied
	}
	allowed, err := s.verifyModelScript(ctx, tx, order)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, deploy.IACScriptRejection("模型脚本审批或部署授权已无效")
	}
	rows, err := tx.QueryContext(ctx, `SELECT t.id,t.node_name,t.status,t.receipt,t.finished_at,t.transport,coalesce(t.node_id,''),t.address,t.environment,coalesce(t.credential_hash,''),
 EXISTS(SELECT 1 FROM node_agents n WHERE n.id=t.node_id AND n.project_id=$2 AND n.name=t.node_name AND n.address=t.address
 AND n.environment=t.environment AND n.token_hash=t.credential_hash AND n.disabled_at IS NULL)
 FROM ops_basic_targets t WHERE t.job=$1`, order.ID, order.Environment)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type scriptRow struct {
		id, host, status, transport string
		node                        ops.BasicNodeIdentity
		receipt                     []byte
		finished                    sql.NullTime
		current                     bool
	}
	var scanned []scriptRow
	for rows.Next() {
		var r scriptRow
		var nodeID, nodeAddr, nodeEnv, nodeHash string
		if err := rows.Scan(&r.id, &r.host, &r.status, &r.receipt, &r.finished, &r.transport, &nodeID, &nodeAddr, &nodeEnv, &nodeHash, &r.current); err != nil {
			return nil, err
		}
		r.node = ops.NewBasicNodeIdentity(nodeID, order.Environment, order.App, nodeEnv, r.host, nodeAddr, nodeHash)
		scanned = append(scanned, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	output := make(map[string]deploy.ModelScriptObservation, len(leases))
	for _, r := range scanned {
		id, host, status, transport, node, receipt, finished, current := r.id, r.host, r.status, r.transport, r.node, r.receipt, r.finished, r.current
		expected, ok := order.Nodes[host]
		if transport == "salt" {
			saltFound, e := s.SaltIACNodes(ctx, tx, order.Environment, order.App, order.Actor, []string{host})
			if e != nil {
				return nil, e
			}
			if id == "" || leases[host] != id || !ok || expected.Address != node.Address() {
				return nil, denied
			}
			current = len(saltFound) == 1 && saltFound[host] == expected
		} else {
			wantBinding := store.TokenDigest(strings.Join([]string{node.Project(), node.App(), node.ID(), node.Name(), node.Address(), node.Env(), node.Hash()}, "\x00"))
			if id == "" || leases[host] != id || !ok || expected.Address != node.Address() || expected.Binding != wantBinding {
				return nil, denied
			}
		}
		observation := deploy.ModelScriptObservation{State: status}
		switch {
		case finished.Valid && !finished.Time.Before(order.Deadline),
			(status == "queued" || status == "running") && !time.Now().Before(order.Deadline):
			observation.State = "timeout"
		case !current:
			observation.State = "fail"
		case status == "success" || status == "failed":
			var res agentproto.OperationResult
			if json.Unmarshal(receipt, &res) == nil {
				observation.Message = res.Message
				if res.IACScript != nil {
					if res.IACScript.ExitCode != nil {
						observation.ExitCode = *res.IACScript.ExitCode
					}
					observation.Outputs = res.IACScript.Outputs
				}
			}
			if status == "failed" {
				observation.State = "fail"
			}
		}
		output[host] = observation
	}
	if len(output) != len(leases) {
		return nil, denied
	}
	return output, nil
}

func (s *Service) cancelModelScript(ctx context.Context, tx *sql.Tx, order deploy.ModelScriptOrder) error {
	if !validModelScriptOrder(order) || order.Environment != s.LegacyProject() || order.App != s.LegacyAppID() {
		return deploy.IACScriptRejection("模型脚本取消范围无效")
	}
	res, err := tx.ExecContext(ctx, `UPDATE ops_basic_targets SET status='canceled',finished_at=clock_timestamp()
 WHERE job=$1 AND status IN ('queued','running')`, order.ID)
	if err != nil {
		return err
	}
	changed, err := res.RowsAffected()
	if err != nil || changed == 0 {
		return err
	}
	return ops.RefreshBasicJob(ctx, tx, order.ID)
}
