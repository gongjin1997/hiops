package platform

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"liveops/internal/legacyappmodel"
	"liveops/internal/legacyobject"
	"liveops/internal/legacysystem"
	"liveops/internal/nodeoperation"
)

const modelFileFingerprintPrefix = "model-send-file-v1/"
const stackConfigFileFingerprintPrefix = "stack-config-file-v1/"

const stackConfigFileAction = legacyappmodel.StackStatusDeployPath

func (s *Server) modelFileTransport() legacyappmodel.ModelFileTransport {
	return legacyappmodel.ModelFileTransport{
		Bind: s.bindModelFileNodes, Queue: s.queueModelFile, Observe: s.observeModelFile,
		Cancel: s.cancelModelFile, Approve: s.approveModelFile,
	}
}

func modelFileAction(action string) bool {
	switch action {
	case legacyappmodel.DeployPrefix + "/deployApp",
		legacyappmodel.GroupPrefix + "/deploy",
		legacyappmodel.IACJobPrefix + "/template/deploy",
		legacyappmodel.ResourceStackPrefix + "/initToenv",
		legacyappmodel.ResourceStackPrefix + "/modifyStatckStatus",
		legacyappmodel.ResourceStackPrefix + "/modifyTaskStatusByInitToEnv",
		legacyappmodel.ResourceStackPrefix + "/v2.0/createService",
		legacyappmodel.OrderPath,
		engineeringServiceAPI + "/retry",
		engineeringServiceAPI + "/retry/batch",
		engineeringServiceAPI + "/dialingstart",
		engineeringServiceAPI + "/dialingtest",
		engineeringServiceAPI + "/dialingtest/all",
		stackConfigFileAction:
		return true
	}
	for _, stage := range []string{"deploy", "start", "test"} {
		for _, kind := range []string{"single", "batch"} {
			if action == engineeringAPI+"/start/"+stage+"/"+kind {
				return true
			}
		}
	}
	return false
}

func (s *Server) modelFileScope(env string) *Server {
	if s.legacyProject() == env {
		return s
	}
	return &Server{DB: s.DB, options: s.environmentOptions(env), legacyRoot: s.platformServer()}
}

func (s *Server) allowedModelFileAction(ctx context.Context, tx *sql.Tx, env, app, actor, action string) (bool, error) {
	if env != s.legacyProject() || app != s.legacyAppID() || actor == "" || !modelFileAction(action) {
		return false, nil
	}
	allowed, err := s.authorizeIACRoute(ctx, tx, actor, action)
	if err != nil || !allowed {
		return false, err
	}
	return s.authorizeIACComponent(ctx, tx, actor)
}

func (s *Server) bindModelFileNodes(ctx context.Context, tx *sql.Tx, env, app, actor, action string, hosts []string) (map[string]legacyappmodel.IACNode, error) {
	if action == stackConfigFileAction && len(hosts) != 1 {
		return nil, nil
	}
	allowed, err := s.allowedModelFileAction(ctx, tx, env, app, actor, action)
	if err != nil || !allowed {
		return nil, err
	}
	_, _, merged, err := s.resolveModelFileNodes(ctx, tx, env, app, actor, action != stackConfigFileAction, hosts)
	return merged, err
}

func (s *Server) resolveModelFileNodes(ctx context.Context, tx *sql.Tx, env, app, actor string, allowSalt bool, hosts []string) (native, salt, merged map[string]legacyappmodel.IACNode, err error) {
	native, err = readRegisteredIACNodes(ctx, tx, env, app, actor, hosts, true)
	if err != nil {
		return nil, nil, nil, err
	}
	if len(native) == len(hosts) {
		return native, nil, native, nil
	}
	if !allowSalt {
		return nil, nil, nil, nil
	}
	merged = make(map[string]legacyappmodel.IACNode, len(hosts))
	native = make(map[string]legacyappmodel.IACNode, len(hosts))
	salt = make(map[string]legacyappmodel.IACNode, len(hosts))
	for _, host := range hosts {
		one, e := readRegisteredIACNodes(ctx, tx, env, app, actor, []string{host}, true)
		if e != nil {
			return nil, nil, nil, e
		}
		if len(one) == 1 {
			native[host] = one[host]
			merged[host] = one[host]
			continue
		}
		sOne, e := s.saltIACNodes(ctx, tx, env, app, actor, []string{host})
		if e != nil {
			return nil, nil, nil, e
		}
		if len(sOne) != 1 {
			return nil, nil, nil, nil
		}
		salt[host] = sOne[host]
		merged[host] = sOne[host]
	}
	return native, salt, merged, nil
}

func (s *Server) approveModelFile(r *http.Request, tx *sql.Tx, env, app, actor string) (string, error) {
	if env != s.legacyProject() || app != s.legacyAppID() || actor == "" {
		return "", legacyappmodel.IACScriptRejection("原请求与模型文件审批范围不符")
	}
	if r == nil {
		enabled, err := readRiskPolicy(context.Background(), tx, env, riskSendFile)
		if err != nil || !enabled {
			return "", err
		}
		return "", legacyappmodel.IACScriptRejection("模型文件分发需要原请求中的风控批准")
	}
	if r.Header.Get("userid") != actor || r.PathValue("project") != env {
		return "", legacyappmodel.IACScriptRejection("原请求与模型文件审批范围不符")
	}
	id, err := consumeOperationRisk(r, tx, actor, env, riskSendFile, app)
	var denied *releaseError
	if errors.As(err, &denied) {
		return "", legacyappmodel.IACScriptRejection(denied.message)
	}
	return id, err
}

func modelFileRiskAllowed(ctx context.Context, tx *sql.Tx, order legacyappmodel.ModelFileOrder) (bool, error) {
	enabled, err := readRiskPolicy(ctx, tx, order.Environment, riskSendFile)
	if err != nil || !enabled {
		return !enabled, err
	}
	if order.RiskApproval == "" {
		return false, nil
	}
	var matched bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_operation_risk_orders
 WHERE id=$1 AND project_id=$2 AND requester=$3 AND operation=$4 AND resource=$5 AND status='approved'
 AND consumed_at IS NOT NULL AND consumed_at<expires_at)`, order.RiskApproval, order.Environment, order.Actor, riskSendFile, order.App).Scan(&matched)
	return matched, err
}

func validModelFileOrder(order legacyappmodel.ModelFileOrder) bool {
	id, ok := strings.CutPrefix(order.ID, legacyappmodel.ModelFileTransportPrefix)
	raw, err := hex.DecodeString(id)
	if !ok || err != nil || len(raw) != 16 || strings.ToLower(id) != id || order.Deadline.IsZero() ||
		order.Timeout < 1 || order.Timeout > 604800 || len(order.Hosts) == 0 || len(order.Hosts) != len(order.Nodes) {
		return false
	}
	origin := order.StackConfig
	if origin == nil {
		return order.Action != stackConfigFileAction && order.ModelJob != "" && order.ModelTask != ""
	}
	directory := strings.TrimRight(origin.WorkPath, "/")
	node := order.Nodes[origin.Host]
	return order.Action == stackConfigFileAction && order.ModelJob == "" && order.ModelTask == "" &&
		!order.Dictionary && !order.Global && !order.ProtectedDefaults && len(order.Hosts) == 1 && order.Hosts[0] == origin.Host &&
		origin.Host != "" && origin.Address != "" && node.Address == origin.Address && node.Binding != "" &&
		origin.StackID != "" && origin.GroupID != "" && origin.LogID != "" && origin.ConfigID != "" && origin.Command != "" &&
		origin.Revision >= 0 && origin.Size >= 0 && origin.Size <= legacysystem.MaxAppConfigBytes &&
		(origin.RunUser == "" || origin.RunUser == order.User) && order.User != "" &&
		!strings.HasPrefix(origin.WorkPath, "//") &&
		(directory != "" && nodeoperation.ValidPath(directory) || directory == "" && strings.HasPrefix(origin.WorkPath, "/")) &&
		nodeoperation.ValidPath(order.Target) && strings.HasPrefix(order.Target, directory+"/")
}

func modelFileFingerprint(order legacyappmodel.ModelFileOrder) (string, []byte, error) {
	order.Deadline = order.Deadline.UTC()
	raw, err := json.Marshal(order)
	if err != nil {
		return "", nil, err
	}
	sum := sha256.Sum256(raw)
	prefix := modelFileFingerprintPrefix
	if order.StackConfig != nil {
		prefix = stackConfigFileFingerprintPrefix
	}
	return prefix + hex.EncodeToString(sum[:]), raw, nil
}

func (s *Server) verifyModelFile(ctx context.Context, tx *sql.Tx, order legacyappmodel.ModelFileOrder) (bool, error) {
	if !s.platformServer().options.IACFileRules.AdmitsModelFile(order) {
		return false, nil
	}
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
	return modelFileRiskAllowed(ctx, tx, order)
}

func (s *Server) queueModelFile(ctx context.Context, tx *sql.Tx, order legacyappmodel.ModelFileOrder) (map[string]string, error) {
	denied := legacyappmodel.IACScriptRejection("模型文件登记、审批、节点或部署授权已无效")
	if !validModelFileOrder(order) || !time.Now().Before(order.Deadline) {
		return nil, denied
	}
	allowed, err := s.verifyModelFile(ctx, tx, order)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, denied
	}
	_, saltNodes, current, err := s.resolveModelFileNodes(ctx, tx, order.Environment, order.App, order.Actor, order.StackConfig == nil, order.Hosts)
	if err != nil {
		return nil, err
	}
	if !maps.Equal(current, order.Nodes) {
		return nil, denied
	}
	fingerprint, raw, err := modelFileFingerprint(order)
	if err != nil {
		return nil, err
	}
	owned, err := modelFileJob(ctx, tx, order, fingerprint, true)
	if err != nil {
		return nil, err
	}
	if owned {
		return readIACBasicTargets(ctx, tx, order.ID, len(order.Hosts))
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM ops_job_t WHERE job_oid=$1)", order.ID).Scan(&exists); err != nil {
		return nil, err
	}
	if exists {
		return nil, denied
	}
	name, message := "模型文件分发", "已核验模型登记文件，等待节点领取"
	var sealed []byte
	if order.StackConfig != nil {
		sealed, err = sealStackConfigSnapshot(ctx, tx, order, fingerprint, s.options.Delivery.CredentialKey)
		if err != nil {
			return nil, err
		}
		name, message = "堆栈配置文件投递", "已核验登记的配置版本，等待节点领取"
	}
	var targets map[string]string
	if len(saltNodes) > 0 {
		work := iacFileWork(order.IACFileHandoff)
		if !legacysystem.ValidSaltFileAttributes(legacysystem.SaltFileAttributes{
			Owner: work.User, Mode: fmt.Sprintf("%04o", work.Mode),
		}) {
			return nil, denied
		}
		wire, err := json.Marshal(work)
		if err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO ops_job_t(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,created_by,last_updated_by,created_date,last_updated_date,start_time)
 VALUES($1,$6,$2,'sendfile','running',$3,$4,0,$5,$5,clock_timestamp(),clock_timestamp(),clock_timestamp())`, order.ID, order.App, string(wire), order.Timeout, order.Actor, name); err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO liveops_basic_jobs(job,kind,parameters,requester,fingerprint,deadline)
 VALUES($1,'sendfile',$2,$3,$4,$5)`, order.ID, string(wire), order.Actor, fingerprint, order.Deadline); err != nil {
			return nil, err
		}
		if err = storeStagedIACFile(ctx, tx, order.ID, order.SHA256); err != nil {
			return nil, err
		}
		mode := 0
		in := basicJobInput{Type: "sendfile", Timeout: order.Timeout, Mode: &mode}
		for _, host := range order.Hosts {
			in.Servers = append(in.Servers, basicServer{HostName: host, Address: order.Nodes[host].Address})
		}
		resolved, err := resolveBasicNativeTargets(ctx, tx, order.Environment, in.Servers, true)
		if err != nil {
			return nil, denied
		}
		if err = s.resolveBasicSaltTargets(ctx, tx, order.Actor, order.ID, work, resolved); err != nil {
			var invalid *releaseError
			if errors.As(err, &invalid) {
				return nil, denied
			}
			return nil, err
		}
		if err = insertResolvedBasicTargets(ctx, tx, order.ID, "sendfile", in, resolved); err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO ops_job_log_t(id,job_oid,running_log,created_date,created_by)
 VALUES($1,$1,jsonb_build_array(jsonb_build_object('taskType','start','message',$3::text))::text,clock_timestamp(),$2)`, order.ID, order.Actor, message); err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE liveops_basic_jobs SET parameters=parameters||jsonb_build_object('modelFile',$2::jsonb)
 WHERE job=$1`, order.ID, string(raw)); err != nil {
			return nil, err
		}
		targets, err = readIACBasicTargets(ctx, tx, order.ID, len(order.Hosts))
		if err != nil || len(targets) != len(order.Hosts) {
			return nil, denied
		}
		return targets, nil
	}
	targets, err = queueIACBasicJob(ctx, tx, order.IACAgentBatch, iacFileWork(order.IACFileHandoff), "sendfile",
		name, message, fingerprint, order.Deadline)
	if err != nil {
		var invalid *releaseError
		if errors.As(err, &invalid) && invalid.status == http.StatusUnprocessableEntity {
			return nil, denied
		}
		return nil, err
	}
	if len(targets) != len(order.Hosts) {
		return nil, denied
	}
	if _, err = tx.ExecContext(ctx, `UPDATE liveops_basic_jobs SET parameters=parameters||jsonb_build_object('modelFile',$2::jsonb)
 WHERE job=$1`, order.ID, string(raw)); err != nil {
		return nil, err
	}
	if order.StackConfig != nil {
		_, err = tx.ExecContext(ctx, "UPDATE liveops_basic_jobs SET payload=$2,digest=$3,size_bytes=$4 WHERE job=$1", order.ID, sealed, order.SHA256, order.StackConfig.Size)
	} else {
		err = storeStagedIACFile(ctx, tx, order.ID, order.SHA256)
	}
	if err != nil {
		return nil, err
	}
	return targets, nil
}

func modelFileJob(ctx context.Context, tx *sql.Tx, order legacyappmodel.ModelFileOrder, fp string, lock bool) (bool, error) {
	query := `SELECT true FROM liveops_basic_jobs j JOIN ops_job_t o ON o.job_oid=j.job
 WHERE j.job=$1 AND j.fingerprint=$2 AND j.requester=$3 AND o.appid=$4 AND j.kind='sendfile'
 AND j.parameters#>>'{modelFile,Environment}'=$5 AND j.parameters#>>'{modelFile,ModelJob}'=$6
 AND j.parameters#>>'{modelFile,ModelTask}'=$7`
	if lock {
		query += " FOR UPDATE OF j"
	}
	var owned bool
	err := tx.QueryRowContext(ctx, query, order.ID, fp, order.Actor, order.App, order.Environment, order.ModelJob, order.ModelTask).Scan(&owned)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return owned, err
}

func (s *Server) observeModelFile(ctx context.Context, tx *sql.Tx, order legacyappmodel.ModelFileOrder, leases map[string]string) (map[string]legacyappmodel.ModelFileObservation, error) {
	denied := legacyappmodel.IACScriptRejection("模型文件回执归属或租约不符")
	if !validModelFileOrder(order) || order.Environment != s.legacyProject() || order.App != s.legacyAppID() || len(leases) != len(order.Hosts) {
		return nil, denied
	}
	allowed, err := s.verifyModelFile(ctx, tx, order)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, legacyappmodel.IACScriptRejection("模型文件登记、审批或部署授权已无效")
	}
	fp, _, err := modelFileFingerprint(order)
	if err != nil {
		return nil, err
	}
	owned, err := modelFileJob(ctx, tx, order, fp, false)
	if err != nil {
		return nil, err
	}
	if !owned {
		return nil, denied
	}
	rows, err := tx.QueryContext(ctx, `SELECT t.id,t.node_name,t.status,t.receipt,t.finished_at,t.transport,coalesce(t.node_id,''),t.address,t.environment,coalesce(t.credential_hash,''),
 EXISTS(SELECT 1 FROM nodes n WHERE n.id=t.node_id AND n.project_id=$2 AND n.name=t.node_name AND n.address=t.address
 AND n.environment=t.environment AND n.token_hash=t.credential_hash AND n.disabled_at IS NULL)
 FROM liveops_basic_targets t WHERE t.job=$1`, order.ID, order.Environment)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type fileRow struct {
		id, host, status, transport string
		node                        basicNodeIdentity
		receipt                     []byte
		finished                    sql.NullTime
		current                     bool
	}
	var scanned []fileRow
	for rows.Next() {
		var r fileRow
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
	output := make(map[string]legacyappmodel.ModelFileObservation, len(leases))
	for _, r := range scanned {
		id, host, status, transport, node, receipt, finished, current := r.id, r.host, r.status, r.transport, r.node, r.receipt, r.finished, r.current
		node.project, node.app, node.name = order.Environment, order.App, host
		if transport == "salt" {
			saltFound, e := s.saltIACNodes(ctx, tx, order.Environment, order.App, order.Actor, []string{host})
			if e != nil {
				return nil, e
			}
			expected, ok := order.Nodes[host]
			if id == "" || leases[host] != id || !ok || expected.Address != node.address {
				return nil, denied
			}
			current = len(saltFound) == 1 && saltFound[host] == expected
		} else {
			if id == "" || leases[host] != id || !modelFileNodeMatches(order, node) {
				return nil, denied
			}
		}
		observed := legacyappmodel.ModelFileObservation{State: status}
		switch {
		case finished.Valid && !finished.Time.Before(order.Deadline),
			(status == "queued" || status == "running") && !time.Now().Before(order.Deadline):
			observed.State = "timeout"
		case !current:
			observed.State = "fail"
		case status == "success":
			var out nodeoperation.Result
			if json.Unmarshal(receipt, &out) == nil {
				observed.Receipt = legacyappmodel.MatchIACFileReceipt(out, order.Target, order.User, order.SHA256, fmt.Sprintf("%04o", order.Mode))
			}
			if observed.Receipt == nil || !finished.Valid {
				observed.State = "fail"
				observed.Receipt = nil
			}
		}
		output[host] = observed
	}
	if len(output) != len(leases) {
		return nil, denied
	}
	return output, nil
}

func (s *Server) cancelModelFile(ctx context.Context, tx *sql.Tx, order legacyappmodel.ModelFileOrder) error {
	if !validModelFileOrder(order) || order.Environment != s.legacyProject() || order.App != s.legacyAppID() {
		return legacyappmodel.IACScriptRejection("模型文件取消范围无效")
	}
	fp, _, err := modelFileFingerprint(order)
	if err != nil {
		return err
	}
	owned, err := modelFileJob(ctx, tx, order, fp, true)
	if err != nil || !owned {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE liveops_basic_targets SET status='canceled',finished_at=clock_timestamp()
 WHERE job=$1 AND status IN ('queued','running')`, order.ID)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil || changed == 0 {
		return err
	}
	return refreshBasicJob(ctx, tx, order.ID)
}

func modelFileNodeMatches(order legacyappmodel.ModelFileOrder, node basicNodeIdentity) bool {
	expected, ok := order.Nodes[node.name]
	return ok && expected.Address == node.address && expected.Binding == tokenDigest(strings.Join(
		[]string{node.project, node.app, node.id, node.name, node.address, node.env, node.hash}, "\x00"))
}

func isModelFileTransport(job, fp string) bool {
	return strings.HasPrefix(job, legacyappmodel.ModelFileTransportPrefix) || hasModelFileFingerprint(fp)
}

func hasModelFileFingerprint(fp string) bool {
	return strings.HasPrefix(fp, modelFileFingerprintPrefix) || strings.HasPrefix(fp, stackConfigFileFingerprintPrefix)
}

func publicStackConfigResult(fingerprint string, out nodeoperation.Result) nodeoperation.Result {
	if !out.Success && strings.HasPrefix(fingerprint, stackConfigFileFingerprintPrefix) {
		return nodeoperation.Result{Message: "节点未确认堆栈配置文件落地"}
	}
	return out
}

func readModelFileOrder(ctx context.Context, tx *sql.Tx, node basicNodeIdentity, job, fp, kind string) (legacyappmodel.ModelFileOrder, bool, error) {
	var order legacyappmodel.ModelFileOrder
	if kind != "sendfile" || !strings.HasPrefix(job, legacyappmodel.ModelFileTransportPrefix) || !hasModelFileFingerprint(fp) {
		return order, false, nil
	}
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT j.parameters->'modelFile' FROM liveops_basic_jobs j JOIN ops_job_t o ON o.job_oid=j.job
 WHERE j.job=$1 AND j.fingerprint=$2 AND o.appid=$3 AND j.kind='sendfile' AND j.deadline>clock_timestamp()
 AND j.requester=j.parameters#>>'{modelFile,Actor}' AND j.digest=j.parameters#>>'{modelFile,SHA256}' AND j.payload IS NOT NULL`, job, fp, node.app).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return order, false, nil
	}
	if err != nil {
		return order, false, err
	}
	if json.Unmarshal(raw, &order) != nil || !validModelFileOrder(order) || order.ID != job || order.Environment != node.project || order.App != node.app || !modelFileNodeMatches(order, node) {
		return order, false, nil
	}
	actual, _, err := modelFileFingerprint(order)
	return order, err == nil && actual == fp, err
}

func (s *Server) allowModelFileHandoff(ctx context.Context, tx *sql.Tx, node basicNodeIdentity, job, fp, kind, target string, observation bool) (legacyappmodel.ModelFileOrder, bool, bool, error) {
	order, match, err := readModelFileOrder(ctx, tx, node, job, fp, kind)
	if err != nil || !match {
		return order, false, false, err
	}
	// A worker or membership edit may hold one of these locks while waiting on the queue.
	// An agent returns a retryable result instead of waiting in the reverse lock order.
	ok, err := tryStackStatusWriteLock(ctx, tx)
	if err != nil || !ok {
		return order, false, !ok, err
	}
	err = tx.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock(hashtextextended($1,0))", "liveops:release:project:"+node.project).Scan(&ok)
	if err != nil || !ok {
		return order, false, !ok, err
	}
	scope := s.modelFileScope(node.project)
	ok, err = scope.verifyModelFile(ctx, tx, order)
	if err != nil || !ok {
		return order, false, false, err
	}
	if order.StackConfig != nil {
		allowed, busy, err := legacyappmodel.StackConfigClaimAllowed(ctx, tx, order, node.name, target, scope.options.Delivery.CredentialKey)
		return order, allowed, busy, err
	}
	allowed, busy, err := legacyappmodel.ModelFileClaimAllowed(ctx, tx, order, node.name, target, scope.options.AppDeploy, scope.options.Delivery.CredentialKey, observation)
	return order, allowed, busy, err
}

// The configuration center verifies the selected revision under a lock and
// keeps its original ciphertext. The queue stores a fresh seal bound to this
// particular transfer so another job cannot substitute the same source bytes.
func sealStackConfigSnapshot(ctx context.Context, tx *sql.Tx, order legacyappmodel.ModelFileOrder, fingerprint, credentialKey string) ([]byte, error) {
	origin := order.StackConfig
	denied := legacyappmodel.IACScriptRejection("堆栈配置修订、长度或摘要与已受理配置不符")
	var ciphertext []byte
	err := tx.QueryRowContext(ctx, `SELECT r.contents FROM liveops_config_revision r
 JOIN liveops_config_file f ON f.id=r.file_id AND f.current_version=r.revision
 WHERE f.id=$1 AND f.appid=$2 AND r.revision=$3 AND octet_length(r.contents)<=$4
 FOR SHARE OF f,r`, origin.ConfigID, order.App, origin.Revision, legacysystem.MaxAppConfigBytes+64).Scan(&ciphertext)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, denied
	}
	if err != nil {
		return nil, err
	}
	clear, err := legacyobject.OpenCredential(credentialKey, "config/"+origin.ConfigID, ciphertext)
	if err != nil || !verifyStackConfigBytes(order, clear) {
		return nil, denied
	}
	sealed, err := legacyobject.SealCredential(credentialKey, stackConfigSnapshotOwner(order, fingerprint), clear)
	if err != nil {
		return nil, legacyappmodel.IACScriptRejection("无法保护已受理的堆栈配置修订")
	}
	return sealed, nil
}

func stackConfigSnapshotOwner(order legacyappmodel.ModelFileOrder, fingerprint string) string {
	return strings.Join([]string{"stack-config-snapshot-v1", order.Environment, order.App, order.ID, fingerprint}, "\x00")
}

func verifyStackConfigBytes(order legacyappmodel.ModelFileOrder, clear string) bool {
	if int64(len(clear)) != order.StackConfig.Size {
		return false
	}
	sum := sha256.Sum256([]byte(clear))
	return hex.EncodeToString(sum[:]) == order.SHA256
}

func openStackConfigSnapshot(ctx context.Context, tx *sql.Tx, order legacyappmodel.ModelFileOrder, fingerprint, credentialKey string) (string, error) {
	var sealed []byte
	// Protect the historical revision while checking the queue seal. A new
	// current version does not replace the version frozen at acceptance.
	err := tx.QueryRowContext(ctx, `SELECT j.payload FROM liveops_basic_jobs j
 JOIN liveops_config_file f ON f.id=$2 AND f.appid=$3
 JOIN liveops_config_revision r ON r.file_id=f.id AND r.revision=$4
 WHERE j.job=$1 AND j.deadline>clock_timestamp() AND j.payload IS NOT NULL AND octet_length(j.payload)<=$5
 FOR SHARE OF f,r`, order.ID, order.StackConfig.ConfigID, order.App, order.StackConfig.Revision, legacysystem.MaxAppConfigBytes+64).Scan(&sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return "", releaseConflict("堆栈配置快照已关闭")
	}
	if err != nil {
		return "", err
	}
	clear, err := legacyobject.OpenCredential(credentialKey, stackConfigSnapshotOwner(order, fingerprint), sealed)
	if err != nil || !verifyStackConfigBytes(order, clear) {
		return "", releaseConflict("堆栈配置快照无法核验")
	}
	return clear, nil
}

func modelFileDownloadStarted(receipt []byte) bool {
	var marker struct {
		DownloadedAllowed bool `json:"downloadAllowed"`
	}
	return json.Unmarshal(receipt, &marker) == nil && marker.DownloadedAllowed
}

func (s *Server) sendModelFile(w http.ResponseWriter, r *http.Request, tx *sql.Tx, node basicNodeIdentity, claim basicClaim) {
	ctx := r.Context()
	order, allowed, busy, err := s.allowModelFileHandoff(ctx, tx, node, claim.job, claim.fingerprint, claim.kind, claim.id, false)
	if err != nil {
		internalError(w, err)
		return
	}
	if busy {
		fail(w, http.StatusServiceUnavailable, "模型文件下载暂缓")
		return
	}
	if !allowed || !time.Now().Before(claim.deadline) || !modelFileClaimMatches(claim, order) {
		fail(w, http.StatusForbidden, "模型文件授权、登记或有效期已变更")
		return
	}
	var stackConfig string
	if order.StackConfig != nil {
		key := s.modelFileScope(node.project).options.Delivery.CredentialKey
		stackConfig, err = openStackConfigSnapshot(ctx, tx, order, claim.fingerprint, key)
		if err != nil {
			respondReleaseError(w, err)
			return
		}
		if !time.Now().Before(claim.deadline) || ctx.Err() != nil {
			fail(w, http.StatusConflict, "堆栈配置快照已过有效期")
			return
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE liveops_basic_targets SET receipt='{"downloadAllowed":true}' WHERE id=$1 AND status='running'`, claim.id); err != nil {
		internalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		internalError(w, err)
		return
	}

	// The authorization check happens before reading each bounded chunk.
	// No graph, grant, or queue lock is held while writing to the node.
	ctx, cancel := context.WithDeadline(ctx, claim.deadline)
	defer cancel()
	r = r.WithContext(ctx)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(claim.size, 10))
	w.Header().Set("Cache-Control", "no-store")
	if order.StackConfig != nil {
		// A configuration is smaller than one transport chunk. Confirm the
		// ciphertext under the lease before marking it eligible for a receipt.
		if ctx.Err() != nil {
			w.Header().Del("Content-Length")
			fail(w, http.StatusConflict, "堆栈配置快照已过有效期")
			return
		}
		_, _ = io.WriteString(w, stackConfig)
		return
	}
	for offset := int64(0); offset < claim.size; offset += modelFileChunkSize {
		chunk, err := s.readModelFileChunk(r, claim, offset)
		if err != nil {
			if offset == 0 {
				w.Header().Del("Content-Length")
				respondReleaseError(w, err)
			}
			return
		}
		if _, err := w.Write(chunk); err != nil {
			return
		}
	}
}

const modelFileChunkSize = 8 << 20

func modelFileClaimMatches(claim basicClaim, order legacyappmodel.ModelFileOrder) bool {
	if claim.digest != order.SHA256 || claim.pathname != order.Target || claim.fileUser != order.User || !claim.requiresOwner {
		return false
	}
	if order.StackConfig == nil {
		return true
	}
	mode, err := strconv.ParseUint(claim.fileMode, 10, 32)
	return err == nil && uint32(mode) == order.Mode && order.StackConfig.Size == claim.size
}

func (s *Server) readModelFileChunk(r *http.Request, original basicClaim, offset int64) ([]byte, error) {
	tx, node, err := s.basicAgentTx(r)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	claim, err := loadBasicClaim(r, tx, node)
	if err != nil {
		return nil, err
	}
	if claim.job != original.job || claim.fingerprint != original.fingerprint || claim.status != "running" ||
		claim.digest != original.digest || claim.size != original.size || !claim.deadline.Equal(original.deadline) {
		return nil, releaseConflict("模型文件待下载租约已变更")
	}
	ctx := r.Context()
	order, allowed, busy, err := s.allowModelFileHandoff(ctx, tx, node, claim.job, claim.fingerprint, claim.kind, claim.id, false)
	if err != nil {
		return nil, err
	}
	if busy {
		return nil, &releaseError{http.StatusServiceUnavailable, "模型文件下载暂缓"}
	}
	if !allowed || !modelFileClaimMatches(claim, order) {
		return nil, &releaseError{http.StatusForbidden, "模型文件授权、登记或有效期已变更"}
	}
	if order.StackConfig != nil {
		return nil, releaseConflict("堆栈配置快照须使用单块下载")
	}
	var chunk []byte
	err = tx.QueryRowContext(ctx, `SELECT substring(payload FROM $2::integer FOR $3::integer) FROM liveops_basic_jobs
 WHERE job=$1 AND deadline>clock_timestamp() AND payload IS NOT NULL`, claim.job, offset+1, modelFileChunkSize).Scan(&chunk)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, releaseConflict("模型文件快照已关闭")
	}
	return chunk, err
}

func readModelFileReceipt(w http.ResponseWriter, r *http.Request, out *nodeoperation.Result) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 512<<10))
	if err == nil && utf8.Valid(raw) {
		fields, fieldsErr := iacReceiptFields(raw, "success", "message", "sha256", "fileUser", "fileMode", "ownerPrimaryGroup")
		if fieldsErr == nil && (string(fields["success"]) == "true" || string(fields["success"]) == "false") &&
			iacJSONString(fields["message"]) && json.Unmarshal(raw, out) == nil {
			return true
		}
	}
	fail(w, http.StatusBadRequest, "模型文件回执字段重复、缺失或无效")
	return false
}
