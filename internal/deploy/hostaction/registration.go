package hostaction

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"

	"github.com/lib/pq"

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
	if !admin && tx.QueryRowContext(ctx, `SELECT true FROM iam_memberships WHERE project_id=$1 AND user_id=$2 FOR SHARE NOWAIT`, p.Env, p.Actor).Scan(&ok) != nil {
		return errDenied
	}
	if p.TokenID != "" && tx.QueryRowContext(ctx, `SELECT true FROM iam_tokens WHERE id=$1 AND owner_type='user' AND owner_id=$2 AND revoked_at IS NULL AND expires_at>clock_timestamp() FOR SHARE NOWAIT`, p.TokenID, p.Actor).Scan(&ok) != nil {
		return errDenied
	}
	var envName, class string
	if tx.QueryRowContext(ctx, `SELECT name,environment_class FROM env_environments WHERE id=$1 AND NOT maintenance_readonly FOR SHARE NOWAIT`, p.Env).Scan(&envName, &class) != nil || httpx.CheckProductionConfirm(class, envName, p.Confirm) != nil {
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
func registration(ctx context.Context, tx *sql.Tx, p *hoststep.Plan, initial bool) (*regexp.Regexp, error) {
	var script, id, user, kind string
	var revision int64
	var rules []byte
	err := tx.QueryRowContext(ctx, `SELECT id,registry_revision,execute_user,type,content,param_rules FROM ops_scripts
 WHERE appid=$1 AND lower(sha256)=$2 AND script_status='approved'
 AND (SELECT count(*) FROM ops_scripts WHERE appid=$1 AND lower(sha256)=$2 AND script_status='approved')=1
 FOR SHARE NOWAIT`, p.App, p.Digest).Scan(&id, &revision, &user, &kind, &script, &rules)
	if err != nil || user != p.User || id == "" || revision <= 0 || agentproto.CanonicalScriptType(kind) != "shell" || agentproto.ScriptContentDigest(script) != p.Digest {
		return nil, errRegistry
	}
	risk, err := exec.ReadScriptRules(ctx, tx)
	if err != nil {
		return nil, errRegistry
	}
	if _, err = risk.Check(&script); err != nil {
		return nil, errRegistry
	}
	var params map[string]string
	if json.Unmarshal(rules, &params) != nil || params == nil {
		return nil, errRegistry
	}
	data, _ := json.Marshal(params)
	stamp := store.TokenDigest(string(data))
	if initial {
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
	if len(params) != 1 || expr == "" || len(expr) > 256 || p.CredentialOwner == "" {
		return nil, errRegistry
	}
	re, err := regexp.Compile("^(?:" + expr + ")$")
	if err != nil {
		return nil, errRegistry
	}
	return re, nil
}

func nodeStamp(id, env, credential, name, address string) string {
	raw, _ := json.Marshal([]string{id, env, credential, name, address})
	return store.TokenDigest(string(raw))
}

// Bind node identity as well as display name. A re-enrolment, token change,
// address change or retired asset requires a fresh admission.
func resolve(ctx context.Context, tx *sql.Tx, p *hoststep.Plan, names []string, initial bool) ([]exec.Target, error) {
	targets := make([]exec.Target, len(names))
	for i, h := range names {
		targets[i] = exec.Target{HostName: h, Environment: p.Env}
	}
	nodes, err := exec.ResolveHostChannelsTx(ctx, tx, p.Env, targets)
	if err != nil || len(nodes) == 0 || len(nodes) != len(names) {
		return nil, errTarget
	}
	ids := make([]string, len(nodes))
	for i, n := range nodes {
		if n.Channel != exec.ChannelAgent || n.HostName != names[i] || n.NodeID == "" || n.CredentialHash == "" {
			return nil, errTarget
		}
		ids[i] = n.NodeID
	}
	// The resolver already locked the nodes. Wait for concurrent sync ACKs in
	// the same deterministic order instead of rejecting ordinary heartbeats.
	rows, err := tx.QueryContext(ctx, `SELECT n.id FROM node_agents n JOIN ops_node_script_sync s
 ON s.project_id=n.project_id AND s.node_id=n.id AND s.node_name=n.name
 WHERE n.project_id=$1 AND n.id=ANY($2) AND n.last_seen>=statement_timestamp()-`+agentproto.OnlineWindowSQL+`
 AND n.disabled_at IS NULL AND n.retired_at IS NULL AND s.synced_revision>=$3 AND s.synced_digests @> jsonb_build_array($4::text)
 ORDER BY n.id FOR SHARE OF s`, p.Env, pq.Array(ids), p.Revision, p.Digest)
	if err != nil {
		return nil, errTarget
	}
	defer rows.Close()
	synced := make(map[string]bool, len(nodes))
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, errTarget
		}
		synced[id] = true
	}
	if rows.Err() != nil {
		return nil, errTarget
	}
	for _, n := range nodes {
		if !synced[n.NodeID] {
			return nil, errTarget
		}
		stamp := nodeStamp(n.NodeID, n.NodeEnvironment, n.CredentialHash, n.HostName, n.Address)
		if initial {
			p.Nodes[n.HostName] = stamp
		}
		if p.Nodes[n.HostName] != stamp {
			return nil, errTarget
		}
	}
	return nodes, nil
}

func hasApprovedRegistration(ctx context.Context, tx *sql.Tx, app, digest string) (bool, error) {
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM ops_scripts WHERE appid=$1 AND lower(sha256)=$2 AND script_status='approved'
)`, app, digest).Scan(&exists); err != nil {
		return false, err
	}
	return exists, nil
}

// Prepare admits a host action against an already-approved script registration.
// When compatScripts are supplied (only pre-locator bytes for the five built-in
// account steps), an approved primary registration always takes precedence and
// never falls back on error; a legacy registration is checked only when no
// approved primary registration exists, under the exact same uniqueness,
// digest, identity, risk, param-rule and node-sync checks.
func Prepare(ctx context.Context, db *sql.DB, p *hoststep.Plan, script string, compatScripts ...string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return errDenied
	}
	defer tx.Rollback()
	if err = authorize(ctx, tx, *p); err != nil {
		return err
	}
	primaryDigest := agentproto.ScriptContentDigest(script)
	p.Digest = primaryDigest
	hasPrimary, err := hasApprovedRegistration(ctx, tx, p.App, primaryDigest)
	if err != nil {
		return errRegistry
	}
	if !hasPrimary {
		for _, compat := range compatScripts {
			if compat == "" {
				continue
			}
			compatDigest := agentproto.ScriptContentDigest(compat)
			if compatDigest == primaryDigest {
				continue
			}
			hasCompat, cerr := hasApprovedRegistration(ctx, tx, p.App, compatDigest)
			if cerr != nil {
				return errRegistry
			}
			if hasCompat {
				p.Digest = compatDigest
				break
			}
		}
	}
	if _, err = registration(ctx, tx, p, true); err != nil {
		return err
	}
	p.Nodes = make(map[string]string, len(p.Hosts))
	_, err = resolve(ctx, tx, p, p.Hosts, true)
	return err
}

func Recheck(ctx context.Context, tx *sql.Tx, env, app, actor string, spec execution.StepSpec) error {
	p, err := hoststep.Read(spec.Input, spec.ExecutorType)
	if err != nil || p.Env != env || p.App != app || p.Actor != actor || p.Step != spec.Key {
		return hoststep.ErrPlan
	}
	if err = authorize(ctx, tx, p); err != nil {
		return err
	}
	if _, err = registration(ctx, tx, &p, false); err != nil {
		return err
	}
	_, err = resolve(ctx, tx, &p, p.Hosts, false)
	return err
}
