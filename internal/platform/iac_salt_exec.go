package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"liveops/internal/legacyappmodel"
	"liveops/internal/legacysystem"
	"liveops/internal/nodeoperation"
)

func (s *Server) saltIACNodes(ctx context.Context, tx *sql.Tx, env, app, actor string, names []string) (map[string]legacyappmodel.IACNode, error) {
	if env != s.legacyProject() || app != s.legacyAppID() {
		return nil, nil
	}
	allowed, err := s.authorizeIACComponent(ctx, tx, actor)
	if err != nil || !allowed {
		return nil, err
	}
	saltAllowed, err := s.authorizeIACRoute(ctx, tx, actor, originalSaltAPI)
	if err != nil || !saltAllowed {
		return nil, err
	}
	var control string
	if err := tx.QueryRowContext(ctx, `SELECT n.nspname FROM pg_catalog.pg_class c
 JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE c.oid='nodes'::pg_catalog.regclass`).Scan(&control); err != nil {
		return nil, err
	}
	matched := make(map[string]legacyappmodel.IACNode, len(names))
	for _, name := range names {
		if !validSaltSelector(name) {
			return nil, nil
		}
		found, err := legacysystem.SaltTargets(ctx, tx, control, env, app, name)
		if errors.Is(err, legacysystem.ErrSaltTargetAmbiguous) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if len(found) != 1 || found[0].Name != name {
			return nil, nil
		}
		t := found[0]
		matched[name] = legacyappmodel.IACNode{
			Address: t.IP,
			Binding: tokenDigest(strings.Join([]string{"salt", env, app, t.AssetID, t.Name, t.IP, t.Grant, strconv.FormatInt(t.Master.ID, 10), strconv.FormatInt(t.Master.Revision, 10), t.Minion}, "\x00")),
		}
	}
	return matched, nil
}

func (s *Server) queueIACSaltScript(r *http.Request, tx *sql.Tx, plan legacyappmodel.IACScriptHandoff) (map[string]string, error) {
	ctx := r.Context()
	policy, err := nativeScriptPolicy(r, tx, plan.Environment, &plan.Content)
	if err == nil {
		err = checkOperationRisk(r, tx, plan.Actor, plan.Environment, riskRunScript, plan.App)
	}
	if err != nil {
		var rejected *releaseError
		if errors.As(err, &rejected) {
			return nil, legacyappmodel.IACScriptRejection(rejected.message)
		}
		return nil, err
	}
	work := nodeoperation.Work{
		User: plan.Rule.User, ScriptDigest: plan.Rule.Digest, ScriptType: plan.Rule.Type, Timeout: plan.Timeout,
		IACScript: &nodeoperation.IACScriptWork{EnvironmentID: plan.Environment},
	}
	wire, err := json.Marshal(work)
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO ops_job_t(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,created_by,last_updated_by,created_date,last_updated_date,start_time)
 VALUES($1,'IaC Salt 脚本',$2,'runscript','running',$3,$4,0,$5,$5,clock_timestamp(),clock_timestamp(),clock_timestamp())`,
		plan.ID, plan.App, string(wire), plan.Timeout, plan.Actor); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO liveops_basic_jobs(job,kind,parameters,payload,size_bytes,digest,requester,fingerprint,deadline)
 VALUES($1,'runscript',$2,$3,$4,$5,$6,$7,clock_timestamp()+make_interval(secs=>$8))`,
		plan.ID, string(wire), []byte(plan.Content), len(plan.Content), plan.Rule.Digest, plan.Actor, policy, plan.Timeout); err != nil {
		return nil, err
	}
	mode := 0
	in := basicJobInput{Type: "runscript", Timeout: plan.Timeout, Mode: &mode}
	targets := make([]basicTargetPlan, 0, len(plan.Hosts))
	for _, host := range plan.Hosts {
		srv := basicServer{HostName: host, Address: plan.Nodes[host].Address}
		in.Servers = append(in.Servers, srv)
		targets = append(targets, basicTargetPlan{server: srv, transport: "salt", environment: plan.Environment})
	}
	if err = s.resolveBasicSaltOps(ctx, tx, plan.Actor, "runscript", work, targets); err != nil {
		var rejected *releaseError
		if errors.As(err, &rejected) {
			return nil, legacyappmodel.IACScriptRejection(rejected.message)
		}
		return nil, err
	}
	if err = insertResolvedBasicTargets(ctx, tx, plan.ID, "runscript", in, targets); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO ops_job_log_t(id,job_oid,running_log,created_date,created_by)
 VALUES($1,$1,jsonb_build_array(jsonb_build_object('taskType','start','message','Salt IaC 脚本已核验并登记'))::text,clock_timestamp(),$2)`, plan.ID, plan.Actor); err != nil {
		return nil, err
	}
	return readIACBasicTargets(ctx, tx, plan.ID, len(plan.Hosts))
}

func (s *Server) queueIACSaltFile(r *http.Request, tx *sql.Tx, plan legacyappmodel.IACFileHandoff) (map[string]string, error) {
	ctx := r.Context()
	if err := checkOperationRisk(r, tx, plan.Actor, plan.Environment, riskSendFile, plan.App); err != nil {
		var denied *releaseError
		if errors.As(err, &denied) {
			return nil, nil
		}
		return nil, err
	}
	work := iacFileWork(plan)
	if !legacysystem.ValidSaltFileAttributes(legacysystem.SaltFileAttributes{
		Owner: work.User, Mode: fmt.Sprintf("%04o", work.Mode),
	}) {
		return nil, nil
	}
	wire, err := json.Marshal(work)
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO ops_job_t(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,created_by,last_updated_by,created_date,last_updated_date,start_time)
 VALUES($1,'IaC Salt 文件分发',$2,'sendfile','running',$3,$4,0,$5,$5,clock_timestamp(),clock_timestamp(),clock_timestamp())`,
		plan.ID, plan.App, string(wire), plan.Timeout, plan.Actor); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO liveops_basic_jobs(job,kind,parameters,requester,fingerprint,deadline)
 VALUES($1,'sendfile',$2,$3,$4,clock_timestamp()+make_interval(secs=>$5))`,
		plan.ID, string(wire), plan.Actor, plan.SHA256, plan.Timeout); err != nil {
		return nil, err
	}
	if err := storeStagedIACFile(ctx, tx, plan.ID, plan.SHA256); err != nil {
		return nil, err
	}
	mode := 0
	in := basicJobInput{Type: "sendfile", Timeout: plan.Timeout, Mode: &mode}
	targets := make([]basicTargetPlan, 0, len(plan.Hosts))
	for _, host := range plan.Hosts {
		srv := basicServer{HostName: host, Address: plan.Nodes[host].Address}
		in.Servers = append(in.Servers, srv)
		targets = append(targets, basicTargetPlan{server: srv, transport: "salt", environment: plan.Environment})
	}
	if err = s.resolveBasicSaltTargets(ctx, tx, plan.Actor, plan.ID, work, targets); err != nil {
		var denied *releaseError
		if errors.As(err, &denied) {
			return nil, nil
		}
		return nil, err
	}
	if err = insertResolvedBasicTargets(ctx, tx, plan.ID, "sendfile", in, targets); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO ops_job_log_t(id,job_oid,running_log,created_date,created_by)
 VALUES($1,$1,jsonb_build_array(jsonb_build_object('taskType','start','message','Salt IaC 文件已核验并登记'))::text,clock_timestamp(),$2)`, plan.ID, plan.Actor); err != nil {
		return nil, err
	}
	return readIACBasicTargets(ctx, tx, plan.ID, len(plan.Hosts))
}
