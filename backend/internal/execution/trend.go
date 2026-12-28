package execution

import (
	"context"
	"database/sql"
	"time"

	"github.com/lib/pq"
)

// TrendWindow is the authorized environment and half-open interval for one
// overview snapshot. Environment-local readers use its already scoped transaction.
type TrendWindow struct {
	EnvID       string
	From, Until time.Time
	WithDetails bool
	// 非空时仅查询与此主机有关的来源编号。
	HostIDs []string
}

// TrendRecord carries identity and timing into the shared selector. Source
// queries can omit display-only text when the caller only needs daily counts.
type TrendRecord struct {
	ID, Kind, Status             string
	StartedAt                    time.Time
	FinishedAt                   *time.Time
	Name, Object, Actor, Summary string
}

// RecordDetail is an internal projection for the existing typed detail route.
type RecordDetail struct {
	Status, Family string
	Fields         map[string]any
}

// VisitRunsTx 只统计顶层运行。步骤、子运行、目标和重试由所属运行汇总。
func VisitRunsTx(ctx context.Context, tx *sql.Tx, w TrendWindow, kinds []string, exclude bool, visit func(TrendRecord)) error {
	rows, err := tx.QueryContext(ctx, `SELECT id,kind,status,COALESCE(started_at,created_at),finished_at,
 name,COALESCE(NULLIF(service_name,''),name),actor,
 CASE WHEN $4 THEN COALESCE(NULLIF(manual_reason,''),NULLIF(error_message,''),NULLIF(summary_json::text,'{}'),'') ELSE '' END
 FROM exec_runs WHERE environment_id=$1 AND parent_run_id=''
 AND COALESCE(started_at,created_at)>=$2 AND COALESCE(started_at,created_at)<$3
 AND ($5::text[] IS NULL OR id=ANY($5))
 AND ($6::text[] IS NULL OR (kind=ANY($6)) <> $7)`,
		w.EnvID, w.From, w.Until, w.WithDetails, pq.Array(w.HostIDs), pq.Array(kinds), exclude)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var r TrendRecord
		if err := rows.Scan(&r.ID, &r.Kind, &r.Status, &r.StartedAt, &r.FinishedAt, &r.Name, &r.Object, &r.Actor, &r.Summary); err != nil {
			return err
		}
		visit(r)
	}
	return rows.Err()
}
