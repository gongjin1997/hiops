package flow

import (
	"context"
	"database/sql"
	"hiops/internal/iam/perm"
	"net/http"
	"time"

	"hiops/internal/httpx"
)

// WorkflowRunItem is the row shared by the per-template history and the overview.
type WorkflowRunItem struct {
	ID        string     `json:"id" label:"运行编号"`
	Template  string     `json:"template" label:"模板编号"`
	Revision  int        `json:"revision" label:"运行时模板版本"`
	State     string     `json:"state" label:"运行状态"`
	Owner     string     `json:"owner" label:"发起人"`
	CreatedAt time.Time  `json:"createdAt" label:"启动时间"`
	EndedAt   *time.Time `json:"endedAt,omitempty" label:"结束时间"`
}

type WorkflowRunPage struct {
	Items      []WorkflowRunItem `json:"items" label:"当前页运行记录"`
	NextCursor string            `json:"nextCursor,omitempty" label:"下一页游标"`
}

const runProjection = `r.id,r.template,r.revision,r.state,
 COALESCE(NULLIF(u.name,''),NULLIF(u.username,''),r.owner_id),r.created_at,r.ended_at`

// The newest run belongs to the template, even when a newer revision has never run.
// Only probe the first entry of each (environment,template) index range.
func latestWorkflowRuns(ctx context.Context, tx *sql.Tx, env string) ([]WorkflowRunItem, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+runProjection+`
 FROM flow_templates t
 JOIN LATERAL (
   SELECT id,template,revision,state,owner_id,created_at,ended_at
   FROM flow_runs WHERE environment_id=t.environment_id AND template=t.id
   ORDER BY created_at DESC,id DESC LIMIT 1
 ) r ON true
 LEFT JOIN iam_users u ON u.id=r.owner_id
 WHERE t.environment_id=$1 ORDER BY t.name,t.id`, env)
	if err != nil {
		return nil, err
	}
	return readWorkflowRuns(rows)
}

func readWorkflowRuns(rows *sql.Rows) ([]WorkflowRunItem, error) {
	defer rows.Close()
	items := make([]WorkflowRunItem, 0)
	for rows.Next() {
		var row WorkflowRunItem
		if err := rows.Scan(&row.ID, &row.Template, &row.Revision, &row.State, &row.Owner, &row.CreatedAt, &row.EndedAt); err != nil {
			return nil, err
		}
		items = append(items, row)
	}
	return items, rows.Err()
}

func (s *Service) listWorkflowRuns(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	p, ok := readHistoryWindow(w, r)
	if !ok {
		return
	}
	env, template := r.PathValue("environment"), r.PathValue("template")
	query := `SELECT ` + runProjection + `
 FROM flow_runs r LEFT JOIN iam_users u ON u.id=r.owner_id
 WHERE r.environment_id=$1 AND r.template=$2`
	args := []any{env, template, p.limit + 1}
	if cursor := p.before; cursor.ID != "" {
		query += ` AND (r.created_at,r.id)<($4,$5)`
		args = append(args, cursor.CreatedAt, cursor.ID)
	}
	rows, err := s.DB.QueryContext(r.Context(), query+` ORDER BY r.created_at DESC,r.id DESC LIMIT $3`, args...)
	if err != nil {
		httpx.StoreError(w, err)
		return
	}
	items, err := readWorkflowRuns(rows)
	if err != nil {
		httpx.StoreError(w, err)
		return
	}
	page := WorkflowRunPage{Items: items}
	if len(items) > p.limit {
		page.Items = items[:p.limit]
		last := page.Items[p.limit-1]
		page.NextCursor = p.next(last.CreatedAt, last.ID)
	}
	httpx.WriteJSON(w, http.StatusOK, page)
}
