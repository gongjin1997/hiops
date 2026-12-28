package host

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/store"
)

// HistoryEntry 是主机的一条变更历史。
type HistoryEntry struct {
	ID        int64                    `json:"id" label:"审计编号"`
	Action    string                   `json:"action" label:"动作"`
	At        time.Time                `json:"at" label:"时间"`
	ActorName string                   `json:"actorName" label:"操作人" desc:"现在的姓名，没有时是当时的姓名或账号"`
	Reason    string                   `json:"reason,omitempty" label:"原因"`
	Changes   map[string]HistoryChange `json:"changes,omitempty" label:"改动" desc:"字段名称到前后内容"`
}

// HistoryChange 是一个字段改动前后的内容。
type HistoryChange struct {
	From string `json:"from" label:"改动前"`
	To   string `json:"to" label:"改动后"`
}

type HistoryList struct {
	Items []HistoryEntry `json:"items" label:"变更历史" required:"true" desc:"最近的在前，删除的主机也查得到"`
}

func (a API) history(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	entries, err := store.Rows(r.Context(), scope.DB, func(row *sql.Rows, e *HistoryEntry) error {
		var changes []byte
		if err := row.Scan(&e.ID, &e.Action, &e.At, &e.ActorName, &e.Reason, &changes); err != nil || changes == nil {
			return err
		}
		return json.Unmarshal(changes, &e.Changes)
	}, `SELECT p.id,p.action,p.occurred_at,coalesce(nullif(u.name,''),u.username,nullif(p.actor_name,''),p.actor_id),coalesce(p.detail->>'reason',''),p.detail->'changes'
 FROM audit_env_events p LEFT JOIN iam_users u ON u.id=p.actor_id WHERE p.environment_id=$1 AND p.resource_id=$2 ORDER BY p.id DESC`, scope.Env, r.PathValue("id"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, HistoryList{Items: entries})
}
