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
	// Only an unfiltered historical list can show records without a date.
	IncludeUndated bool
	// KeepChildren 时不把子记录并进上层，每一条各自列出
	KeepChildren bool
}

// TrendRecord carries identity and timing into the shared selector. Source
// queries can omit display-only text when the caller only needs daily counts.
type TrendRecord struct {
	ID, Kind, Status                          string
	StartedAt                                 time.Time
	FinishedAt                                *time.Time
	Name, Object, Environment, Actor, Summary string
}

// RecordDetail is an internal projection for the existing typed detail route.
type RecordDetail struct {
	Status, Family string
	Fields         map[string]any
}

// VisitRunsTx streams run-level facts only. Attempts, steps and targets belong
// to their run. Explicitly linked runs outside the window still establish
// parentage, even if the native record and kernel start on different days.
func VisitRunsTx(ctx context.Context, tx *sql.Tx, w TrendWindow, links []string, visit func(TrendRecord, string)) error {
	rows, err := tx.QueryContext(ctx, `SELECT id,kind,parent_run_id,status,COALESCE(started_at,created_at),finished_at,
 name,COALESCE(NULLIF(service_name,''),name),actor,
 CASE WHEN $5 THEN COALESCE(NULLIF(manual_reason,''),NULLIF(error_message,''),NULLIF(summary_json::text,'{}'),'') ELSE '' END
 FROM exec_runs WHERE environment_id=$1 AND
 ((COALESCE(started_at,created_at)>=$2 AND COALESCE(started_at,created_at)<$3) OR id=ANY($4))`,
		w.EnvID, w.From, w.Until, pq.Array(links), w.WithDetails)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var r TrendRecord
		var parent string
		if err := rows.Scan(&r.ID, &r.Kind, &parent, &r.Status, &r.StartedAt, &r.FinishedAt, &r.Name, &r.Object, &r.Actor, &r.Summary); err != nil {
			return err
		}
		visit(r, parent)
	}
	return rows.Err()
}
