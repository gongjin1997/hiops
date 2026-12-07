package platform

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

	"liveops/internal/legacyappmodel"
	"liveops/internal/nodeoperation"
)

const modelScriptFingerprintPrefix = "model-script-v1/"

func (s *Server) modelScriptTransport() legacyappmodel.ModelScriptTransport {
	return legacyappmodel.ModelScriptTransport{
		Bind:    s.bindModelScriptNodes,
		Approve: s.approveModelScript,
		Queue:   s.queueModelScript,
		Observe: s.observeModelScript,
		Cancel:  s.cancelModelScript,
	}
}

func (s *Server) bindModelScriptNodes(ctx context.Context, tx *sql.Tx, env, app, actor, action string, hosts []string) (map[string]legacyappmodel.IACNode, error) {
	allowed, err := s.allowedModelFileAction(ctx, tx, env, app, actor, action)
	if err != nil || !allowed {
		return nil, err
	}
	_, _, merged, err := s.resolveModelFileNodes(ctx, tx, env, app, actor, true, hosts)
	return merged, err
}

func (s *Server) approveModelScript(r *http.Request, tx *sql.Tx, env, app, actor string) (string, error) {
	if env != s.legacyProject() || app != s.legacyAppID() || actor == "" {
		return "", legacyappmodel.IACScriptRejection("原请求与模型脚本审批范围不符")
	}
	if r == nil {
		enabled, err := readRiskPolicy(context.Background(), tx, env, riskRunScript)
		if err != nil || !enabled {
			return "", err
		}
		return "", legacyappmodel.IACScriptRejection("模型脚本执行需要原请求中的风控批准")
	}
	if r.Header.Get("userid") != actor || r.PathValue("project") != env {
		return "", legacyappmodel.IACScriptRejection("原请求与模型脚本审批范围不符")
	}
	id, err := consumeOperationRisk(r, tx, actor, env, riskRunScript, app)
	var denied *releaseError
	if errors.As(err, &denied) {
		return "", legacyappmodel.IACScriptRejection(denied.message)
	}
	return id, err
}

func modelScriptRiskAllowed(ctx context.Context, tx *sql.Tx, order legacyappmodel.ModelScriptOrder) (bool, error) {
	enabled, err := readRiskPolicy(ctx, tx, order.Environment, riskRunScript)
	if err != nil || !enabled {
		return !enabled, err
	}
	if order.RiskApproval == "" {
		return false, nil
	}
	var matched bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_operation_risk_orders
 WHERE id=$1 AND project_id=$2 AND requester=$3 AND operation=$4 AND resource=$5 AND status='approved'
 AND consumed_at IS NOT NULL AND consumed_at<expires_at)`, order.RiskApproval, order.Environment, order.Actor, riskRunScript, order.App).Scan(&matched)
	return matched, err
}

func validModelScriptOrder(order legacyappmodel.ModelScriptOrder) bool {
	id, ok := strings.CutPrefix(order.ID, legacyappmodel.ModelScriptTransportPrefix)
	raw, err := hex.DecodeString(id)
	if !ok || err != nil || len(raw) != 16 || strings.ToLower(id) != id || order.Deadline.IsZero() ||
		order.Timeout < 1 || order.Timeout > 604800 || len(order.Hosts) == 0 || len(order.Hosts) != len(order.Nodes) ||
		order.ModelJob == "" || order.ModelTask == "" || order.Script == "" || order.Digest == "" {
		return false
	}
	return true
}

func modelScriptFingerprint(order legacyappmodel.ModelScriptOrder) (string, []byte, error) {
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

func modelScriptBuiltinCheck(order legacyappmodel.ModelScriptOrder) string {
	if len(order.Outputs) != 0 || (order.ScriptType != "sh" && order.ScriptType != "shell") {
		return ""
	}
	switch strings.TrimSpace(order.Script) {
	case "hostname", "uptime", "uname -s", "uname -m":
		return strings.TrimSpace(order.Script)
	}
	return ""
}

func (s *Server) authorizeModelScriptContent(ctx context.Context, tx *sql.Tx, order legacyappmodel.ModelScriptOrder) (bool, error) {
	if err := checkBasicScriptRules(ctx, tx, order.Script); err != nil {
		return false, legacyappmodel.IACScriptRejection(err.Error())
	}
	if modelScriptBuiltinCheck(order) != "" {
		return true, nil
	}
	// 1. Check strict IACScriptRules registry.
	for _, rule := range s.platformServer().options.IACScriptRules {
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
	// 2. Check environment's registered ops_script_t script library.
	var registered bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ops_script_t
 WHERE appid=$1 AND lower(type)=$2 AND content=$3)`,
		order.App, strings.ToLower(order.ScriptType), order.Script).Scan(&registered)
	return registered, err
}

func (s *Server) verifyModelScript(ctx context.Context, tx *sql.Tx, order legacyappmodel.ModelScriptOrder) (bool, error) {
	allowed, err := s.allowedModelFileAction(ctx, tx, order.Environment, order.App, order.Actor, order.Action)
	if err != nil || !allowed {
		return false, err
	}
	if order.Dictionary {
		if allowed, err := s.authorizeDeploymentDictionary(ctx, tx, order.Actor); err != nil || !allowed {
			return false, err
		}
	}
	if order.Global {
		if allowed, err := s.authorizeParameterDefaults(ctx, tx, order.Actor); err != nil || !allowed {
			return false, err
		}
	}
	if order.ProtectedDefaults {
		if allowed, err := s.authorizeProtectedParameterDefaults(ctx, tx, order.Actor); err != nil || !allowed {
			return false, err
		}
	}
	return modelScriptRiskAllowed(ctx, tx, order)
}

func (s *Server) queueModelScript(ctx context.Context, tx *sql.Tx, order legacyappmodel.ModelScriptOrder) (map[string]string, error) {
	denied := legacyappmodel.IACScriptRejection("模型脚本登记、审批、节点或部署授权无效")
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
		return nil, legacyappmodel.IACScriptRejection("模型脚本未在本环境脚本库或 IaC 脚本规则中登记")
	}
	_, saltNodes, current, err := s.resolveModelFileNodes(ctx, tx, order.Environment, order.App, order.Actor, true, order.Hosts)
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
	work := nodeoperation.Work{
		User:         order.User,
		ScriptType:   order.ScriptType,
		ScriptDigest: order.Digest,
		Parameters:   maps.Clone(order.Parameters),
		Check:        modelScriptBuiltinCheck(order),
		Timeout:      order.Timeout,
	}
	if work.Check == "" {
		work.IACScript = &nodeoperation.IACScriptWork{EnvironmentID: order.Environment}
	}
	wire, err := json.Marshal(work)
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO ops_job_t(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,created_by,last_updated_by,created_date,last_updated_date,start_time)
 VALUES($1,'模型脚本执行',$2,'runscript','running',$3,$4,0,$5,$5,clock_timestamp(),clock_timestamp(),clock_timestamp())`,
		order.ID, order.App, string(wire), order.Timeout, order.Actor); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO liveops_basic_jobs(job,kind,parameters,payload,size_bytes,digest,requester,fingerprint,deadline)
 VALUES($1,'runscript',$2::jsonb||jsonb_build_object('modelScript',$8::jsonb),$3,$4,$5,$6,$7,$9)`,
		order.ID, string(wire), []byte(order.Script), len(order.Script), order.Digest, order.Actor, fp, string(raw), order.Deadline); err != nil {
		return nil, err
	}
	mode := 0
	in := basicJobInput{Type: "runscript", Timeout: order.Timeout, Mode: &mode}
	for _, host := range order.Hosts {
		in.Servers = append(in.Servers, basicServer{HostName: host, Address: order.Nodes[host].Address})
	}
	if len(saltNodes) > 0 {
		resolved, err := resolveBasicNativeTargets(ctx, tx, order.Environment, in.Servers, true)
		if err != nil {
			return nil, denied
		}
		if err = s.resolveBasicSaltOps(ctx, tx, order.Actor, "runscript", work, resolved); err != nil {
			var rejected *releaseError
			if errors.As(err, &rejected) {
				return nil, legacyappmodel.IACScriptRejection(rejected.message)
			}
			return nil, err
		}
		if err = insertResolvedBasicTargets(ctx, tx, order.ID, "runscript", in, resolved); err != nil {
			return nil, err
		}
	} else {
		if err = insertBasicTargets(ctx, tx, order.Environment, order.ID, in); err != nil {
			return nil, err
		}
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO ops_job_log_t(id,job_oid,running_log,created_date,created_by)
 VALUES($1,$1,jsonb_build_array(jsonb_build_object('taskType','start','message','已核验模型脚本，等待节点执行'))::text,clock_timestamp(),$2)`,
		order.ID, order.Actor); err != nil {
		return nil, err
	}
	return readIACBasicTargets(ctx, tx, order.ID, len(order.Hosts))
}

func (s *Server) observeModelScript(ctx context.Context, tx *sql.Tx, order legacyappmodel.ModelScriptOrder, leases map[string]string) (map[string]legacyappmodel.ModelScriptObservation, error) {
	denied := legacyappmodel.IACScriptRejection("模型脚本回执归属或租约不符")
	if !validModelScriptOrder(order) || order.Environment != s.legacyProject() || order.App != s.legacyAppID() || len(leases) != len(order.Hosts) {
		return nil, denied
	}
	allowed, err := s.verifyModelScript(ctx, tx, order)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, legacyappmodel.IACScriptRejection("模型脚本审批或部署授权已无效")
	}
	rows, err := tx.QueryContext(ctx, `SELECT t.id,t.node_name,t.status,t.receipt,t.finished_at,t.transport,coalesce(t.node_id,''),t.address,t.environment,coalesce(t.credential_hash,''),
 EXISTS(SELECT 1 FROM nodes n WHERE n.id=t.node_id AND n.project_id=$2 AND n.name=t.node_name AND n.address=t.address
 AND n.environment=t.environment AND n.token_hash=t.credential_hash AND n.disabled_at IS NULL)
 FROM liveops_basic_targets t WHERE t.job=$1`, order.ID, order.Environment)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type scriptRow struct {
		id, host, status, transport string
		node                        basicNodeIdentity
		receipt                     []byte
		finished                    sql.NullTime
		current                     bool
	}
	var scanned []scriptRow
	for rows.Next() {
		var r scriptRow
		if err := rows.Scan(&r.id, &r.host, &r.status, &r.receipt, &r.finished, &r.transport, &r.node.id, &r.node.address, &r.node.env, &r.node.hash, &r.current); err != nil {
			return nil, err
		}
		scanned = append(scanned, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	output := make(map[string]legacyappmodel.ModelScriptObservation, len(leases))
	for _, r := range scanned {
		id, host, status, transport, node, receipt, finished, current := r.id, r.host, r.status, r.transport, r.node, r.receipt, r.finished, r.current
		node.project, node.app, node.name = order.Environment, order.App, host
		expected, ok := order.Nodes[host]
		if transport == "salt" {
			saltFound, e := s.saltIACNodes(ctx, tx, order.Environment, order.App, order.Actor, []string{host})
			if e != nil {
				return nil, e
			}
			if id == "" || leases[host] != id || !ok || expected.Address != node.address {
				return nil, denied
			}
			current = len(saltFound) == 1 && saltFound[host] == expected
		} else {
			wantBinding := tokenDigest(strings.Join([]string{node.project, node.app, node.id, node.name, node.address, node.env, node.hash}, "\x00"))
			if id == "" || leases[host] != id || !ok || expected.Address != node.address || expected.Binding != wantBinding {
				return nil, denied
			}
		}
		obs := legacyappmodel.ModelScriptObservation{State: status}
		switch {
		case finished.Valid && !finished.Time.Before(order.Deadline),
			(status == "queued" || status == "running") && !time.Now().Before(order.Deadline):
			obs.State = "timeout"
		case !current:
			obs.State = "fail"
		case status == "success" || status == "failed":
			var res nodeoperation.Result
			if json.Unmarshal(receipt, &res) == nil {
				obs.Message = res.Message
				if res.IACScript != nil {
					if res.IACScript.ExitCode != nil {
						obs.ExitCode = *res.IACScript.ExitCode
					}
					obs.Outputs = res.IACScript.Outputs
				}
			}
			if status == "failed" {
				obs.State = "fail"
			}
		}
		output[host] = obs
	}
	if len(output) != len(leases) {
		return nil, denied
	}
	return output, nil
}

func (s *Server) cancelModelScript(ctx context.Context, tx *sql.Tx, order legacyappmodel.ModelScriptOrder) error {
	if !validModelScriptOrder(order) || order.Environment != s.legacyProject() || order.App != s.legacyAppID() {
		return legacyappmodel.IACScriptRejection("模型脚本取消范围无效")
	}
	res, err := tx.ExecContext(ctx, `UPDATE liveops_basic_targets SET status='canceled',finished_at=clock_timestamp()
 WHERE job=$1 AND status IN ('queued','running')`, order.ID)
	if err != nil {
		return err
	}
	changed, err := res.RowsAffected()
	if err != nil || changed == 0 {
		return err
	}
	return refreshBasicJob(ctx, tx, order.ID)
}
