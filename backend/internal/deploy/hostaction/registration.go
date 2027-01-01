package hostaction

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"

	"hiops/internal/agentproto"
	"hiops/internal/exec"
	"hiops/internal/execution"
	"hiops/internal/execution/hoststep"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

const passwordParam = "HIOPS_BUILTIN_SECRET_PASS"

var (
	errDenied   = errors.New("主机操作执行权限、生产确认或令牌无效")
	errRegistry = errors.New("请核对当前应用的唯一签名脚本登记、摘要、执行账号与参数规则")
	errTarget   = errors.New("请选择本环境唯一在线、未退役且已同步该登记的 hiops-agent")
)

func authorize(ctx context.Context, tx *sql.Tx, p hoststep.Plan) error {
	var admin, ok bool
	if tx.QueryRowContext(ctx, `SELECT is_admin FROM iam_users WHERE id=$1 AND account_status='active' FOR SHARE NOWAIT`, p.Actor).Scan(&admin) != nil {
		return errDenied
	}
	if !admin && tx.QueryRowContext(ctx, `SELECT true FROM iam_memberships WHERE environment_id=$1 AND user_id=$2 FOR SHARE NOWAIT`, p.Env, p.Actor).Scan(&ok) != nil {
		return errDenied
	}
	if p.TokenID != "" && tx.QueryRowContext(ctx, `SELECT true FROM iam_tokens WHERE id=$1 AND owner_type='user' AND owner_id=$2 AND revoked_at IS NULL AND expires_at>clock_timestamp() FOR SHARE NOWAIT`, p.TokenID, p.Actor).Scan(&ok) != nil {
		return errDenied
	}
	var envName, class string
	if tx.QueryRowContext(ctx, `SELECT name,environment_class FROM env_environments WHERE id=$1 FOR SHARE NOWAIT`, p.Env).Scan(&envName, &class) != nil || httpx.CheckProductionConfirm(class, envName, p.Confirm) != nil {
		return errDenied
	}
	decision, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{SubjectID: p.Actor, EnvID: p.Env, ScopeType: perm.ScopeEnvironment, Permission: perm.PermDeployStackExecute})
	if err != nil || !decision.Allowed {
		return errDenied
	}
	return nil
}

// Keep the original approved row and revision, including its argument rules.
// A second registration for the same digest is ambiguous even if it is newer.
func registration(ctx context.Context, tx *sql.Tx, p *hoststep.Plan, source func() io.Reader) (*regexp.Regexp, error) {
	var digest, id, user, kind string
	var revision int64
	var rules []byte
	err := tx.QueryRowContext(ctx, `SELECT id,registry_revision,execute_user,type,file_digest,param_rules FROM ops_script_sources
 WHERE environment_id=$2 AND lower(sha256)=$1 AND script_status='approved' AND text_nonblank
 AND (SELECT count(*) FROM ops_scripts WHERE environment_id=$2 AND lower(sha256)=$1 AND script_status='approved')=1
 FOR SHARE NOWAIT`, p.Digest, p.Env).Scan(&id, &revision, &user, &kind, &digest, &rules)
	if err != nil || user != p.User || id == "" || revision <= 0 || agentproto.CanonicalScriptType(kind) != "shell" || digest != p.Digest {
		return nil, errRegistry
	}
	risk, err := exec.ReadScriptRules(ctx, tx, p.Env)
	if err != nil {
		return nil, errRegistry
	}
	riskStamp, err := risk.Check(ctx, source)
	if err != nil {
		return nil, errRegistry
	}
	var params map[string]string
	if json.Unmarshal(rules, &params) != nil || params == nil {
		return nil, errRegistry
	}
	data, _ := json.Marshal(params)
	stamp := store.TokenDigest(riskStamp + string(data))
	if source != nil {
		p.ScriptID, p.Revision, p.RuleDigest = id, revision, stamp
	}
	if p.ScriptID != id || p.Revision != revision || p.RuleDigest != stamp {
		return nil, errRegistry
	}
	if len(p.Password) == 0 {
		if len(params) != 0 {
			return nil, errRegistry
		}
		return nil, nil
	}
	expr := params[passwordParam]
	if len(params) != 1 || p.CredentialOwner == "" {
		return nil, errRegistry
	}
	re, err := agentproto.CompileScriptParamRule(passwordParam, expr)
	if err != nil {
		return nil, errRegistry
	}
	return re, nil
}

func nodeStamp(id, credential, name, address string) string {
	raw, _ := json.Marshal([]string{id, credential, name, address})
	return store.TokenDigest(string(raw))
}

// Bind node identity as well as display name. A re-enrolment, token change,
// address change or retired asset requires a fresh admission.
func resolve(ctx context.Context, tx *sql.Tx, p *hoststep.Plan, names []string, initial bool) ([]exec.Target, error) {
	targets := make([]exec.Target, len(names))
	for i, h := range names {
		targets[i] = exec.Target{HostName: h}
	}
	nodes, err := exec.ResolveTargetsTx(ctx, tx, p.Env, targets)
	if err != nil || len(nodes) == 0 || len(nodes) != len(names) {
		return nil, errTarget
	}
	for i, n := range nodes {
		if n.HostName != names[i] || n.NodeID == "" || n.CredentialHash == "" {
			return nil, errTarget
		}
		// Match ResolveTargetsTx's blocking FOR SHARE (bounded by ctx) rather than NOWAIT:
		// live hiops-agent heartbeats/sync ACKs continuously update node_agents.last_seen and
		// ops_node_script_sync.synced_at, so NOWAIT causes spurious 55P03 dispatch failures.
		err := tx.QueryRowContext(ctx, `SELECT coalesce(n.address,'') FROM node_agents n JOIN ops_node_script_sync s
 ON s.environment_id=n.environment_id AND s.node_id=n.id AND s.node_name=n.name
 WHERE n.environment_id=$1 AND n.id=$2 AND n.name=$3 AND n.last_seen>=clock_timestamp()-`+agentproto.OnlineWindowSQL+`
 AND n.disabled_at IS NULL AND n.retired_at IS NULL AND s.synced_revision>=$4 AND s.synced_digests @> jsonb_build_array($5::text)
 FOR SHARE OF n,s`, p.Env, n.NodeID, n.HostName, p.Revision, p.Digest).Scan(&nodes[i].Address)
		if err != nil {
			return nil, errTarget
		}
		stamp := nodeStamp(n.NodeID, n.CredentialHash, n.HostName, nodes[i].Address)
		if initial {
			p.Nodes[n.HostName] = stamp
		}
		if p.Nodes[n.HostName] != stamp {
			return nil, errTarget
		}
	}
	return nodes, nil
}

// Prepare admits a host action against its approved script registration.
func Prepare(ctx context.Context, db *sql.DB, p *hoststep.Plan, script string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return errDenied
	}
	defer tx.Rollback()
	if err = authorize(ctx, tx, *p); err != nil {
		return err
	}
	p.Digest = agentproto.ScriptContentDigest(script)
	if _, err = registration(ctx, tx, p, func() io.Reader { return strings.NewReader(script) }); err != nil {
		return err
	}
	p.Nodes = make(map[string]string, len(p.Hosts))
	_, err = resolve(ctx, tx, p, p.Hosts, true)
	return err
}

func Recheck(ctx context.Context, tx *sql.Tx, env, actor string, spec execution.StepSpec) error {
	p, err := hoststep.Read(spec.Input, spec.ExecutorType)
	if err != nil || p.Env != env || p.Actor != actor || p.Step != spec.Key {
		return hoststep.ErrPlan
	}
	if err = authorize(ctx, tx, p); err != nil {
		return err
	}
	if _, err = registration(ctx, tx, &p, nil); err != nil {
		return err
	}
	_, err = resolve(ctx, tx, &p, p.Hosts, false)
	return err
}
