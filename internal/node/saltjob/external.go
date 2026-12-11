package saltjob

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"hiops/internal/httpx"
	"hiops/internal/node/salt"
	"net/http"
	"strconv"
	"time"
)

type saltScope struct {
	Native   []string         `json:"nodes"`
	External map[string]int64 `json:"salt"`
}

func (s saltScope) Local() map[string]bool {
	nodes := make(map[string]bool, len(s.Native))
	for _, id := range s.Native {
		nodes[id] = true
	}
	return nodes
}

func (s saltScope) Encode() string {
	var payload any = s.Native
	if len(s.External) > 0 {
		payload = s
	}
	raw, _ := json.Marshal(payload)
	return base64.RawURLEncoding.EncodeToString(raw)
}

type saltObservation struct {
	native   []agentTarget
	external []salt.SaltTarget
}

func (a originalAgentAPI) ReadSaltObservation(r *http.Request, targets []string, allowed *saltScope) (saltObservation, error) {
	var result saltObservation
	tx, err := a.OriginalAgentTx(r)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	ctx, env, app := r.Context(), a.server.LegacyProject(), a.server.LegacyAppID()
	// Resolve the control relation before the business search path is isolated.
	var controlSchema string
	if err := tx.QueryRowContext(ctx, `SELECT n.nspname FROM pg_catalog.pg_class c
 JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE c.oid='node_agents'::pg_catalog.regclass`).Scan(&controlSchema); err != nil {
		return result, err
	}
	load := func(value string) ([]salt.SaltTarget, error) {
		var out []salt.SaltTarget
		err := a.server.RoleEnvironmentSQL(ctx, tx, env, func() error {
			var e error
			out, e = salt.SaltTargets(ctx, tx, controlSchema, env, app, value)
			return e
		})
		return out, err
	}
	if len(targets) == 0 {
		// An unscoped legacy login still permits current native nodes. The
		// external half records this exact set of currently authorized grants.
		result.external, err = load("")
		if err != nil {
			return result, err
		}
		if len(result.external) > salt.MaxSaltTargets {
			return result, &httpx.ReleaseError{Status: 422, Message: "外部 Salt 主机超过 32 条，请指定确切的 hostList"}
		}
		return result, tx.Commit()
	}
	var native map[string]bool
	if allowed != nil {
		native = allowed.Local()
	}
	seen := map[string]bool{}
	for _, value := range targets {
		if !ValidSaltSelector(value) {
			return result, &httpx.ReleaseError{Status: 422, Message: "节点必须是确切登记编号、主机名或地址"}
		}
		node, err := LookupOriginalAgent(r, tx, env, value)
		switch {
		case err == nil:
			if !node.Enabled {
				return result, &httpx.ReleaseError{Status: 404, Message: "当前环境未登记此可用节点"}
			}
			if allowed != nil && len(native) > 0 && !native[node.ID] ||
				allowed != nil && len(native) == 0 && len(allowed.External) > 0 && allowed.Native == nil {
				return result, &httpx.ReleaseError{Status: 403, Message: "节点不属于此令牌的登记范围"}
			}
			if seen[node.ID] {
				return result, &httpx.ReleaseError{Status: 422, Message: "节点绑定重复"}
			}
			seen[node.ID] = true
			result.native = append(result.native, node)
		case errors.Is(err, sql.ErrNoRows):
			if allowed != nil && len(allowed.External) == 0 {
				return result, &httpx.ReleaseError{Status: 404, Message: "当前环境未登记此可用节点"}
			}
			external, err := load(value)
			if errors.Is(err, salt.ErrSaltTargetAmbiguous) {
				return result, &httpx.ReleaseError{Status: 409, Message: "主机的 Salt 绑定有歧义"}
			}
			if err != nil {
				return result, err
			}
			if len(external) == 0 {
				if allowed != nil {
					return result, &httpx.ReleaseError{Status: 403, Message: "外部节点未获授权或绑定已解除"}
				}
				return result, &httpx.ReleaseError{Status: 404, Message: "当前应用未登记该主机的外部 Salt 绑定"}
			}
			target := external[0]
			if allowed != nil {
				rev, exists := allowed.External[target.Grant]
				if !exists {
					return result, &httpx.ReleaseError{Status: 403, Message: "外部节点不属于此令牌的登记范围"}
				}
				if rev != target.Master.Revision {
					return result, &httpx.ReleaseError{Status: 409, Message: "Salt 主控配置已变更，请重新登录"}
				}
			}
			if seen[target.Grant] {
				return result, &httpx.ReleaseError{Status: 422, Message: "节点绑定重复"}
			}
			seen[target.Grant] = true
			result.external = append(result.external, target)
		default:
			return result, err
		}
	}
	return result, tx.Commit()
}

// The caller has already authenticated and resolved these registrations. An
// in-flight read can finish, but a changed scope cannot publish its result.
func (a originalAgentAPI) confirmSaltGrants(r *http.Request, targets []salt.SaltTarget) error {
	if len(targets) == 0 {
		return nil
	}
	snapshot := saltScope{External: make(map[string]int64, len(targets))}
	names := make([]string, 0, len(targets))
	for _, target := range targets {
		snapshot.External[target.Grant] = target.Master.Revision
		names = append(names, target.Name)
	}
	_, err := a.ReadSaltObservation(r, names, &snapshot)
	return err
}

func (a originalAgentAPI) UpstreamSaltScope(r *http.Request, observation saltObservation, explicit bool) (saltScope, error) {
	var result saltScope
	// nil represents an external-only explicit ticket, [] preserves the
	// original all-native behavior for an empty host list.
	if !explicit || len(observation.external) == 0 {
		result.Native = []string{}
	}
	for _, native := range observation.native {
		result.Native = append(result.Native, native.ID)
	}
	if len(observation.external) == 0 {
		return result, nil
	}
	ctx, cancel := contextWithSaltDeadline(r)
	defer cancel()
	masters := map[int64]bool{}
	result.External = make(map[string]int64, len(observation.external))
	for _, target := range observation.external {
		result.External[target.Grant] = target.Master.Revision
		if masters[target.Master.ID] {
			continue
		}
		if err := a.confirmSaltGrants(r, []salt.SaltTarget{target}); err != nil {
			return saltScope{}, err
		}
		if err := a.salt.Login(ctx, target.Master); err != nil {
			return saltScope{}, &httpx.ReleaseError{Status: 502, Message: "已登记 Salt 主控登录未确认"}
		}
		masters[target.Master.ID] = true
	}
	return result, a.confirmSaltGrants(r, observation.external)
}

func (a originalAgentAPI) ScopedSaltPing(w http.ResponseWriter, r *http.Request, targets []string, scope saltScope, client string) {
	observation, err := a.ReadSaltObservation(r, targets, &scope)
	if err != nil {
		OriginalAgentFailure(w, err)
		return
	}
	if len(observation.external) > 0 && client == "local_async" {
		OriginalAgentResult(w, 422, nil, "外部 Salt 仅支持同步心跳查询")
		return
	}
	results := httpx.PortalInput{}
	masters := map[string]string{}
	for _, node := range observation.native {
		results[node.Name] = node.Online
	}
	ctx, cancel := contextWithSaltDeadline(r)
	defer cancel()
	failed := false
	for _, target := range observation.external {
		if err := a.confirmSaltGrants(r, []salt.SaltTarget{target}); err != nil {
			OriginalAgentFailure(w, err)
			return
		}
		online, err := a.salt.Ping(ctx, target)
		if err != nil {
			failed = true
			continue
		}
		results[target.Name] = online
		if online {
			masters[target.Name] = strconv.FormatInt(target.Master.ID, 10)
		}
	}
	if err := a.confirmSaltGrants(r, observation.external); err != nil {
		OriginalAgentFailure(w, err)
		return
	}
	status, message := http.StatusOK, "success"
	if failed {
		status, message = http.StatusBadGateway, "部分已登记 Salt 节点的状态未确认"
	}
	data := []httpx.PortalInput{results}
	response := OriginalAgentEnvelope(status, data, message)
	if len(observation.external) != 0 {
		response["return"], response["masterIds"] = data, masters
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, status, response)
	if !failed {
		a.server.RecordLegacyAudit(r, "legacy.salt.test.ping", strconv.Itoa(len(results)))
	}
}

func contextWithSaltDeadline(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), 20*time.Second)
}
