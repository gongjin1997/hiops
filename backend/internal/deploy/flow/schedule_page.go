package flow

import (
	"context"
	"database/sql"
	"hiops/internal/iam/perm"
	"net/http"
	"time"

	"hiops/internal/httpx"
)

type ScheduleResult struct {
	ID            string    `json:"id" label:"触发记录编号"`
	CreatedAt     time.Time `json:"createdAt" label:"触发时间"`
	State         string    `json:"state" label:"触发结果" enum:"started,skipped,blocked"`
	WorkflowRunID string    `json:"workflowRunId,omitempty" label:"编排运行编号"`
	RunState      string    `json:"runState,omitempty" label:"编排执行状态"`
}

type ScheduleListItem struct {
	ScheduleRecord
	Latest *ScheduleResult `json:"latest,omitempty" label:"最近一次触发"`
}

type SchedulePage struct {
	Items []ScheduleListItem `json:"items" label:"定时任务" present:"true"`
	Total int                `json:"total" label:"匹配任务总数"`
}

func (s *Service) listSchedules(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	p, ok := httpx.ReadPageParams(w, r, 20, "q", "sort")
	if !ok {
		return
	}
	order, ok := httpx.ReadSort(w, p.Values, map[string]string{"name": "name", "nextRunAt": "next_run_at"})
	if !ok {
		return
	}
	if len(p.Query) > 512 {
		httpx.Fail(w, http.StatusBadRequest, "搜索内容无效")
		return
	}
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		httpx.StoreError(w, err)
		return
	}
	defer tx.Rollback()
	page, err := schedulePageTx(ctx, tx, r.PathValue("environment"), order, p)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.StoreError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, page)
}

func schedulePageTx(ctx context.Context, tx *sql.Tx, env, order string, p httpx.PageParams) (SchedulePage, error) {
	page := SchedulePage{Items: make([]ScheduleListItem, 0)}
	const condition = ` WHERE s.environment_id=$1 AND s.state<>'cancelled'`
	const match = ` AND ($2::text='' OR strpos(lower(s.name),lower($2))>0 OR strpos(lower(t.name),lower($2))>0)`
	var err error
	if p.Query == "" {
		err = tx.QueryRowContext(ctx, `SELECT count(*) FROM flow_schedules s`+condition, env).Scan(&page.Total)
	} else {
		err = tx.QueryRowContext(ctx, `SELECT count(*)`+scheduleJoin+condition+match, env, p.Query).Scan(&page.Total)
	}
	if err != nil || p.Offset() >= page.Total {
		return page, err
	}
	// Page first. A schedule that did not fire has no result. A launched
	// workflow still has its own lifecycle, distinct from the trigger state.
	rows, err := tx.QueryContext(ctx, `WITH page AS (
 SELECT `+schedulePublicFields+scheduleJoin+condition+match+`
 ORDER BY `+order+`s.created_at DESC,s.id DESC LIMIT $3 OFFSET $4
)
SELECT p.*,o.id,o.created_at,o.state,o.workflow_run_id,r.state
FROM page p
LEFT JOIN LATERAL (
 SELECT id,created_at,state,workflow_run_id FROM flow_schedule_occurrences
 WHERE environment_id=p.environment_id AND schedule_id=p.id
 ORDER BY created_at DESC,id DESC LIMIT 1
) o ON true
LEFT JOIN flow_runs r ON r.environment_id=p.environment_id AND r.id=o.workflow_run_id
ORDER BY `+order+`p.created_at DESC,p.id DESC`, env, p.Query, p.PageSize, p.Offset())
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var row ScheduleListItem
		var id, state, run, runState sql.NullString
		var at sql.NullTime
		if err := scanScheduleFields(rows, &row.ScheduleRecord, &id, &at, &state, &run, &runState); err != nil {
			return page, err
		}
		if id.Valid {
			row.Latest = &ScheduleResult{ID: id.String, CreatedAt: at.Time, State: state.String, WorkflowRunID: run.String, RunState: runState.String}
		}
		page.Items = append(page.Items, row)
	}
	return page, rows.Err()
}
