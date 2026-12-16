package stack

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/contract"
	"hiops/internal/exec"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/iam/token"
	"hiops/internal/observe"
	"hiops/internal/store"
)

func (s CheckScope) Authorize(ctx context.Context, tx *sql.Tx, write bool) error {
	if s.Actor == "" || s.Env == "" || s.App == "" || store.SubjectTypeFromContext(ctx) == store.SubjectTypeServiceAccount {
		return ErrCheckDenied
	}
	grants := []string{perm.PermDeployStackRead}
	if write {
		var name, class string
		err := tx.QueryRowContext(ctx, `SELECT e.name,e.environment_class FROM env_environments e JOIN env_storages b
            ON b.environment_id=e.id AND b.namespace=current_schema()
            WHERE e.id=$1 AND NOT e.maintenance_readonly FOR SHARE OF e,b`, s.Env).Scan(&name, &class)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrCheckDenied
		}
		if err != nil {
			return err
		}
		if err = httpx.CheckProductionConfirm(class, name, s.Confirm); err != nil {
			return err
		}
		var admin bool
		if err = tx.QueryRowContext(ctx, "SELECT is_admin FROM iam_users WHERE id=$1 AND account_status='active' FOR SHARE", s.Actor).Scan(&admin); err != nil {
			return ErrCheckDenied
		}
		if !admin {
			var level string
			if err = tx.QueryRowContext(ctx, "SELECT level FROM iam_memberships WHERE user_id=$1 AND project_id=$2 FOR SHARE", s.Actor, s.Env).Scan(&level); err != nil {
				return ErrCheckDenied
			}
		}
		if s.Request != nil {
			if raw, ok := token.IsIAMBearerToken(s.Request.Header.Get("Authorization")); ok {
				var id string
				if tx.QueryRowContext(ctx, `SELECT id FROM iam_tokens WHERE owner_type='user' AND owner_id=$1 AND token_hash=$2
                   AND expires_at>clock_timestamp() AND revoked_at IS NULL FOR SHARE`, s.Actor, store.TokenDigest(raw)).Scan(&id) != nil {
					return ErrCheckDenied
				}
			} else if _, e := s.Request.Cookie(httpx.SessionCookieName); e == nil {
				if _, _, e = iam.LockLocalSession(s.Request.WithContext(ctx), tx, s.Actor, false); e != nil {
					return ErrCheckDenied
				}
			}
		}
		grants = append(grants, perm.PermDeployStackOpsExec)
	}
	for _, p := range grants {
		d, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{SubjectID: s.Actor, EnvID: s.Env, ScopeType: perm.ScopeEnvironment, Permission: p})
		if err != nil {
			return err
		}
		if !d.Allowed {
			return ErrCheckDenied
		}
	}
	return nil
}

// Reuse the server-selected ID for legacy name/digest selectors only if
// unambiguous. The check runner gets no command-specific implicit variables.
func (b *OpsBinding) script(ctx context.Context, tx *sql.Tx, c *observe.CheckConfig) (string, error) {
	d, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{SubjectID: b.Actor, EnvID: b.Env, Permission: perm.PermOpsRecordRead, ScopeType: perm.ScopeEnvironment})
	if err != nil {
		return "", err
	}
	if !d.Allowed {
		return "", ErrCheckDenied
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,script_name,type,coalesce(execute_user,''),lower(sha256),registry_revision,param_rules,
        script_status='approved' AND content ~ '[^[:space:]]' AND lower(sha256)=encode(sha256(convert_to(content,'UTF8')),'hex')
        FROM ops_scripts WHERE appid=$1 AND CASE WHEN $2<>'' THEN id=$2 WHEN $3<>'' THEN script_name=$3
        ELSE lower(sha256)=lower($4) END LIMIT 2 FOR SHARE`, b.App, c.ScriptID, c.ScriptName, c.ScriptDigest)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var id, name, kind, user, digest string
	var rules []byte
	var rev int64
	var ok bool
	if !rows.Next() {
		if err = rows.Err(); err != nil {
			return "", err
		}
		return "", ErrCheckConfig
	}
	if err = rows.Scan(&id, &name, &kind, &user, &digest, &rev, &rules, &ok); err != nil {
		return "", err
	}
	if rows.Next() || !ok || rev < 1 || id == "" || c.ScriptName != "" && c.ScriptName != name ||
		c.ScriptDigest != "" && !strings.EqualFold(c.ScriptDigest, digest) || user != "" && user != c.ExecuteUser ||
		c.ScriptType != "" && agentproto.CanonicalScriptType(c.ScriptType) != agentproto.CanonicalScriptType(kind) {
		return "", ErrCheckConfig
	}
	if err = rows.Err(); err != nil {
		return "", err
	}
	var params map[string]string
	if json.Unmarshal(rules, &params) != nil || params == nil || len(params) > 64 || len(c.ScriptArgs) != len(params) {
		return "", ErrCheckConfig
	}
	for key, expr := range params {
		v, ok := c.ScriptArgs[key]
		if !ok || !validCheckKey(key) || len(expr) == 0 || len(expr) > 256 || len(v) > 2048 || strings.ContainsRune(v, 0) {
			return "", ErrCheckConfig
		}
		re, e := regexp.Compile("^(?:" + expr + ")$")
		if e != nil || !re.MatchString(v) {
			return "", ErrCheckConfig
		}
	}
	c.ScriptID, c.ScriptType, c.ScriptDigest = id, kind, digest
	if !(agentproto.ServiceCheckWork{CheckType: "script", ScriptType: kind, ScriptUser: c.ExecuteUser, ScriptDigest: digest, ScriptArgs: c.ScriptArgs, ExpectExitCode: c.ExpectExitCode}).Valid() {
		return "", ErrCheckConfig
	}
	raw, _ := json.Marshal([]any{id, name, user, kind, digest, rev, params})
	return store.TokenDigest(string(raw)), nil
}

func (b *OpsBinding) prepare(ctx context.Context, tx *sql.Tx) (string, error) {
	if len(b.Config.StatusChecks) == 0 {
		return "", ErrNoChecks
	}
	if len(b.Members) == 0 || b.Binding == "" {
		return "", ErrCheckUnbound
	}
	if b.Doc.String("stackStatusPendingId") != "" {
		return "", ErrCheckChanged
	}
	ids := make([]string, 0, len(b.Members))
	names := make([]string, 0, len(b.Members))
	for _, m := range b.Members {
		if slices.Contains(names, m.HostName) || slices.Contains(ids, m.NodeID) {
			return "", ErrCheckUnbound
		}
		names = append(names, m.HostName)
		ids = append(ids, m.NodeID)
	}
	stamps := []string{b.Binding}
	for i := range b.Config.StatusChecks {
		chk := &b.Config.StatusChecks[i]
		if chk.ID == "" || chk.Name == "" || len(chk.Name) > 256 {
			return "", ErrCheckConfig
		}
		cfg := &chk.Config
		if len(cfg.TargetHosts) > 0 {
			supplied := slices.Clone(cfg.TargetHosts)
			slices.Sort(supplied)
			if !slices.Equal(supplied, names) {
				return "", ErrCheckUnbound
			}
		}
		cfg.TargetHosts = slices.Clone(ids)
		def := checkDefinition(*chk)
		if observe.NormalizeAndValidateCheck(&def, false) != nil || observe.IsPendingConfig(def) {
			return "", ErrCheckConfig
		}
		if chk.CheckType == "script" {
			stamp, err := b.script(ctx, tx, cfg)
			if err != nil {
				return "", err
			}
			stamps = append(stamps, stamp)
		}
	}
	return store.TokenDigest(strings.Join(stamps, "\x00")), nil
}

func checkDefinition(chk contract.StackOpsCheck) observe.CheckDefinition {
	return observe.CheckDefinition{ID: chk.ID, ScopeType: observe.ScopeStack, ScopeID: chk.TemplateID, Name: chk.Name, CheckType: chk.CheckType,
		Executor: observe.ExecutorNode, Config: chk.Config, TimeoutSeconds: chk.TimeoutSeconds, Attempts: 1, IntervalSeconds: 1, PassThresholdPercent: 100, Status: observe.CheckStatusActive}
}

type checkKey struct{}

func (b *OpsBinding) Context(ctx context.Context) context.Context {
	return context.WithValue(ctx, checkKey{}, b)
}
func ActiveCheck(ctx context.Context) *OpsBinding {
	b, _ := ctx.Value(checkKey{}).(*OpsBinding)
	return b
}

// ValidateDispatch runs under the dispatch transaction's project lock,
// before any node work. Verify resolved identities, never just host labels.
func (b *OpsBinding) ValidateDispatch(ctx context.Context, tx *sql.Tx, project, app, actor, stackID string, targets []exec.Target) error {
	if b.Env != project || b.App != app || b.Actor != actor || b.ID != stackID || len(targets) != len(b.Members) {
		return ErrCheckUnbound
	}
	cur, err := b.CheckScope.Read(ctx, tx, true)
	if err != nil {
		return err
	}
	if err = b.Authorize(ctx, tx, true); err != nil {
		return err
	}
	if !b.current(cur) || time.Now().After(b.State.Deadline) {
		return ErrCheckChanged
	}
	stamp, err := cur.prepare(ctx, tx)
	if err != nil {
		return err
	}
	if stamp != b.State.Stamp {
		return ErrCheckChanged
	}
	for i, m := range b.Members {
		t := targets[i]
		if t.HostID != m.NodeID || t.HostName != m.HostName || t.Address != m.Address {
			return ErrCheckUnbound
		}
		var id string
		if err = tx.QueryRowContext(ctx, `SELECT id FROM node_agents WHERE project_id=$1 AND id=$2 AND name=$3 AND address=$4
          AND disabled_at IS NULL AND retired_at IS NULL FOR SHARE`, b.Env, m.NodeID, m.HostName, m.Address).Scan(&id); err != nil {
			return ErrCheckUnbound
		}
	}
	return nil
}

// PrepareDispatch is only used for stack check definitions. Put the
// observation definition and first run in the same transaction as handoff.
func (b *OpsBinding) PrepareDispatch(ctx context.Context, tx *sql.Tx, project, app, actor, stackID string, def observe.CheckDefinition, targets []exec.Target) error {
	if def.ScopeType != observe.ScopeStack || def.ProjectID != project || def.ScopeID != stackID || def.Attempts != 1 {
		return ErrCheckChanged
	}
	if err := b.ValidateDispatch(ctx, tx, project, app, actor, stackID, targets); err != nil {
		return err
	}
	matched := false
	for _, c := range b.Config.StatusChecks {
		if def.ID == b.RuntimeID(c.ID) {
			want := b.Definition(c)
			raw, _ := json.Marshal(want)
			got, _ := json.Marshal(def)
			matched = string(raw) == string(got)
			break
		}
	}
	if !matched {
		return ErrCheckChanged
	}
	// Pin a Go channel for every proven node. Losing it cannot silently
	// change the target to a different node or a Salt binding.
	resolved, err := exec.ResolveHostChannelsTx(ctx, tx, project, targets, false)
	if err != nil || len(resolved) != len(b.Members) {
		return ErrCheckUnbound
	}
	for i, t := range resolved {
		if t.Channel != exec.ChannelAgent || t.NodeID != b.Members[i].NodeID {
			return ErrCheckUnbound
		}
		targets[i] = t
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO observe_checks
        (id,project_id,scope_type,scope_id,stage,name,check_type,executor,status,config,startup_delay_seconds,
         attempts,interval_seconds,timeout_seconds,pass_threshold_percent,period_seconds,alert_after_failures,created_by,updated_by)
        VALUES($1,$2,'stack',$3,'',$4,$5,'node','active','{}',0,1,1,$6,100,0,3,$7,$7)
        ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name,check_type=EXCLUDED.check_type,
          timeout_seconds=EXCLUDED.timeout_seconds,updated_by=EXCLUDED.updated_by,updated_at=now()
        WHERE observe_checks.project_id=$2 AND observe_checks.scope_type='stack' AND observe_checks.scope_id=$3`,
		def.ID, project, stackID, def.Name, def.CheckType, def.TimeoutSeconds, actor)
	if err != nil {
		return err
	}
	if n, e := res.RowsAffected(); e != nil || n != 1 {
		return ErrCheckChanged
	}
	return nil
}

func (b *OpsBinding) RuntimeID(checkID string) string {
	return "stack-" + store.TokenDigest(strings.Join([]string{b.Env, b.App, b.ID, b.Config.TemplateID, b.Config.TemplateVersion, checkID}, "\x00"))[:32]
}

func (b *OpsBinding) Definition(c contract.StackOpsCheck) observe.CheckDefinition {
	d := checkDefinition(c)
	d.ScopeID, d.ProjectID, d.ID = b.ID, b.Env, b.RuntimeID(c.ID)
	return d
}

// Mirror operation.reservedEnvKey. Node checks do not inject script-job
// defaults, so every non-reserved declaration needs an explicit value.
func validCheckKey(k string) bool {
	switch k {
	case "PATH", "IFS", "ENV", "BASH_ENV", "SHELLOPTS", "BASHOPTS", "CDPATH", "GCONV_PATH", "LC_ALL", "LANG", "LOCPATH", "NLSPATH", "TMPDIR":
		return false
	}
	return agentproto.ValidScriptParamName(k) && !strings.HasPrefix(k, "LD_") && !strings.HasPrefix(k, "PYTHON")
}
