package platform

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"

	"liveops/internal/legacyappmodel"
	"liveops/internal/nodeoperation"
)

func (s *Server) queueIACScript(r *http.Request, tx *sql.Tx, plan legacyappmodel.IACScriptHandoff) (map[string]string, error) {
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
	work := nodeoperation.Work{User: plan.Rule.User, ScriptDigest: plan.Rule.Digest, ScriptType: plan.Rule.Type, Timeout: plan.Timeout,
		IACScript: &nodeoperation.IACScriptWork{EnvironmentID: plan.Environment}}
	return queueIACBasicJob(ctx, tx, plan.IACAgentBatch, work, "runscript", "IaC 受管脚本", "脚本摘要和节点登记已核验", policy)
}

// Retain only a digest of the applicable site risk settings. If they change
// between nodes, the remaining targets need a new admission under that policy.
func nativeScriptPolicy(r *http.Request, tx *sql.Tx, env string, content *string) (string, error) {
	patterns, err := basicScriptRuleDigest(r.Context(), tx, content)
	if err != nil {
		return "", err
	}
	approval, err := riskPolicy(r, tx, env, riskRunScript)
	if err != nil {
		return "", err
	}
	return tokenDigest("native-iac-script-risk-v1/" + patterns + "/" + strconv.FormatBool(approval)), nil
}

func (s *Server) prepareIACScriptLease(r *http.Request, tx *sql.Tx, a basicNodeIdentity, job, target, fingerprint string, work *nodeoperation.Work) (bool, error) {
	ctx := r.Context()
	if work.IACScript.EnvironmentID != a.project {
		return false, nil
	}
	var owner, binding, digest, user, kind string
	err := tx.QueryRowContext(ctx, `SELECT payload->>'createdBy',payload->>'scriptBinding',payload->>'scriptSHA256',payload->>'execUser',payload->>'scriptType'
 FROM liveops_deployment_doc WHERE family='iac_job_t' AND id=$1 AND payload->>'project'=$2 AND payload->>'appid'=$3
 AND payload->>'executor'=$4 AND payload->>'status'='running'`, job, a.project, a.app, legacyappmodel.NativeIACScriptExecutor).Scan(&owner, &binding, &digest, &user, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if digest != work.ScriptDigest || user != work.User || kind != work.ScriptType {
		return false, nil
	}
	allowed, err := s.iacGrantAtHandoff(ctx, tx, a, owner)
	if err != nil || !allowed {
		return false, err
	}
	policy, err := nativeScriptPolicy(r, tx, a.project, nil)
	if err != nil {
		var denied *releaseError
		if errors.As(err, &denied) {
			return false, nil
		}
		return false, err
	}
	if policy != fingerprint {
		return false, nil
	}
	names, err := legacyappmodel.IACScriptOutputNames(ctx, tx, a.project, a.app, job, target, a.name)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !s.options.IACScriptRules.Admits(a.project, a.app, user, digest, binding, names) {
		return false, nil
	}
	work.IACScript.Outputs = names
	return true, nil
}

func (s *Server) iacGrantAtHandoff(ctx context.Context, tx *sql.Tx, a basicNodeIdentity, owner string) (bool, error) {
	scope := s
	if a.project != s.legacyProject() {
		scope = &Server{DB: s.DB, options: s.environmentOptions(a.project), legacyRoot: s.platformServer()}
	}
	return scope.authorizeIACComponent(ctx, tx, owner)
}
