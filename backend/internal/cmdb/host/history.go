package host

import (
	"cmp"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"hiops/internal/httpx"
)

// HistoryEntry 是主机的一条变更历史，操作人带上现在的姓名和账号。
type HistoryEntry struct {
	Seq              int64     `json:"seq"`
	Action           string    `json:"action"`
	Reason           string    `json:"reason"`
	Revision         int       `json:"revision"`
	At               time.Time `json:"at"`
	Actor            string    `json:"actor"`
	ActorID          string    `json:"actorId"`
	ActorName        string    `json:"actorName"`
	ActorUsername    string    `json:"actorUsername"`
	ActorDisplayName string    `json:"actorDisplayName"`

	Changes map[string]HistoryChange `json:"changes,omitempty" label:"改动" desc:"字段名称到前后内容，没有逐项记录时省略"`
}

// HistoryList 是一台主机的变更历史，最早的在前。删除的主机也查得到。
type HistoryList struct {
	Items []HistoryEntry `json:"items" label:"变更历史"`
}

// HistoryChange 是一个字段改动前后的内容。
type HistoryChange struct {
	From string `json:"from" label:"改动前"`
	To   string `json:"to" label:"改动后"`
}

// 操作人编号：从旧资产日志迁来的记在明细里，其他的记在 actor_id 上，没有时再看明细。
const historySQL = `WITH entry AS (
 SELECT e.*,COALESCE(NULLIF(btrim(e.detail->>'w3Account'),''),NULLIF(btrim(e.detail->>'w3_account'),''),
  NULLIF(btrim(e.detail->>'createdBy'),''),NULLIF(btrim(e.detail->>'created_by'),'')) AS noted,NULLIF(btrim(e.actor_id),'') AS recorded
 FROM audit_env_events e WHERE e.project_id=$1 AND e.resource_id=$2),
person AS (
 SELECT *,CASE WHEN legacy_ref LIKE 'cmdb_log:%' THEN COALESCE(noted,recorded,'') ELSE COALESCE(recorded,noted,'') END AS who FROM entry)
SELECT p.id,p.action,COALESCE(p.detail->>'reason',''),
 CASE WHEN p.detail->>'revision' ~ '^-?[0-9]{1,9}$' THEN (p.detail->>'revision')::int ELSE 1 END,p.occurred_at,COALESCE(p.detail->'changes','null'),
 p.who,COALESCE(btrim(u.name),''),COALESCE(btrim(u.username),''),
 CASE WHEN u.id IS NULL AND p.recorded=p.who AND lower(btrim(p.actor_name))<>lower(p.who) THEN btrim(p.actor_name) ELSE '' END,
 (p.actor_type='system' AND COALESCE(p.recorded,p.who)=p.who) OR lower(p.who) IN ('system','scheduler','system-migration','installation')
FROM person p LEFT JOIN iam_users u ON u.id=p.who ORDER BY p.id`

func (a API) history(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	rows, err := scope.DB.QueryContext(r.Context(), historySQL, scope.Env, r.PathValue("hostId"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	entries := []HistoryEntry{}
	for rows.Next() {
		var entry HistoryEntry
		var changes []byte
		var formerName string
		var system bool
		if err = rows.Scan(&entry.Seq, &entry.Action, &entry.Reason, &entry.Revision, &entry.At, &changes,
			&entry.ActorID, &entry.ActorName, &entry.ActorUsername, &formerName, &system); err != nil {
			httpx.InternalError(w, err)
			return
		}
		// 改动记成别的形状的旧记录只是不展开，不影响整份历史。
		if strings.HasPrefix(string(changes), "{") && json.Unmarshal(changes, &entry.Changes) != nil {
			entry.Changes = nil
		}
		entry.ActorName = cmp.Or(entry.ActorName, formerName)
		entry.ActorDisplayName = cmp.Or(entry.ActorName, entry.ActorUsername)
		if entry.ActorDisplayName == "" && system {
			entry.ActorDisplayName = "系统"
		}
		entry.ActorDisplayName = cmp.Or(entry.ActorDisplayName, entry.ActorID)
		entry.Actor = entry.ActorDisplayName
		entries = append(entries, entry)
	}
	if err = rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, HistoryList{Items: entries})
}
