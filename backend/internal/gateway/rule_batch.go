package gateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/lib/pq"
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

// Decode selections before taking write locks so invalid nested fields can be
// reported by their original index without partially applying the batch.
func decodeRuleSelections(body *httpx.JSONObject) []RuleSelection {
	const message = "请选择 1 至 200 个接口"
	entries, _ := httpx.JSONField[[]json.RawMessage](body, "items", message)
	if body.Bad("items") {
		return nil
	}
	if len(entries) < 1 || len(entries) > 200 {
		body.Reject("items", message)
		return nil
	}
	fe := &body.Errors
	items := make([]RuleSelection, len(entries))
	seen := make(map[string]bool, len(entries))
	allowed := map[string]bool{"id": true, "revision": true}
	for i, entry := range entries {
		prefix := fmt.Sprintf("items[%d]", i)
		fields, dups, ok := httpx.JSONMembers(entry)
		if !ok {
			fe.Add(prefix, "请选择接口并提供修订号")
			continue
		}
		rejectUnknownNestedFields(prefix, fields, allowed, fe)
		item := &items[i]
		if dups["id"] || json.Unmarshal(fields["id"], &item.ID) != nil || item.ID == "" || strings.TrimSpace(item.ID) != item.ID || strings.ContainsAny(item.ID, "\r\n\x00") || seen[item.ID] {
			fe.Add(prefix+".id", "规则编号无效或重复")
		}
		if dups["revision"] || json.Unmarshal(fields["revision"], &item.Revision) != nil || item.Revision < 1 {
			fe.Add(prefix+".revision", "修订号须为正整数且不能重复填写")
		}
		seen[item.ID] = true
	}
	return items
}

func decodeRuleBatchInput(w http.ResponseWriter, r *http.Request) (RuleBatchInput, bool) {
	var in RuleBatchInput
	body, ok := httpx.ReadJSONObject(w, r, maxGatewayManageBodyBytes, false)
	if !ok {
		return in, false
	}
	body.Only("action", "items", "authAppIds", "needAuthorize")
	in.Action, _ = body.Text("action", "操作必须为字符串")
	in.NeedAuthorize, _ = httpx.JSONField[*bool](body, "needAuthorize", "开启调用授权必须为布尔值")
	in.AuthAppIDs = ruleStrings(body, "authAppIds", "已授权应用必须为字符串数组", "已授权应用标识必须为字符串")
	in.Items = decodeRuleSelections(body)
	switch in.Action {
	case "grant":
		if !body.Bad("needAuthorize") && (in.NeedAuthorize == nil || !*in.NeedAuthorize) {
			body.Reject("needAuthorize", "请确认启用调用授权")
		}
		if !body.Bad("authAppIds") && len(in.AuthAppIDs) == 0 {
			body.Reject("authAppIds", "请指定需要追加授权的应用")
		}
		validateRulePrincipals(body, in.AuthAppIDs)
	case "delete":
		if in.NeedAuthorize != nil || in.AuthAppIDs != nil {
			body.Reject("action", "删除不能同时修改授权")
		}
	default:
		if !body.Bad("action") {
			body.Reject("action", "请选择追加授权或删除")
		}
	}
	return in, body.OK(w)
}

func (s *NativeService) batchRules(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	in, ok := decodeRuleBatchInput(w, r)
	if !ok {
		return
	}
	ctx, env := r.Context(), r.PathValue("environment")
	out := RuleBatchResult{Action: in.Action, Items: make([]RuleBatchItem, 0, len(in.Items))}
	err := store.Write(ctx, s.DB, func(tx *sql.Tx) error {
		if err := store.LockActiveEnvironment(ctx, tx, env); err != nil {
			return err
		}
		return applyRuleBatch(r, tx, env, actor.ID, in, &out)
	})
	if err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	httpx.WriteJSON(w, 200, out)
}

func applyRuleBatch(r *http.Request, tx *sql.Tx, env, actor string, in RuleBatchInput, out *RuleBatchResult) error {
	ctx := r.Context()
	events := make([]audit.Event, 0, len(in.Items))
	// Acquire all row locks before the final authorization and version check.
	locked := make(map[string]lockedRule, len(in.Items))
	ids := make([]string, len(in.Items))
	for i, item := range in.Items {
		ids[i] = item.ID
	}
	err := store.EachRow(ctx, tx, func(row *sql.Rows) error {
		var id string
		var old lockedRule
		if err := row.Scan(&id, &old.revision, &old.enabled, pq.Array(&old.apps)); err != nil {
			return err
		}
		locked[id] = old
		return nil
	}, `SELECT id,revision,need_authorize,auth_app_ids FROM gateway_rules
 WHERE id=ANY($1) AND rule_kind='api' AND environment_id=$2
 ORDER BY id COLLATE "C" FOR UPDATE`, pq.Array(ids), env)
	if err != nil {
		return err
	}
	if len(locked) != len(ids) {
		return sql.ErrNoRows
	}
	if err := lockRuleBatchActor(r, tx, env, actor); err != nil {
		return err
	}
	for _, sel := range in.Items {
		if locked[sel.ID].revision != sel.Revision {
			return httpx.ReleaseConflict("所选接口修订已变化，请刷新后重新选择")
		}
	}
	changes := make([]ruleWrite, 0, len(in.Items))
	for _, sel := range in.Items {
		item := RuleBatchItem{ID: sel.ID, Revision: sel.Revision, Changed: true}
		change := ruleWrite{RuleSelection: sel}
		if in.Action == "grant" {
			prior := locked[sel.ID]
			change.Apps = appendRuleApps(prior.apps, in.AuthAppIDs)
			if len(change.Apps) > maxRuleAuthPrincipals {
				return httpx.ReleaseConflict("追加后授权应用超过 200 个")
			}
			item.Changed = !prior.enabled || len(change.Apps) != len(prior.apps)
			if item.Changed {
				item.Revision++
			}
		}
		out.Items = append(out.Items, item)
		if !item.Changed {
			continue
		}
		changes = append(changes, change)
		events = append(events, audit.Event{
			ProjectID: env, ActorID: actor, Action: "gateway.rule.batch." + in.Action,
			ResourceType: "gateway.rule", ResourceID: item.ID,
			Detail: map[string]any{"previousRevision": sel.Revision, "revision": item.Revision, "changed": true},
		})
	}
	if err := writeRuleBatch(ctx, tx, env, in.Action, actor, changes); err != nil {
		return err
	}
	return audit.RecordEnvBatch(ctx, tx, events)
}

func lockRuleBatchActor(r *http.Request, tx *sql.Tx, env, user string) error {
	ctx := r.Context()
	var admin bool
	if err := tx.QueryRowContext(ctx, "SELECT is_admin FROM iam_users WHERE id=$1 AND account_status='active' FOR SHARE", user).Scan(&admin); err != nil {
		return err
	}
	if !admin {
		var one int
		if err := tx.QueryRowContext(ctx, "SELECT 1 FROM iam_memberships WHERE user_id=$1 AND environment_id=$2 FOR SHARE", user, env).Scan(&one); err != nil {
			return err
		}
	}
	d, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{SubjectID: user, Permission: perm.PermGatewayRuleWrite, ScopeType: perm.ScopeEnvironment, EnvID: env})
	if err != nil {
		return err
	}
	if !d.Allowed {
		return &httpx.ReleaseError{Status: 403, Message: "当前成员级别无此操作权限"}
	}
	return token.Recheck(r, tx, user)
}

type lockedRule struct {
	revision int
	enabled  bool
	apps     []string
}

// 单条保存与批量追加使用同一套标识，保留首次出现的顺序。
func appendRuleApps(existing, extra []string) []string {
	apps := make([]string, 0, len(existing)+len(extra))
	seen := make(map[string]bool, cap(apps))
	for _, list := range [][]string{existing, extra} {
		for _, raw := range list {
			id := strings.TrimSpace(raw)
			if !seen[id] {
				seen[id] = true
				apps = append(apps, id)
			}
		}
	}
	return apps
}

type ruleWrite struct {
	RuleSelection
	Apps []string `json:"apps,omitempty"`
}

func writeRuleBatch(ctx context.Context, tx *sql.Tx, env string, action, user string, changes []ruleWrite) error {
	if len(changes) == 0 {
		return nil
	}
	data, err := json.Marshal(changes)
	if err != nil {
		return err
	}
	var result sql.Result
	if action == "delete" {
		result, err = tx.ExecContext(ctx, `DELETE FROM gateway_rules g
 USING jsonb_to_recordset($2::jsonb) AS r(id text,revision int)
 WHERE g.environment_id=$1 AND g.id=r.id AND g.rule_kind='api' AND g.revision=r.revision`, env, string(data))
	} else {
		result, err = tx.ExecContext(ctx, `UPDATE gateway_rules g
 SET need_authorize=true,auth_app_ids=r.apps,updated_by=$3,revision=g.revision+1,updated_at=clock_timestamp()
 FROM jsonb_to_recordset($2::jsonb) AS r(id text,revision int,apps text[])
 WHERE g.environment_id=$1 AND g.id=r.id AND g.rule_kind='api' AND g.revision=r.revision`, env, string(data), user)
	}
	return store.RequireRows(result, err, len(changes))
}
