package executions

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"time"

	"hiops/internal/execution"
	"hiops/internal/flow"
	"hiops/internal/release"
)

// TrendService gets the readers which depend on observe from the application.
// Every reader runs synchronously on the same read-only snapshot.
type TrendService struct {
	InEnvironment func(context.Context, *sql.Tx, string, func() error) error
	Jobs          func(context.Context, *sql.Tx, execution.TrendWindow, func(execution.TrendRecord)) error
	Checks        func(context.Context, *sql.Tx, execution.TrendWindow, func(execution.TrendRecord)) error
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
	ReleaseTotal, ReleaseActive int64
	Days                        []Day
}

type recordRef struct{ kind, id string }

// OverviewTx aggregates complete runs, without the detail list's pagination.
// An explicit link wins over a coincident ID, name, application or source_ref.
func (s TrendService) OverviewTx(ctx context.Context, tx *sql.Tx, envID string, days int, loc *time.Location) (Overview, error) {
	var now time.Time
	if err := tx.QueryRowContext(ctx, "SELECT CURRENT_TIMESTAMP").Scan(&now); err != nil {
		return Overview{}, err
	}
	y, m, d := now.In(loc).Date()
	// Calendar days, not 24-hour offsets, including through a DST transition.
	w := execution.TrendWindow{EnvID: envID, From: time.Date(y, m, d-days+1, 0, 0, 0, 0, loc), Until: time.Date(y, m, d+1, 0, 0, 0, 0, loc)}
	out := Overview{Days: make([]Day, days)}
	byDate := make(map[string]*Day, days)
	for i := range out.Days {
		date := time.Date(y, m, d-days+i+1, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
		out.Days[i].Day = date
		byDate[date] = &out.Days[i]
	}
	err := s.visitIndependent(ctx, tx, w, nil, func(row ExecutionRecordView) {
		day := byDate[row.StartedAt.In(loc).Format(time.DateOnly)]
		if day == nil {
			return
		}
		// Use the same independent rows as the type=ops_job drill-down,
		// including standalone checks and excluding transport jobs.
		if row.Type == ExecTypeOpsJob {
			day.JobTotal++
			switch row.Status {
			case execution.StatusSucceeded, execution.StatusSucceededWithWarnings:
				day.JobDone++
			case execution.StatusFailed:
				day.JobFailed++
			}
		}
		day.Total++
		switch row.Status {
		case execution.StatusSucceeded, execution.StatusSucceededWithWarnings:
			day.Done++
		case execution.StatusFailed:
			day.Failed++
		}
	})
	if err != nil {
		return Overview{}, err
	}
	out.ReleaseTotal, out.ReleaseActive, err = release.OverviewCountsTx(ctx, tx, envID)
	return out, err
}

// visitIndependent is the single selection path for the overview and list.
func (s TrendService) visitIndependent(ctx context.Context, tx *sql.Tx, w execution.TrendWindow, onHost map[recordRef]bool, visit func(ExecutionRecordView)) error {
	if w.EnvID == "" || s.InEnvironment == nil || s.Jobs == nil || s.Checks == nil {
		return errors.New("执行记录查询未配置或环境为空")
	}
	base := "/api/v1/environments/" + url.PathEscape(w.EnvID)
	emit := func(r execution.TrendRecord, typ, route string) {
		if onHost != nil {
			source := typ
			switch route {
			case "/executions/":
				source = "kernel"
			case "/check-runs/":
				source = "check"
			}
			if !onHost[recordRef{source, r.ID}] {
				return
			}
		}
		row := ExecutionRecordView{ID: r.ID, Type: typ, Status: NormalizeExecutionStatus(r.Status), StartedAt: r.StartedAt.UTC()}
		if w.WithDetails {
			row.Name, row.Object, row.Actor, row.Summary = r.Name, r.Object, r.Actor, r.Summary
			row.TypeLabel = validExecutionTypes[typ]
			if route == "/check-runs/" {
				row.TypeLabel = "服务检查"
			}
			if route == "" {
				route = "/executions/" + typ + "/"
			}
			row.DetailPath = base + route + url.PathEscape(r.ID)
			if r.FinishedAt != nil {
				utc := r.FinishedAt.UTC()
				row.FinishedAt = &utc
			}
		}
		visit(row)
	}
	if err := s.Checks(ctx, tx, w, func(r execution.TrendRecord) { emit(r, ExecTypeOpsJob, "/check-runs/") }); err != nil {
		return err
	}
	if err := s.InEnvironment(ctx, tx, w.EnvID, func() error {
		return s.Jobs(ctx, tx, w, func(r execution.TrendRecord) { emit(r, ExecTypeOpsJob, "") })
	}); err != nil {
		return err
	}
	if err := flow.VisitRunsTx(ctx, tx, w, func(r execution.TrendRecord) { emit(r, ExecTypeWorkflowRun, "") }); err != nil {
		return err
	}
	if err := execution.VisitRunsTx(ctx, tx, w, func(r execution.TrendRecord) { emit(r, mapKernelKindToExecType(r.Kind), "/executions/") }); err != nil {
		return err
	}
	return release.VisitReleasesTx(ctx, tx, w, func(r execution.TrendRecord) { emit(r, ExecTypeRelease, "/releases/") })
}
