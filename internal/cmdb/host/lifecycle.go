package host

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/httpx"
	"hiops/internal/iam/token"
	"hiops/internal/store"
)

// change 在一个事务里改主机：先拿锁、复核权限，再执行 do。
func change(w http.ResponseWriter, r *http.Request, scope catalog.Scope, do func(*sql.Tx) error) bool {
	return scope.Write(w, r, missingHost, func(tx *sql.Tx) error {
		if err := admit(r, tx, scope); err != nil {
			return err
		}
		return do(tx)
	})
}

// admit 让改主机的请求排队：发布、退役、删除、登记使用拿的是同一把锁。等到锁以后重新查环境、
// 成员和登录状态，不用排队之前看到的结果。
func admit(r *http.Request, tx *sql.Tx, scope catalog.Scope) error {
	ctx, actor := r.Context(), scope.Actor
	if err := store.LockReleaseProject(ctx, tx, scope.Env); err != nil {
		return err
	}
	if err := catalog.CatalogLock(ctx, tx, scope.App); err != nil {
		return err
	}
	var admin bool
	err := tx.QueryRowContext(ctx, `SELECT u.is_admin FROM iam_users u JOIN env_environments e ON e.id=$1
 JOIN env_storages s ON s.environment_id=e.id AND s.namespace=current_schema()
 WHERE u.id=$2 AND u.account_status='active' AND e.deleted_at IS NULL AND NOT e.maintenance_readonly
 AND to_regclass('cmdb_instances')=to_regclass(quote_ident(s.namespace)||'.cmdb_instances')
 FOR SHARE OF u,e,s`, scope.Env, actor.ID).Scan(&admin)
	if errors.Is(err, sql.ErrNoRows) || actor.SubjectType == store.SubjectTypeServiceAccount {
		return &httpx.ReleaseError{Status: 403, Message: "当前环境或账号不可用"}
	}
	if err != nil {
		return err
	}
	if !admin {
		var level string
		err = tx.QueryRowContext(ctx, `SELECT level FROM iam_memberships WHERE project_id=$1 AND user_id=$2 FOR SHARE`, scope.Env, actor.ID).Scan(&level)
		if errors.Is(err, sql.ErrNoRows) {
			return &httpx.ReleaseError{Status: 404, Message: "环境不存在"}
		}
		if err != nil {
			return err
		}
		if level != "manage" && level != "operate" {
			return &httpx.ReleaseError{Status: 403, Message: "当前成员无权修改主机"}
		}
	}
	var ok bool
	if raw, bearer := token.IsIAMBearerToken(r.Header.Get("Authorization")); bearer {
		err = tx.QueryRowContext(ctx, `SELECT true FROM iam_tokens WHERE owner_type='user' AND owner_id=$1 AND token_hash=$2
 AND revoked_at IS NULL AND expires_at>clock_timestamp() FOR SHARE`, actor.ID, store.TokenDigest(raw)).Scan(&ok)
	} else if cookie, e := r.Cookie(httpx.SessionCookieName); e == nil && actor.SubjectType != store.SubjectTypePersonalToken {
		err = tx.QueryRowContext(ctx, `SELECT true FROM iam_sessions WHERE user_id=$1 AND token_hash=$2
 AND expires_at>clock_timestamp() AND last_seen_at>clock_timestamp()-(coalesce(
 (SELECT idle_timeout_minutes FROM iam_auth_settings WHERE id='default'),30)*interval '1 minute') FOR SHARE`, actor.ID, store.TokenDigest(cookie.Value)).Scan(&ok)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if !ok {
		return &httpx.ReleaseError{Status: 401, Message: "认证已失效，请重新登录"}
	}
	return nil
}

// lockHosts 锁住并读出这些主机，顺序和 ids 一样。有一台不存在就整批不做。
func lockHosts(ctx context.Context, tx *sql.Tx, app string, ids []string) ([]catalog.Doc, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,payload FROM cmdb_instances WHERE kind=$1 AND payload->>'appid'=$2 AND id=ANY($3) ORDER BY id FOR UPDATE`,
		catalog.HostKind, app, pq.Array(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := map[string]catalog.Doc{}
	for rows.Next() {
		var id string
		var raw []byte
		var host catalog.Doc
		if err = rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(raw, &host); err != nil {
			return nil, err
		}
		found[id] = host
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	hosts := make([]catalog.Doc, 0, len(ids))
	for _, id := range ids {
		if host := found[id]; host != nil {
			hosts = append(hosts, host)
		}
	}
	if missing := len(ids) - len(hosts); missing > 0 {
		if len(ids) == 1 {
			return nil, sql.ErrNoRows
		}
		return nil, catalog.NewRejected(http.StatusNotFound, fmt.Sprintf("有 %d 台主机不存在或已删除，请刷新后重试", missing))
	}
	return hosts, nil
}

func checkRevision(host catalog.Doc, expected int) error {
	if expected != 0 && hostRevision(host) != expected {
		return httpx.ReleaseConflict("主机修订已变化，请刷新后重试")
	}
	return nil
}

// saveHost 保存改过的主机，修订号加一。
func saveHost(ctx context.Context, tx *sql.Tx, actor string, host catalog.Doc) error {
	host["revision"] = hostRevision(host) + 1
	catalog.AssetChanges(host, actor, false)
	return catalog.Persist(ctx, tx, catalog.HostKind, host, true)
}

// eachHost 对一批主机做同一件事。有主机现在不能做时收齐原因一起报，整批都不改；
// undone 是“都没有退役”这样的结尾。
func eachHost(hosts []catalog.Doc, undone string, do func(catalog.Doc) error) error {
	var blocked []string
	for _, host := range hosts {
		err := do(host)
		var refused *httpx.ReleaseError
		if errors.As(err, &refused) && refused.Status == http.StatusConflict {
			blocked = append(blocked, host.Str("host_name")+"："+refused.Message)
			continue
		}
		if err != nil {
			return err
		}
	}
	if len(blocked) == 0 {
		return nil
	}
	total := len(blocked)
	text := strings.Join(blocked[:min(total, 5)], "；")
	if total > 5 {
		text += fmt.Sprintf("；等 %d 台", total)
	}
	return httpx.ReleaseConflict(text + "。这一批" + undone)
}

// move 把主机改成 status，返回有没有变。已退役改成别的状态就是恢复。
func move(ctx context.Context, tx *sql.Tx, scope catalog.Scope, host catalog.Doc, status, reason string) (bool, error) {
	from := catalog.NormalizeHostLifecycle(host.Str("lifecycle_status"))
	wasRetired, retire := catalog.IsHostDocRetired(host), status == catalog.HostLifecycleRetired
	if retire && !wasRetired {
		blocked, err := busyReason(ctx, tx, scope.Env, host, "退役")
		if err != nil {
			return false, err
		}
		if blocked != "" {
			return false, httpx.ReleaseConflict(blocked)
		}
	}
	if wasRetired && !retire {
		from = catalog.HostLifecycleRetired
		if other, err := otherHost(ctx, tx, scope.App, host.Str("host_name"), host.Str("host_innerip"), host.Str("id")); err != nil {
			return false, err
		} else if other != nil {
			return false, httpx.ReleaseConflict("已有同名或同地址的在用主机，不能恢复这台退役主机")
		}
	}
	// 节点和主机一起退役、一起恢复。上一次只改成了一半的，再做一次就补齐。
	revived, err := setChannelsRetired(ctx, tx, scope.Env, host, retire)
	if err != nil {
		return false, err
	}
	if wasRetired == retire && from == status && (retire || !revived) {
		return false, nil
	}
	action := "cmdb.host.lifecycle." + status
	for _, key := range []string{"retired_at", "retired_by", "retire_reason"} {
		delete(host, key)
	}
	switch {
	case retire:
		action = "cmdb.host.retire"
		host["retired_at"], host["retired_by"], host["retire_reason"] = time.Now().UTC().Format(time.RFC3339), scope.Actor.ID, reason
	case wasRetired || revived:
		action, from = "cmdb.host.unretire", catalog.HostLifecycleRetired
	}
	host["lifecycle_status"] = status
	if err = saveHost(ctx, tx, scope.Actor.ID, host); err != nil {
		return false, err
	}
	return true, scope.Audit(ctx, tx, action, host.Str("id"), map[string]any{"reason": reason, "revision": hostRevision(host), "from": from, "to": status})
}

func (a API) lifecycle(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	body, ok := httpx.ReadJSONObject(w, r, maxBodyBytes, false)
	if !ok {
		return
	}
	status := readLifecycle(body)
	reason := readReason(body, status == catalog.HostLifecycleRetired)
	revision := readRevision(body, false)
	body.Only("revision", "status", "reason")
	if !body.OK(w) {
		return
	}
	var host catalog.Doc
	if change(w, r, scope, func(tx *sql.Tx) error {
		hosts, err := lockHosts(r.Context(), tx, scope.App, []string{strings.TrimSpace(r.PathValue("hostId"))})
		if err != nil {
			return err
		}
		host = hosts[0]
		if err = checkRevision(host, revision); err != nil {
			return err
		}
		_, err = move(r.Context(), tx, scope, host, status, reason)
		return err
	}) {
		respond(w, r, scope, http.StatusOK, host)
	}
}

func (a API) batchLifecycle(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	body, ok := httpx.ReadJSONObject(w, r, maxBodyBytes, false)
	if !ok {
		return
	}
	ids, status := readIDs(body, "变更"), readLifecycle(body)
	reason := readReason(body, status == catalog.HostLifecycleRetired)
	body.Only("ids", "status", "reason")
	if !body.OK(w) {
		return
	}
	result := HostBatchResult{IDs: ids}
	if change(w, r, scope, func(tx *sql.Tx) error {
		hosts, err := lockHosts(r.Context(), tx, scope.App, ids)
		if err != nil {
			return err
		}
		return eachHost(hosts, "都没有变更", func(host catalog.Doc) error {
			changed, err := move(r.Context(), tx, scope, host, status, reason)
			if changed {
				result.Changed++
			}
			return err
		})
	}) {
		httpx.WriteJSON(w, http.StatusOK, result)
	}
}

// batchDelete 标记删除一批主机（页面设计「主机资产」批量操作条“删除”，决策 D59）。
// 主机行留在 cmdb_instances，类型从 cmdb_host_t 改成 cmdb_host_deleted，内容里加删除时间和删除人。
// 按 cmdb_host_t 读主机的地方（主机列表、业务树、执行目标、巡检、部署）都不再看到它，
// 名称和地址可以再登记。能不能删和退役用同一套占用检查；绑定的 hiops-agent 节点和旧台账一起标记退役，
// 免得节点还被当成执行目标。
func (a API) batchDelete(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	body, ok := httpx.ReadJSONObject(w, r, maxBodyBytes, false)
	if !ok {
		return
	}
	ids := readIDs(body, "删除")
	body.Only("ids")
	if !body.OK(w) {
		return
	}
	if change(w, r, scope, func(tx *sql.Tx) error {
		hosts, err := lockHosts(r.Context(), tx, scope.App, ids)
		if err != nil {
			return err
		}
		return eachHost(hosts, "都没有删除", func(host catalog.Doc) error { return remove(r.Context(), tx, scope, host) })
	}) {
		httpx.WriteJSON(w, http.StatusOK, DeleteHostsResult{Deleted: len(ids), IDs: ids})
	}
}

func remove(ctx context.Context, tx *sql.Tx, scope catalog.Scope, host catalog.Doc) error {
	blocked, err := busyReason(ctx, tx, scope.Env, host, "删除")
	if err != nil {
		return err
	}
	if blocked != "" {
		return httpx.ReleaseConflict(blocked)
	}
	id := host.Str("id")
	host["deleted_at"], host["deleted_by"] = time.Now().UTC().Format(time.RFC3339), scope.Actor.ID
	if err = saveHost(ctx, tx, scope.Actor.ID, host); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE cmdb_instances SET kind=$1 WHERE kind=$2 AND id=$3`, catalog.DeletedHostKind, catalog.HostKind, id); err != nil {
		return err
	}
	if _, err = setChannelsRetired(ctx, tx, scope.Env, host, true); err != nil {
		return err
	}
	return scope.Audit(ctx, tx, "cmdb.host.delete", host.Str("host_name"), map[string]any{"id": id, "address": host.Str("host_innerip")})
}
