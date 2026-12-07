package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/lib/pq"

	"liveops/internal/legacyappmodel"
	"liveops/internal/nodeoperation"
)

func (s *Server) iacAgentBackend() legacyappmodel.IACAgentOperations {
	return legacyappmodel.IACAgentOperations{
		Authorize: s.authorizeIACComponent, Files: s.options.IACFileRules, ModelFiles: s.modelFileTransport(),
		ModelScripts: s.modelScriptTransport(), SendAPIRules: s.platformServer().options.SendAPIRules,
		Scripts: s.options.IACScriptRules, Nodes: s.nativeIACNodes, SaltNodes: s.saltIACNodes,
		QueueFile: s.queueIACFile, QueueSaltFile: s.queueIACSaltFile,
		QueueScript: s.queueIACScript, QueueSaltScript: s.queueIACSaltScript, Observe: s.observeIACBuiltin,
	}
}

func (s *Server) nativeIACNodes(ctx context.Context, tx *sql.Tx, env, app, actor string, names []string) (map[string]legacyappmodel.IACNode, error) {
	return s.registeredIACNodes(ctx, tx, env, app, actor, names, true)
}

func (s *Server) bindIACScriptNodes(ctx context.Context, tx *sql.Tx, env, app, actor string, names []string) (map[string]string, error) {
	nodes, err := s.registeredIACNodes(ctx, tx, env, app, actor, names, false)
	if err != nil || len(nodes) != len(names) {
		return nil, err
	}
	out := make(map[string]string, len(nodes))
	for name, node := range nodes {
		out[name] = node.Binding
	}
	return out, nil
}

func (s *Server) registeredIACNodes(ctx context.Context, tx *sql.Tx, env, app, actor string, names []string, native bool) (map[string]legacyappmodel.IACNode, error) {
	if env != s.legacyProject() || app != s.legacyAppID() {
		return nil, nil
	}
	allowed, err := s.authorizeIACComponent(ctx, tx, actor)
	if err != nil || !allowed {
		return nil, err
	}
	return readRegisteredIACNodes(ctx, tx, env, app, actor, names, native)
}

func readRegisteredIACNodes(ctx context.Context, tx *sql.Tx, env, app, actor string, names []string, native bool) (map[string]legacyappmodel.IACNode, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,name,coalesce(address,''),environment,token_hash FROM nodes WHERE project_id=$1 AND name=ANY($2)
 AND disabled_at IS NULL AND token_hash<>'' AND ($3 OR EXISTS(SELECT 1 FROM memberships WHERE project_id=$1 AND user_id=$4 AND role='admin'))
 AND (NOT $3 OR last_seen>=clock_timestamp()-interval '2 minutes') ORDER BY id FOR SHARE`, env, pq.Array(names), native, actor)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	matched := make(map[string]legacyappmodel.IACNode, len(names))
	for rows.Next() {
		var id, name, address, zone, hash string
		if err := rows.Scan(&id, &name, &address, &zone, &hash); err != nil {
			return nil, err
		}
		if _, duplicate := matched[name]; duplicate || (native && address == "") {
			return nil, nil
		}
		matched[name] = legacyappmodel.IACNode{Address: address, Binding: tokenDigest(strings.Join([]string{env, app, id, name, address, zone, hash}, "\x00"))}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(matched) != len(names) {
		return nil, nil
	}
	return matched, nil
}

func (s *Server) queueIACFile(r *http.Request, tx *sql.Tx, plan legacyappmodel.IACFileHandoff) (map[string]string, error) {
	ctx := r.Context()
	if err := checkOperationRisk(r, tx, plan.Actor, plan.Environment, riskSendFile, plan.App); err != nil {
		var denied *releaseError
		if errors.As(err, &denied) {
			return nil, nil
		}
		return nil, err
	}
	work := iacFileWork(plan)
	targets, err := queueIACBasicJob(ctx, tx, plan.IACAgentBatch, work, "sendfile", "IaC 文件分发", "IaC 文件已核验并登记", plan.SHA256)
	if err != nil {
		return nil, err
	}
	if err := storeStagedIACFile(ctx, tx, plan.ID, plan.SHA256); err != nil {
		return nil, err
	}
	return targets, nil
}

func iacFileWork(plan legacyappmodel.IACFileHandoff) nodeoperation.Work {
	return nodeoperation.Work{Path: plan.Target, User: plan.User, Mode: plan.Mode, OwnerPrimaryGroup: true, Timeout: plan.Timeout}
}

func storeStagedIACFile(ctx context.Context, tx *sql.Tx, id, digest string) error {
	result, err := tx.ExecContext(ctx, `UPDATE liveops_basic_jobs SET payload=src.body,digest=$2,size_bytes=octet_length(src.body)
 FROM (SELECT coalesce(string_agg(contents,''::bytea ORDER BY n),''::bytea) AS body FROM pg_temp.liveops_incoming_parts) src
 WHERE job=$1 AND encode(sha256(src.body),'hex')=$2`, id, digest)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("IaC 文件快照未提交")
	}
	return nil
}

func queueIACBasicJob(ctx context.Context, tx *sql.Tx, plan legacyappmodel.IACAgentBatch, work nodeoperation.Work, kind, name, message, fingerprint string, absoluteDeadline ...time.Time) (map[string]string, error) {
	wire, err := json.Marshal(work)
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO ops_job_t(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,created_by,last_updated_by,created_date,last_updated_date,start_time)
 VALUES($1,$6,$2,$7,'running',$3,$4,0,$5,$5,clock_timestamp(),clock_timestamp(),clock_timestamp())`, plan.ID, plan.App, string(wire), plan.Timeout, plan.Actor, name, kind); err != nil {
		return nil, err
	}
	var deadline any
	if len(absoluteDeadline) != 0 {
		deadline = absoluteDeadline[0]
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO liveops_basic_jobs(job,kind,parameters,requester,fingerprint,deadline)
 VALUES($1,$2,$3,$4,$5,coalesce($7::timestamptz,clock_timestamp()+make_interval(secs=>$6)))`, plan.ID, kind, string(wire), plan.Actor, fingerprint, plan.Timeout, deadline); err != nil {
		return nil, err
	}
	mode := 0
	in := basicJobInput{Type: kind, Timeout: plan.Timeout, Mode: &mode}
	for _, name := range plan.Hosts {
		in.Servers = append(in.Servers, basicServer{HostName: name, Address: plan.Nodes[name].Address})
	}
	if err = insertBasicTargets(ctx, tx, plan.Environment, plan.ID, in); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO ops_job_log_t(id,job_oid,running_log,created_date,created_by)
 VALUES($1,$1,jsonb_build_array(jsonb_build_object('taskType','start','message',$3::text))::text,clock_timestamp(),$2)`, plan.ID, plan.Actor, message); err != nil {
		return nil, err
	}
	return readIACBasicTargets(ctx, tx, plan.ID, len(plan.Hosts))
}

func readIACBasicTargets(ctx context.Context, tx *sql.Tx, job string, count int) (map[string]string, error) {
	rows, err := tx.QueryContext(ctx, "SELECT node_name,id FROM liveops_basic_targets WHERE job=$1", job)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	targets := make(map[string]string, count)
	for rows.Next() {
		var host, id string
		if err = rows.Scan(&host, &id); err != nil {
			return nil, err
		}
		targets[host] = id
	}
	return targets, rows.Err()
}

// The native queue can outlive an account grant or an installed file rule.
// The agent must have both when it claims work and when it fetches the bytes.
func (s *Server) allowIACFileTransfer(ctx context.Context, tx *sql.Tx, a basicNodeIdentity, job string) (bool, error) {
	var owner, registration, binding string
	err := tx.QueryRowContext(ctx, `SELECT payload->>'createdBy',payload->>'fileRegistration',payload->>'fileBinding'
 FROM liveops_deployment_doc WHERE family='iac_job_t' AND id=$1 AND payload->>'project'=$2 AND payload->>'appid'=$3
 AND payload->>'executor'=$4 AND payload->>'status'='running'`, job, a.project, a.app, legacyappmodel.IACFileExecutor).Scan(&owner, &registration, &binding)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil || !s.options.IACFileRules.Admits(a.project, a.app, registration, binding) {
		return false, err
	}
	return s.iacGrantAtHandoff(ctx, tx, a, owner)
}

func (s *Server) authorizeIACComponent(ctx context.Context, tx *sql.Tx, actor string) (bool, error) {
	return s.authorizeIACRoute(ctx, tx, actor, legacyappmodel.IACJobPrefix+"/create")
}

func (s *Server) authorizeIACRoute(ctx context.Context, tx *sql.Tx, actor, route string) (bool, error) {
	allowed, err := s.authorizeDeploymentAction(ctx, tx, actor, route, true)
	if err != nil || !allowed {
		return false, err
	}
	err = tx.QueryRowContext(ctx, "SELECT NOT EXISTS(SELECT 1 FROM liveops_environment_bindings WHERE env=$1 AND NOT enabled)", s.legacyProject()).Scan(&allowed)
	return allowed, err
}
