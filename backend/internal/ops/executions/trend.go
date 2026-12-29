package executions

import (
	"context"
	"database/sql"
	"strconv"
	"time"

	"github.com/lib/pq"
)

type TrendService struct {
	InEnvironment  func(context.Context, *sql.Tx, string, func() error) error
	CheckJobPrefix string
}

type Day struct {
	Day       string `json:"day"`
	Total     int64  `json:"total"`
	Done      int64  `json:"done"`
	Failed    int64  `json:"failed"`
	JobTotal  int64  `json:"jobTotal"`
	JobDone   int64  `json:"jobDone"`
	JobFailed int64  `json:"jobFailed"`
}

type Overview struct {
	ReleaseTotal  int64 `json:"total"`
	ReleaseActive int64 `json:"active"`
	Days          []Day `json:"days" required:"true"`
}

// OverviewTx 和列表共用来源。用站点自然日的实际起点分组，包括 23 或 25 小时的日期。
func (s TrendService) OverviewTx(ctx context.Context, tx *sql.Tx, envID string, days int, loc *time.Location) (Overview, error) {
	var now time.Time
	var out Overview
	if err := tx.QueryRowContext(ctx, "SELECT CURRENT_TIMESTAMP").Scan(&now); err != nil {
		return out, err
	}
	y, m, d := now.In(loc).Date()
	bounds := make([]time.Time, days+1)
	out.Days = make([]Day, days)
	for i := range bounds {
		bounds[i] = time.Date(y, m, d-days+1+i, 0, 0, 0, 0, loc)
		if i < days {
			out.Days[i].Day = time.Date(y, m, d-days+1+i, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
		}
	}
	q := recordQuery{env: envID, from: bounds[0], until: bounds[days]}
	err := s.readRecords(ctx, tx, q, func(base string, args []any) error {
		sqlDays := base + `SELECT width_bucket(started,$` + strconv.Itoa(len(args)+1) + `::timestamptz[])-1,
  count(*),count(*) FILTER(WHERE status IN ('succeeded','succeeded_with_warnings')),count(*) FILTER(WHERE status='failed'),
  count(*) FILTER(WHERE typ='ops_job'), count(*) FILTER(WHERE typ='ops_job' AND status IN ('succeeded','succeeded_with_warnings')),
  count(*) FILTER(WHERE typ='ops_job' AND status='failed')
  FROM matching GROUP BY 1`
		rows, err := tx.QueryContext(ctx, sqlDays, append(args, pq.Array(bounds))...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var i int
			var day Day
			if err := rows.Scan(&i, &day.Total, &day.Done, &day.Failed, &day.JobTotal, &day.JobDone, &day.JobFailed); err != nil {
				return err
			}
			day.Day = out.Days[i].Day
			out.Days[i] = day
		}
		return rows.Err()
	})
	if err != nil {
		return Overview{}, err
	}
	err = tx.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER(WHERE status IN ('queued','running'))
 FROM release_records WHERE environment_id=$1`, envID).Scan(&out.ReleaseTotal, &out.ReleaseActive)
	return out, err
}
