package host

import (
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"hiops/internal/cmdb/hostref"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

// move 把主机改成 status，返回有没有变。已退役改成别的状态就是恢复，节点和主机一起退役、一起恢复。
func (e *editor) move(v HostAssetView, status, reason string) (bool, error) {
	from := v.LifecycleStatus
	if from == status {
		return false, nil
	}
	action := "cmdb.host.lifecycle." + status
	v.LifecycleStatus, v.RetiredAt, v.RetireReason = status, nil, ""
	switch {
	case status == Retired:
		if err := e.retireNode(v); err != nil {
			return false, err
		}
		now := time.Now()
		action, v.RetiredAt, v.RetireReason = "cmdb.host.retire", &now, reason
	case from == Retired:
		if name, address, err := e.taken(v); err != nil {
			return false, err
		} else if name || address {
			return false, httpx.ReleaseConflict("已有同名或同地址的在用主机，不能恢复这台退役主机")
		}
		action = "cmdb.host.unretire"
	}
	if err := e.save(v); err != nil {
		return false, err
	}
	if from == Retired {
		if err := reviveNode(e.ctx, e.tx, e.scope.Env, v); err != nil {
			return false, err
		}
	}
	return true, e.audit(action, v, map[string]any{"name": v.HostName, "reason": reason, "from": from, "to": status})
}

// retireNode 在主机退役或删除前锁定关联节点，检查使用登记和在途任务。
func (e *editor) retireNode(v HostAssetView) error {
	if v.ActiveUse != nil {
		return httpx.ReleaseConflict("还有没归还的使用登记")
	}
	// 已持有环境和主机锁。等派发事务放开节点后，下一条查询才能看见刚入队的任务。
	var node string
	err := e.tx.QueryRowContext(e.ctx, `SELECT id FROM node_agents
 WHERE environment_id=$1 AND host_asset_id=$2 AND retired_at IS NULL FOR NO KEY UPDATE`, e.scope.Env, v.ID).Scan(&node)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	kind, err := hostref.PendingWork(e.ctx, e.tx, e.scope.Env, node)
	if err != nil {
		return err
	}
	if kind != "" {
		return httpx.ReleaseConflict("还有没跑完的" + kind)
	}
	return store.RequireOne(e.tx.ExecContext(e.ctx, `UPDATE node_agents SET retired_at=now()
 WHERE environment_id=$1 AND host_asset_id=$2 AND id=$3 AND retired_at IS NULL`, e.scope.Env, v.ID, node))
}

func (a API) lifecycle(w http.ResponseWriter, r *http.Request) {
	var in HostsLifecycleRequest
	var result HostBatchResult
	if a.edit(w, r, &in, func(fields *httpx.FieldErrors) {
		in.check(fields, "变更")
		if !slices.Contains([]string{Planned, Active, Maintenance, Retired}, in.Status) {
			fields.Add("status", "请选择要改成的生命周期")
		}
		if in.Reason = strings.TrimSpace(in.Reason); !httpx.ChangeReason(in.Reason) {
			fields.Add("reason", "原因不能超过 2400 字节，也不能含空字符")
		}
	}, func(e *editor) (err error) {
		result, err = e.each(in.Hosts, "都没有变更", func(host HostAssetView) (bool, error) { return e.move(host, in.Status, in.Reason) })
		return err
	}) {
		httpx.WriteJSON(w, http.StatusOK, result)
	}
}

// remove 标记删除一批主机（决策 D59）：数据留着，别处都看不到了，名称和地址可以再登记。
func (a API) remove(w http.ResponseWriter, r *http.Request) {
	var in HostsRequest
	var result HostBatchResult
	if a.edit(w, r, &in, func(fields *httpx.FieldErrors) { in.check(fields, "删除") }, func(e *editor) (err error) {
		result, err = e.each(in.Hosts, "都没有删除", func(host HostAssetView) (bool, error) {
			if err := e.retireNode(host); err != nil {
				return false, err
			}
			if err := store.RequireOne(e.tx.ExecContext(e.ctx, `UPDATE cmdb_hosts SET deleted_at=now() WHERE environment_id=$1 AND id=$2`, e.scope.Env, host.ID)); err != nil {
				return false, err
			}
			return true, e.audit("cmdb.host.delete", host, map[string]any{"name": host.HostName, "address": host.Address})
		})
		return err
	}) {
		httpx.WriteJSON(w, http.StatusOK, result)
	}
}
