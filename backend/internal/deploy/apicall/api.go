package apicall

import (
	"context"
	"database/sql"
	"net/http"

	"hiops/internal/envapi"
	"hiops/internal/environment"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/outbound"
)

const missingRule = "接口调用规则不存在"

type APICallRuleList struct {
	Items []APICallRule `json:"items" label:"全部规则" required:"true"`
}

func init() {
	c := envapi.NewContract("deploy_apicall_v1", APICallRuleInput{}, APICallRule{}, APICallRuleList{})
	c.Ops["POST /environments/{environment}/api-call-rules"] = openapi.OperationOverride{SuccessStatus: "201"}
	c.Register()
}

// API serves the API call rules of an environment.
type API struct {
	envapi.API
	CredentialKey string
}

func (a API) Register(m *http.ServeMux) {
	const path = "/api-call-rules"
	const read, write = perm.PermEnvSettingsRead, perm.PermEnvSettingsWrite
	a.Handle(m, http.MethodGet, path, read, "查询接口调用规则", a.list, nil, APICallRuleList{})
	a.Handle(m, http.MethodPost, path, write, "新建接口调用规则", a.save, APICallRuleInput{}, APICallRule{})
	a.Handle(m, http.MethodPut, path+"/{id}", write, "修改接口调用规则", a.save, APICallRuleInput{}, APICallRule{})
	a.Handle(m, http.MethodDelete, path+"/{id}", write, "删除接口调用规则", a.remove, nil, nil)
}

func (a API) list(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	items, err := listRules(r.Context(), scope.DB, scope.Env)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, APICallRuleList{Items: items})
}

func (a API) save(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Manage(w, r)
	if !ok {
		return
	}
	var in APICallRuleInput
	if !httpx.DecodeLimit(w, r, &in, envapi.MaxBodyBytes) {
		return
	}
	id := r.PathValue("id")
	action, status := "deploy.api_call_rule.update", http.StatusOK
	if id == "" {
		action, status = "deploy.api_call_rule.create", http.StatusCreated
	}
	var rule APICallRule
	if !scope.Write(w, r, missingRule, func(tx *sql.Tx) (err error) {
		if rule, err = saveRule(r.Context(), tx, a.CredentialKey, scope.Env, id, scope.Actor.ID, in); err != nil {
			return err
		}
		return scope.Audit(r.Context(), tx, action, rule.ID, map[string]any{"name": rule.Name})
	}) {
		return
	}
	httpx.WriteJSON(w, status, rule)
}

// remove marks a rule deleted (D61): readers skip it, its name can be used
// again and the sealed credentials are cleared.
func (a API) remove(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Manage(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !scope.Write(w, r, missingRule, func(tx *sql.Tx) error {
		var name string
		if err := tx.QueryRowContext(r.Context(), `UPDATE env_api_call_rules SET deleted_at=now(),deleted_by=$2,credentials_encrypted=''
 WHERE id=$1 AND deleted_at IS NULL RETURNING name`, id, scope.Actor.ID).Scan(&name); err != nil {
			return err
		}
		return scope.Audit(r.Context(), tx, "deploy.api_call_rule.delete", id, map[string]any{"name": name})
	}) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]string{"deleted": id})
}

// strictPolicy is the outbound policy of API calls: always strict, with the
// addresses that the platform administrator allows.
func strictPolicy(ctx context.Context, tx *sql.Tx) (outbound.Policy, error) {
	settings, err := environment.ReadOutboundPolicyTx(ctx, tx)
	if err != nil {
		return outbound.StrictDefault, err
	}
	allow, err := outbound.ParseAllowlist(settings.Allowlist)
	return outbound.Policy{Strict: true, Allowlist: allow}, err
}
