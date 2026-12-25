package cmdb

import (
	"net/http"
	"sort"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/httpx"
)

type opsItem struct {
	Kind  string    `json:"kind"`
	ID    string    `json:"id"`
	Name  string    `json:"name"`
	State string    `json:"state"`
	At    time.Time `json:"at"`
}

func (s *NativeService) operationsRead(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	ctx := r.Context()
	rows, e := s.DB.QueryContext(ctx, `
SELECT 'node',id,name,'stale',last_seen FROM node_agents WHERE project_id=$1 AND disabled_at IS NULL AND last_seen<now()-`+agentproto.OnlineWindowSQL+`
UNION ALL SELECT 'release',id,name,status,updated_at FROM release_records WHERE project_id=$1 AND status='failed' AND updated_at>=now()-interval '7 days'
UNION ALL SELECT 'task',t.id,n.name,'uncertain',t.updated_at FROM release_tasks t JOIN release_records r ON r.id=t.release_id JOIN node_agents n ON n.id=t.node_id WHERE r.project_id=$1 AND t.result_uncertain
UNION ALL SELECT 'change',id,spec->>'name',state,updated_at FROM release_change_plans WHERE project_id=$1 AND state IN('failed','review','paused') ORDER BY 5 DESC LIMIT 300`, r.PathValue("project"))
	if e != nil {
		catalog.InventoryError(w, e)
		return
	}
	defer rows.Close()
	out := []opsItem{}
	for rows.Next() {
		var i opsItem
		if e = rows.Scan(&i.Kind, &i.ID, &i.Name, &i.State, &i.At); e != nil {
			catalog.InventoryError(w, e)
			return
		}
		out = append(out, i)
	}
	if e = rows.Err(); e != nil {
		catalog.InventoryError(w, e)
		return
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].At.Equal(out[j].At) {
			return out[i].ID < out[j].ID
		}
		return out[i].At.After(out[j].At)
	})
	httpx.WriteJSON(w, 200, map[string]any{"observedAt": time.Now().UTC(), "items": out})
}
