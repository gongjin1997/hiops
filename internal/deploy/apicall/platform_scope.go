package apicall

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"hiops/internal/environment"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/keyring"
	"hiops/internal/outbound"
	"hiops/internal/store"
)

// The server provides the only production sender. No URL, credential,
// transport or application override is accepted from the execution API.
type Platform struct {
	DB                    *sql.DB
	Key, MainEnv, MainApp string
	Send                  func(*http.Request, time.Duration) (*http.Response, error)
}

type Scope struct {
	Env, App, Actor, Step string
}

type plan struct {
	Input                       json.RawMessage
	TokenID, Confirm, RuleStamp string
	Timeout                     int
}
type envelope struct {
	Sealed []byte `json:"sealed"`
}

func (s Scope) owner() string {
	b, _ := json.Marshal(s)
	return "deploy/sendAPI/v1/" + string(b)
}

var unavailable = errors.New("接口调用的环境、授权、规则或能力不可用")

func (p *Platform) ready() bool {
	return p != nil && p.DB != nil && p.Send != nil && keyring.ValidateRequiredCredentialKey(p.Key) == nil
}
func (p *Platform) app(env string) string {
	if env == p.MainEnv {
		return p.MainApp
	}
	return env
}

func (p *Platform) scope(ctx context.Context, tx *sql.Tx, s Scope, lock bool, fn func(ValidationContext) error) error {
	if !p.ready() || s.Env == "" || s.App == "" || p.app(s.Env) != s.App {
		return unavailable
	}
	var base, ns string
	q := `SELECT current_schema(),namespace FROM env_storages WHERE environment_id=$1`
	if lock {
		q += " FOR SHARE NOWAIT"
	}
	if err := tx.QueryRowContext(ctx, q, s.Env).Scan(&base, &ns); err != nil || base == "" || ns != store.EnvSchemaPrefix+store.TokenDigest(base + "\x00" + s.Env)[:32] {
		return unavailable
	}
	settings, err := environment.ReadOutboundPolicyTx(ctx, tx)
	if err != nil {
		return unavailable
	}
	allow, err := outbound.ParseAllowlist(settings.Allowlist)
	if err != nil {
		return unavailable
	}
	policy := outbound.Policy{Strict: true, Allowlist: allow}
	return store.WithEnvironmentTables(ctx, tx, ns, func() error {
		rules, err := ListAPICallRulesTx(ctx, tx, s.App)
		if err != nil {
			return unavailable
		}
		caps := ExecutionCapabilities{PlatformExecutorReady: p.ready()}
		if !EvaluateAvailability(s.Env, s.App, rules, caps).Available {
			return unavailable
		}
		return fn(ValidationContext{EnvID: s.Env, AppID: s.App, Rules: rules, Capabilities: caps, RequireExecutionReady: true, OutboundPolicy: &policy})
	})
}

func (p *Platform) Available(ctx context.Context, env, app string) bool {
	if !p.ready() {
		return false
	}
	tx, err := p.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false
	}
	defer tx.Rollback()
	return p.scope(ctx, tx, Scope{Env: env, App: app}, false, func(v ValidationContext) error {
		for _, r := range v.Rules {
			valid := r.AuthType == AuthTypeNone && !r.HasCredentials ||
				(r.AuthType == AuthTypeBearer || r.AuthType == AuthTypeBasic || r.AuthType == AuthTypeHMACSHA256) && r.HasCredentials
			if valid && r.AppID == app && r.ID != "" && CheckStaticTargetPolicy(r.HTTPSPrefix, v.OutboundPolicy) == nil && EvaluateAvailability(env, app, []APICallRule{r}, v.Capabilities).Available {
				return nil
			}
		}
		return unavailable
	}) == nil
}

// Resolve a PAT only at admission. Only its database ID is sealed. The
// current account, grant, expiry and revocation are authoritative afterwards.
func TokenID(r *http.Request, db *sql.DB, actor string, raw string) (string, error) {
	if db == nil || actor == "" || store.SubjectTypeFromContext(r.Context()) == store.SubjectTypeServiceAccount {
		return "", unavailable
	}
	if raw == "" {
		if store.SubjectTypeFromContext(r.Context()) == store.SubjectTypePersonalToken {
			return "", unavailable
		}
		return "", nil
	}
	var id string
	err := db.QueryRowContext(r.Context(), `SELECT id FROM iam_tokens WHERE token_hash=$1 AND owner_id=$2 AND owner_type='user' AND revoked_at IS NULL AND expires_at>clock_timestamp()`, store.TokenDigest(raw), actor).Scan(&id)
	if err != nil || id == "" {
		return "", unavailable
	}
	return id, nil
}

func checkActor(ctx context.Context, tx *sql.Tx, s Scope, tokenID, confirm string, lock bool) error {
	if s.Env == "" || s.Actor == "" {
		return unavailable
	}
	suffix := ""
	if lock {
		suffix = " FOR SHARE NOWAIT"
	}
	var admin bool
	if tx.QueryRowContext(ctx, `SELECT is_admin FROM iam_users WHERE id=$1 AND account_status='active'`+suffix, s.Actor).Scan(&admin) != nil {
		return unavailable
	}
	if !admin && lock {
		var level string
		if tx.QueryRowContext(ctx, `SELECT level FROM iam_memberships WHERE project_id=$1 AND user_id=$2 FOR SHARE NOWAIT`, s.Env, s.Actor).Scan(&level) != nil {
			return unavailable
		}
	}
	var name, class string
	if tx.QueryRowContext(ctx, `SELECT name,environment_class FROM env_environments WHERE id=$1 AND NOT maintenance_readonly`+suffix, s.Env).Scan(&name, &class) != nil {
		return unavailable
	}
	permission := perm.PermDeployTemplateWrite
	if s.Step != "" {
		permission = perm.PermDeployStackExecute
		if httpx.CheckProductionConfirm(class, name, confirm) != nil {
			return unavailable
		}
	}
	for _, grant := range []string{permission, perm.PermEnvSettingsRead} {
		d, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{SubjectID: s.Actor, EnvID: s.Env, ScopeType: perm.ScopeEnvironment, Permission: grant})
		if err != nil || !d.Allowed {
			return unavailable
		}
	}
	if tokenID != "" {
		var ok bool
		if tx.QueryRowContext(ctx, `SELECT true FROM iam_tokens WHERE id=$1 AND owner_type='user' AND owner_id=$2 AND revoked_at IS NULL AND expires_at>clock_timestamp()`+suffix, tokenID, s.Actor).Scan(&ok) != nil || !ok {
			return unavailable
		}
	}
	return nil
}

// Bind to the exact rule revision, including credential replacement within
// one second. Never put credentials or that digest into public receipts.
func ruleStamp(ctx context.Context, tx *sql.Tx, r MatchedRuleInfo, lock bool) (string, error) {
	q := `SELECT updated_at,encode(sha256(convert_to(credentials_encrypted,'UTF8')),'hex') FROM env_api_call_rules
 WHERE app_id=$1 AND id=$2 AND https_prefix=$3 AND auth_type=$4 AND (credentials_encrypted<>'')=$5 AND deleted_at IS NULL`
	if lock {
		q += " FOR SHARE NOWAIT"
	}
	var stamp time.Time
	var fingerprint string
	if r.ID == "" || r.AppID == "" || (r.AuthType == AuthTypeNone) == r.HasCredentials || tx.QueryRowContext(ctx, q, r.AppID, r.ID, r.HTTPSPrefix, r.AuthType, r.HasCredentials).Scan(&stamp, &fingerprint) != nil {
		return "", unavailable
	}
	return store.TokenDigest(r.ID + "\x00" + r.HTTPSPrefix + "\x00" + r.AuthType + "\x00" + stamp.UTC().Format(time.RFC3339Nano) + "\x00" + fingerprint), nil
}

// Prepare validates a save (empty step key), or freezes a single final
// request scoped to its original actor and fully qualified group step key.
func (p *Platform) Prepare(ctx context.Context, s Scope, raw []byte, path, tokenID, confirm string, timeout int, resolve ResolveScalar, fields *httpx.FieldErrors) (json.RawMessage, int) {
	deny := func() { fields.Add(path+".apiUrl", unavailable.Error()) }
	if !p.ready() {
		deny()
		return nil, 0
	}
	tx, err := p.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		deny()
		return nil, 0
	}
	defer tx.Rollback()
	if checkActor(ctx, tx, s, tokenID, confirm, false) != nil {
		deny()
		return nil, 0
	}
	var out json.RawMessage
	var seconds int
	err = p.scope(ctx, tx, s, false, func(v ValidationContext) error {
		v.PolicyTimeoutSeconds = timeout
		v.AllowTemplateURL = true
		in, n, ok := resolveInput(raw, v, path, fields, resolve, s.Step != "")
		if !ok {
			return nil
		}
		version, err := ruleStamp(ctx, tx, n.Rule, false)
		if err != nil || s.Step == "" {
			return err
		}
		final, err := json.Marshal(in)
		if err != nil {
			return err
		}
		seconds = n.TimeoutSeconds
		data, err := json.Marshal(plan{Input: final, TokenID: tokenID, Confirm: confirm, RuleStamp: version, Timeout: seconds})
		if err != nil {
			return err
		}
		sealed, err := keyring.SealBytes(p.Key, s.owner(), data)
		if err != nil {
			return err
		}
		out, err = json.Marshal(envelope{sealed})
		return err
	})
	if err != nil {
		deny()
		return nil, 0
	}
	return out, seconds
}

func (p *Platform) open(s Scope, raw []byte) (plan, error) {
	var env envelope
	if !p.ready() || s.Actor == "" || s.Step == "" || json.Unmarshal(raw, &env) != nil {
		return plan{}, unavailable
	}
	clear, err := keyring.OpenBytes(p.Key, s.owner(), env.Sealed)
	var result plan
	if err != nil || json.Unmarshal(clear, &result) != nil || result.RuleStamp == "" || result.Timeout < 1 || result.Timeout > execution.MaxAPICallSeconds {
		return plan{}, unavailable
	}
	return result, nil
}

// Recheck the actual concrete input and longest current match. The final
// callback runs with a locked rule and actor, immediately before reservation.
func (p *Platform) verify(ctx context.Context, tx *sql.Tx, s Scope, pl plan, lock bool, fn func(NormalizedStepInput) error) error {
	if checkActor(ctx, tx, s, pl.TokenID, pl.Confirm, lock) != nil {
		return unavailable
	}
	return p.scope(ctx, tx, s, lock, func(v ValidationContext) error {
		v.PolicyTimeoutSeconds = pl.Timeout
		var issues httpx.FieldErrors
		_, n, ok := resolveInput(pl.Input, v, "config", &issues, nil, true)
		if !ok || n.TimeoutSeconds != pl.Timeout {
			return unavailable
		}
		current, err := ruleStamp(ctx, tx, n.Rule, lock)
		if err != nil || current != pl.RuleStamp {
			return unavailable
		}
		return fn(n)
	})
}

func (p *Platform) ValidateRetry(ctx context.Context, tx *sql.Tx, r execution.Run, step execution.Step) error {
	s := Scope{Env: r.EnvID, App: p.app(r.EnvID), Actor: r.Actor, Step: step.StepKey}
	pl, err := p.open(s, step.Input)
	if err != nil || r.Kind != execution.KindTemplate {
		return unavailable
	}
	return p.verify(ctx, tx, s, pl, false, func(NormalizedStepInput) error { return nil })
}
