package platform

import (
	"crypto/hmac"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const basementTicketPrefix = "basement:"

type basementGrant struct {
	target   directBasementTarget
	revision string
}

type basementScope struct {
	Provider string            `json:"provider"`
	Assets   map[string]string `json:"assets"`
}

func (a originalAgentAPI) directBasement(r *http.Request) (*DirectBasement, error) {
	env := r.PathValue("project")
	b := a.server.platformServer().options.DirectBasement[env]
	if b == nil || env != a.server.legacyProject() || a.server.legacyAppID() != b.config.AppID ||
		r.Header.Get("ops-appid") != b.config.AppID {
		return nil, &releaseError{422, "当前环境和应用尚未登记直接 Basement 连接"}
	}
	return b, nil
}

func (a originalAgentAPI) basementGrants(r *http.Request, b *DirectBasement, names []string, scope *basementScope) ([]basementGrant, error) {
	tx, err := a.originalAgentTx(r)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	targets := b.config.Targets
	explicit := len(names) != 0
	if explicit {
		targets = nil
		seen := map[string]bool{}
		for _, name := range names {
			var found directBasementTarget
			for _, target := range b.config.Targets {
				if target.Name == name || target.Address == name || target.AssetID == name {
					found = target
					break
				}
			}
			if found.AssetID == "" {
				return nil, &releaseError{403, "未获授权的 Basement 目标"}
			}
			if seen[found.AssetID] {
				return nil, &releaseError{422, "Basement 目标重复"}
			}
			seen[found.AssetID] = true
			targets = append(targets, found)
		}
	}
	project, app := r.PathValue("project"), b.config.AppID
	var grants []basementGrant
	// Keep the central node lookup outside the environment-only SQL path.
	for _, target := range targets {
		var native bool
		err := tx.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM nodes
 WHERE project_id=$1 AND (lower(name)=lower($2) OR address=$3))`, project, target.Name, target.Address).Scan(&native)
		if err != nil {
			return nil, err
		}
		if native {
			if explicit {
				return nil, &releaseError{409, "Basement 目标已由本环境 Go 节点管理"}
			}
			continue
		}
		grants = append(grants, basementGrant{target: target})
	}
	candidates := grants
	grants = nil
	err = a.server.roleEnvironmentSQL(r.Context(), tx, project, func() error {
		for _, candidate := range candidates {
			target := candidate.target
			if scope != nil && scope.Assets[target.AssetID] == "" {
				return &releaseError{403, "Basement 目标不属于此令牌范围"}
			}
			var revision string
			err := tx.QueryRowContext(r.Context(), `SELECT h.xmin::text FROM legacy_cmdb_documents h
 WHERE h.kind='cmdb_host_t' AND h.id=$1 AND h.payload->>'appid'=$2 AND h.payload->>'host_name'=$3 AND h.payload->>'host_innerip'=$4
 AND NOT EXISTS(SELECT 1 FROM legacy_cmdb_documents x WHERE x.kind=h.kind AND x.id<>h.id AND x.payload->>'appid'=$2
 AND (lower(x.payload->>'host_name')=lower($3) OR x.payload->>'host_innerip'=$4)) FOR SHARE OF h`,
				target.AssetID, app, target.Name, target.Address).Scan(&revision)
			if errors.Is(err, sql.ErrNoRows) {
				if explicit {
					return &releaseError{409, "Basement 目标的 CMDB 归属未确认"}
				}
				continue
			}
			if err != nil {
				return err
			}
			if scope != nil && scope.Assets[target.AssetID] != revision {
				return &releaseError{409, "Basement 目标的 CMDB 记录已变更，请重新登录"}
			}
			grants = append(grants, basementGrant{target: target, revision: revision})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(grants) == 0 {
		return nil, &releaseError{403, "当前应用没有可用的 Basement 目标"}
	}
	return grants, tx.Commit()
}

func basementScopeFor(b *DirectBasement, grants []basementGrant) basementScope {
	scope := basementScope{Provider: b.fingerprint, Assets: make(map[string]string, len(grants))}
	for _, grant := range grants {
		scope.Assets[grant.target.AssetID] = grant.revision
	}
	return scope
}

func (a originalAgentAPI) confirmBasement(r *http.Request, b *DirectBasement, grants []basementGrant) error {
	scope := basementScopeFor(b, grants)
	names := make([]string, len(grants))
	for i, grant := range grants {
		names[i] = grant.target.AssetID
	}
	_, err := a.basementGrants(r, b, names, &scope)
	return err
}

func (a originalAgentAPI) issueBasement(w http.ResponseWriter, r *http.Request, hosts []string) {
	if len(hosts) > 32 {
		originalAgentResult(w, 422, nil, "Basement 目标超过 32 条")
		return
	}
	b, err := a.directBasement(r)
	if err != nil {
		originalAgentFailure(w, err)
		return
	}
	grants, err := a.basementGrants(r, b, hosts, nil)
	if err != nil {
		originalAgentFailure(w, err)
		return
	}
	ctx, cancel := contextWithSaltDeadline(r)
	defer cancel()
	confirm := func() error { return a.confirmBasement(r, b, grants) }
	if _, err := b.upstreamToken(ctx, confirm, basementCredential{}); err != nil {
		basementFailure(w, err)
		return
	}
	if err := confirm(); err != nil {
		originalAgentFailure(w, err)
		return
	}
	now := time.Now().Unix()
	raw, _ := json.Marshal(basementScopeFor(b, grants))
	proof := a.saltProof(r, now+120, basementTicketPrefix+base64.RawURLEncoding.EncodeToString(raw))
	if proof == "" {
		originalAgentResult(w, 401, nil, "本地会话无效")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, portalInput{"return": []portalInput{{"start": now, "expire": now + 120, "token": proof,
		"eauth": "liveops", "user": r.Header.Get("userid"), "perms": []string{"test.ping"}}}})
	a.server.recordLegacyAudit(r, "legacy.salt.login", "basement")
}

func (a originalAgentAPI) basementTicket(r *http.Request, token string, b *DirectBasement) (basementScope, bool) {
	var scope basementScope
	if len(token) > 16<<10 {
		return scope, false
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 || !strings.HasPrefix(parts[1], basementTicketPrefix) {
		return scope, false
	}
	expires, err := strconv.ParseInt(parts[0], 10, 64)
	now := time.Now().Unix()
	if err != nil || expires <= now || expires > now+120 ||
		!hmac.Equal([]byte(token), []byte(a.saltProof(r, expires, parts[1]))) {
		return scope, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(parts[1], basementTicketPrefix))
	if err != nil || json.Unmarshal(raw, &scope) != nil || scope.Provider != b.fingerprint || len(scope.Assets) == 0 || len(scope.Assets) > 32 {
		return scope, false
	}
	return scope, true
}

func (a originalAgentAPI) directBasementPing(w http.ResponseWriter, r *http.Request, token, client, function string, rawTargets json.RawMessage, hasArgs bool) {
	if function != "test.ping" || (client != "" && client != "local") || hasArgs {
		originalAgentResult(w, 422, nil, "Basement 仅支持固定的同步心跳查询")
		return
	}
	b, err := a.directBasement(r)
	if err != nil {
		originalAgentFailure(w, err)
		return
	}
	scope, valid := a.basementTicket(r, token, b)
	if !valid {
		originalAgentResult(w, 401, nil, "Basement 本地令牌无效或已过期")
		return
	}
	names, err := originalSaltTargets(rawTargets)
	if err != nil {
		originalAgentFailure(w, err)
		return
	}
	grants, err := a.basementGrants(r, b, names, &scope)
	if err != nil {
		originalAgentFailure(w, err)
		return
	}
	ctx, cancel := contextWithSaltDeadline(r)
	defer cancel()
	values := portalInput{}
	for _, grant := range grants {
		confirm := func() error { return a.confirmBasement(r, b, []basementGrant{grant}) }
		online, err := b.fixedPing(ctx, grant.target, confirm)
		if err != nil {
			basementFailure(w, err)
			return
		}
		values[grant.target.Name] = online
	}
	if err := a.confirmBasement(r, b, grants); err != nil {
		originalAgentFailure(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, portalInput{"return": []portalInput{values}})
	a.server.recordLegacyAudit(r, "legacy.basement.test.ping", strconv.Itoa(len(values)))
}

func basementFailure(w http.ResponseWriter, err error) {
	if errors.Is(err, errDirectBasement) {
		originalAgentResult(w, 502, nil, "已登记 Basement 的结果未确认")
		return
	}
	originalAgentFailure(w, err)
}
