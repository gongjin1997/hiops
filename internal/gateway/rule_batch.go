package gateway

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/iam/token"
	"hiops/internal/store"
)

type RuleSelection struct {
	ID       string `json:"id" label:"规则编号" required:"true"`
	Revision int    `json:"revision" label:"当前修订" minimum:"1" required:"true"`
}
type RuleBatchInput struct {
	Action        string          `json:"action" label:"操作" enum:"grant,delete" required:"true"`
	Items         []RuleSelection `json:"items" label:"选中的接口及修订" required:"true"`
	AuthAppIDs    []string        `json:"authAppIds,omitempty" label:"追加授权的应用标识"`
	NeedAuthorize *bool           `json:"needAuthorize,omitempty" label:"确认启用调用授权"`
}
type RuleBatchItem struct {
	ID       string `json:"id" label:"规则编号" required:"true"`
	Revision int    `json:"revision" label:"授权后或删除前的修订" required:"true"`
	Changed  bool   `json:"changed" label:"本次是否修改" required:"true"`
}
type RuleBatchResult struct {
	Action string          `json:"action" label:"操作" required:"true"`
	Items  []RuleBatchItem `json:"items" label:"按选择顺序返回的结果" required:"true"`
}

func (in RuleBatchInput) validate() *httpx.FieldErrors {
	var fe httpx.FieldErrors
	if len(in.Items) < 1 || len(in.Items) > 200 {
		fe.Add("items", "请选择 1 至 200 个接口")
		return &fe
	}
	seen := map[string]bool{}
	for i, item := range in.Items {
		if item.ID == "" || strings.TrimSpace(item.ID) != item.ID || strings.ContainsAny(item.ID, "\r\n\x00") || seen[item.ID] {
			fe.Add(fmt.Sprintf("items[%d].id", i), "规则编号无效或重复")
		}
		if item.Revision < 1 {
			fe.Add(fmt.Sprintf("items[%d].revision", i), "请选择当前修订")
		}
		seen[item.ID] = true
	}
	switch in.Action {
	case "grant":
		if in.NeedAuthorize == nil || !*in.NeedAuthorize {
			fe.Add("needAuthorize", "请确认启用调用授权")
		}
		if len(in.AuthAppIDs) == 0 {
			fe.Add("authAppIds", "请指定需要追加授权的应用")
		}
		validateRuleAuthFields(&fe, in.Items[0].ID, RuleAuthInput{AuthAppIDs: in.AuthAppIDs}, nil, nil)
	case "delete":
		if in.NeedAuthorize != nil || in.AuthAppIDs != nil {
			fe.Add("action", "删除不能同时修改授权")
		}
	default:
		fe.Add("action", "请选择追加授权或删除")
	}
	return &fe
}

// Recheck the original credential after waiting for the write locks.
func ruleBatchCredential(r *http.Request, tx *sql.Tx, actor string) error {
	ctx := r.Context()
	var n int
	err := sql.ErrNoRows
	if raw, ok := token.IsIAMBearerToken(r.Header.Get("Authorization")); ok {
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM iam_tokens WHERE token_hash=$1 AND owner_id=$2 AND owner_type='user'
 AND revoked_at IS NULL AND expires_at>clock_timestamp() FOR SHARE`, store.TokenDigest(raw), actor).Scan(&n)
	} else if c, e := r.Cookie(httpx.SessionCookieName); e == nil {
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM iam_sessions WHERE token_hash=$1 AND user_id=$2 AND expires_at>clock_timestamp()
 AND last_seen_at>clock_timestamp()-(COALESCE((SELECT idle_timeout_minutes FROM iam_auth_settings WHERE id='default'),30)*interval '1 minute') FOR SHARE`, store.TokenDigest(c.Value), actor).Scan(&n)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return &httpx.ReleaseError{Status: 401, Message: "会话已失效，请重新登录"}
	}
	return err
}

func (s *NativeService) batchRules(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var in RuleBatchInput
	if !httpx.Decode(w, r, &in) {
		return
	}
	if fe := in.validate(); fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	ctx, env := r.Context(), r.PathValue("project")
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if err = store.LockReleaseProject(ctx, tx, env); err != nil {
		httpx.InternalError(w, err)
		return
	}
	out := RuleBatchResult{Action: in.Action}
	err = s.runEnvTx(ctx, tx, env, false, func(_ string) error {
		// Acquire all row locks before the final authorization and version check.
		locked := map[string]lockedRule{}
		ids := make([]string, len(in.Items))
		for i, item := range in.Items {
			ids[i] = item.ID
		}
		sort.Strings(ids)
		for _, id := range ids {
			var old lockedRule
			err := tx.QueryRowContext(ctx, `SELECT revision,need_authorize,auth_app_ids FROM gateway_rules
    WHERE id=$1 AND rule_kind='api' AND (project_id='' OR project_id=$2) FOR UPDATE`, id, env).Scan(&old.revision, &old.enabled, &old.apps)
			if err != nil {
				return err
			}
			locked[id] = old
		}
		if err := lockRuleBatchActor(r, tx, env, actor.ID); err != nil {
			return err
		}
		for _, sel := range in.Items {
			if locked[sel.ID].revision != sel.Revision {
				return httpx.ReleaseConflict("所选接口修订已变化，请刷新后重新选择")
			}
		}
		for _, sel := range in.Items {
			result, err := applySelectedRule(r, tx, in, sel, locked[sel.ID], actor.ID)
			if err != nil {
				return err
			}
			out.Items = append(out.Items, result)
		}
		return nil
	})
	if errors.Is(err, ErrEnvNotInitialized) {
		err = sql.ErrNoRows
	}
	if err == nil {
		for _, v := range out.Items {
			if !v.Changed {
				continue
			}
			previous := v.Revision
			if in.Action == "grant" {
				previous--
			}
			err = audit.RecordEnv(ctx, tx, audit.Event{ProjectID: env, ActorID: actor.ID, Action: "gateway.rule.batch." + in.Action, ResourceType: "gateway.rule", ResourceID: v.ID, Detail: map[string]any{"previousRevision": previous, "revision": v.Revision, "changed": true}})
			if err != nil {
				break
			}
		}
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	httpx.WriteJSON(w, 200, out)
}

func lockRuleBatchActor(r *http.Request, tx *sql.Tx, env, user string) error {
	ctx := r.Context()
	var admin bool
	if err := tx.QueryRowContext(ctx, "SELECT is_admin FROM iam_users WHERE id=$1 AND account_status='active' FOR SHARE", user).Scan(&admin); err != nil {
		return err
	}
	if !admin {
		var one int
		if err := tx.QueryRowContext(ctx, "SELECT 1 FROM iam_memberships WHERE user_id=$1 AND project_id=$2 FOR SHARE", user, env).Scan(&one); err != nil {
			return err
		}
	}
	d, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{SubjectType: perm.SubjectUser, SubjectID: user, Permission: perm.PermGatewayRuleWrite, ScopeType: perm.ScopeEnvironment, EnvID: env})
	if err != nil {
		return err
	}
	if !d.Allowed {
		return &httpx.ReleaseError{Status: 403, Message: "当前成员级别无此操作权限"}
	}
	return ruleBatchCredential(r, tx, user)
}

type lockedRule struct {
	revision int
	enabled  bool
	apps     []byte
}

func applySelectedRule(r *http.Request, tx *sql.Tx, in RuleBatchInput, sel RuleSelection, prior lockedRule, user string) (RuleBatchItem, error) {
	ctx := r.Context()
	result := RuleBatchItem{ID: sel.ID, Revision: sel.Revision, Changed: true}
	if in.Action == "delete" {
		var id string
		err := tx.QueryRowContext(ctx, "DELETE FROM gateway_rules WHERE id=$1 AND rule_kind='api' AND revision=$2 RETURNING id", sel.ID, sel.Revision).Scan(&id)
		return result, err
	}
	// Preserve existing application metadata verbatim. Never rebuild unrelated
	// authorizations or change service-account grants in an application batch.
	var existing []struct {
		App string `json:"appid"`
	}
	if json.Unmarshal(prior.apps, &existing) != nil || existing == nil {
		return result, httpx.ReleaseConflict("原应用授权无法识别，请先核对接口")
	}
	seen := map[string]bool{}
	for _, v := range existing {
		seen[v.App] = true
	}
	now := time.Now().Format("2006-01-02 15:04:05")
	added := []map[string]string{}
	for _, raw := range in.AuthAppIDs {
		id := strings.TrimSpace(raw)
		if !seen[id] {
			added = append(added, map[string]string{"appid": id, "createdTime": now})
			seen[id] = true
		}
	}
	if len(added) == 0 && prior.enabled {
		result.Changed = false
		return result, nil
	}
	if len(existing)+len(added) > maxRuleAuthPrincipals {
		return result, httpx.ReleaseConflict("追加后授权应用超过 200 个")
	}
	extra, err := json.Marshal(added)
	if err != nil {
		return result, err
	}
	err = tx.QueryRowContext(ctx, `UPDATE gateway_rules SET need_authorize=true,
 auth_app_ids=auth_app_ids || $2::jsonb,
 legacy_payload=legacy_payload || jsonb_build_object('authAppids',auth_app_ids || $2::jsonb,'needAuthorize',true,'lastUpdateBy',$3::text,'lastUpdateDate',$4::text),
 updated_by=$3,updated_date_text=$4,revision=revision+1,updated_at=now()
 WHERE id=$1 AND rule_kind='api' AND revision=$5 RETURNING revision`, sel.ID, extra, user, now, sel.Revision).Scan(&result.Revision)
	return result, err
}
