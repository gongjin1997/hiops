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

	"hiops/internal/audit"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/httpx"
)

// 删除主机（P6-09，页面设计「主机资产」批量操作条“删除”，决策 D59）：标记删除，数据保留。
// 主机行留在 cmdb_instances，类型从 cmdb_host_t 改成 cmdb_host_deleted，内容里加删除时间和删除人。
// 按 cmdb_host_t 读主机的地方（主机列表、业务树、执行目标、Salt、巡检、部署）都不再看到它，
// 名称和地址可以再登记。能不能删和退役用同一套占用检查；绑定的 Go 节点和旧台账一起标记退役，
// 免得节点还被当成执行目标。一批里有一台不能删，整批都不删。

const maxHostDeleteBatch = 100

// DeleteHostsRequest is the request payload for POST /environments/{project}/hosts/batch-delete (P6-09).
type DeleteHostsRequest struct {
	IDs []string `json:"ids" label:"主机编号" desc:"要删除的主机编号，1 至 100 个，不能重复；有一台不能删时整批都不删" required:"true"`
}

// DeleteHostsResult is the response of POST /environments/{project}/hosts/batch-delete (P6-09).
type DeleteHostsResult struct {
	Deleted int      `json:"deleted" label:"删除台数" desc:"本次标记删除的主机数量"`
	IDs     []string `json:"ids" label:"主机编号" desc:"已标记删除的主机编号，顺序同请求"`
}

var allowedDeleteHostsFields = map[string]bool{"ids": true}

func decodeDeleteHostsRequest(w http.ResponseWriter, r *http.Request) ([]string, bool) {
	raw, dups, ok := decodeHostJSONObject(w, r, false)
	if !ok {
		return nil, false
	}
	var fe httpx.FieldErrors
	rejectUnknownHostFields(raw, allowedDeleteHostsFields, &fe)
	var ids []string
	switch val, exists := raw["ids"]; {
	case dups["ids"]:
		fe.Add("ids", "请求包含重复字段")
	case !exists || isHostJSONNull(val):
		fe.Add("ids", "请选择要删除的主机")
	case json.Unmarshal(val, &ids) != nil:
		fe.Add("ids", "主机编号必须为字符串数组")
	case len(ids) == 0:
		fe.Add("ids", "请选择要删除的主机")
	case len(ids) > maxHostDeleteBatch:
		fe.Add("ids", fmt.Sprintf("一次最多删除 %d 台主机", maxHostDeleteBatch))
	default:
		seen := make(map[string]bool, len(ids))
		for i, id := range ids {
			id = strings.TrimSpace(id)
			switch {
			case id == "" || len(id) > maxHostRefLen:
				fe.Add(fmt.Sprintf("ids[%d]", i), "主机编号无效")
			case seen[id]:
				fe.Add(fmt.Sprintf("ids[%d]", i), "主机编号重复")
			}
			seen[id] = true
			ids[i] = id
		}
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return nil, false
	}
	return ids, true
}

func (s *NativeService) handleDeleteHosts(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	ids, ok := decodeDeleteHostsRequest(w, r)
	if !ok {
		return
	}
	ctx, project := r.Context(), r.PathValue("project")
	hostDB, appID, err := s.ResolveHostDB(ctx, project)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	controlTx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer controlTx.Rollback()
	envTx := controlTx
	separateEnvTx := hostDB != s.DB
	if separateEnvTx {
		if envTx, err = hostDB.BeginTx(ctx, nil); err != nil {
			httpx.InternalError(w, err)
			return
		}
		defer envTx.Rollback()
	}
	if err = catalog.CatalogLock(ctx, envTx, appID); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err = DeleteHostsTx(ctx, controlTx, envTx, project, appID, actor.ID, ids); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	if separateEnvTx {
		if err = envTx.Commit(); err != nil {
			httpx.InternalError(w, err)
			return
		}
	}
	if err = controlTx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, DeleteHostsResult{Deleted: len(ids), IDs: ids})
}

// DeleteHostsTx marks the hosts deleted in one go. The caller holds the
// catalog lock; nothing is written unless every host can be deleted.
func DeleteHostsTx(ctx context.Context, controlTx, envTx *sql.Tx, project, app, actor string, ids []string) error {
	hosts := make([]catalog.Doc, 0, len(ids))
	missing := 0
	for _, id := range ids {
		var raw []byte
		err := envTx.QueryRowContext(ctx, `SELECT payload FROM cmdb_instances WHERE kind=$1 AND payload->>'appid'=$2 AND id=$3 FOR UPDATE`,
			catalog.HostKind, app, id).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			missing++
			continue
		}
		if err != nil {
			return err
		}
		var host catalog.Doc
		if err = json.Unmarshal(raw, &host); err != nil {
			return err
		}
		hosts = append(hosts, host)
	}
	if missing > 0 {
		return &httpx.ReleaseError{Status: http.StatusNotFound, Message: fmt.Sprintf("有 %d 台主机不存在或已删除，请刷新后重试", missing)}
	}
	var blocked []string
	for _, host := range hosts {
		reason, err := hostBusyReason(ctx, controlTx, envTx, project, app, host, "删除")
		if err != nil {
			return err
		}
		if reason != "" {
			blocked = append(blocked, host.Str("host_name")+"："+reason)
		}
	}
	if len(blocked) > 0 {
		return httpx.ReleaseConflict(blockedHostsMessage(blocked))
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for _, host := range hosts {
		id := host.Str("id")
		host["deleted_at"] = now
		host["deleted_by"] = actor
		host["revision"] = hostRevision(host) + 1
		catalog.AssetChanges(host, actor, false)
		payload, err := json.Marshal(host)
		if err != nil {
			return err
		}
		res, err := envTx.ExecContext(ctx, `UPDATE cmdb_instances SET kind=$1, payload=$2::jsonb WHERE kind=$3 AND id=$4`,
			catalog.DeletedHostKind, string(payload), catalog.HostKind, id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return fmt.Errorf("标记删除主机 %s 时改动了 %d 行，应为 1 行", id, n)
		}
		if err = retireHostChannelsTx(ctx, controlTx, project, id, host); err != nil {
			return err
		}
		if err = audit.RecordEnv(ctx, controlTx, audit.Event{
			ProjectID: project, ActorID: actor, Action: "cmdb.host.delete",
			ResourceType: audit.InferResourceType("cmdb.host.delete"), ResourceID: host.Str("host_name"), Outcome: "success",
			Detail: map[string]any{"id": id, "address": host.Str("host_innerip")},
		}); err != nil {
			return err
		}
	}
	return nil
}

// blockedHostsMessage names at most five hosts and says the batch was kept whole.
func blockedHostsMessage(blocked []string) string {
	shown := blocked
	if len(shown) > 5 {
		shown = shown[:5]
	}
	text := strings.Join(shown, "；")
	if len(blocked) > len(shown) {
		text += fmt.Sprintf("；等 %d 台", len(blocked))
	}
	return text + "。这一批都没有删除"
}
