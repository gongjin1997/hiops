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

type recordSelection struct {
	types map[string]bool
	host  map[string][]string
}

func (q recordSelection) includes(typ string) bool { return q.types == nil || q.types[typ] }
func (q recordSelection) has(source string) bool   { return q.host == nil || len(q.host[source]) != 0 }

var kernelTypes = map[string]string{
	execution.KindTemplate: ExecTypeDeployStack, execution.KindContainerDeploy: ExecTypeDeployStack,
	execution.KindDeliveryPlan: ExecTypeDeliveryPlan, execution.KindDeliveryVerify: ExecTypeDeliveryPlan,
	execution.KindRelease: ExecTypeRelease, execution.KindWorkflow: ExecTypeWorkflowRun,
}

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
	err := s.visitIndependent(ctx, tx, w, recordSelection{}, func(row ExecutionRecordView) {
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
func (s TrendService) visitIndependent(ctx context.Context, tx *sql.Tx, w execution.TrendWindow, q recordSelection, visit func(ExecutionRecordView)) error {
	if w.EnvID == "" || s.InEnvironment == nil || s.Jobs == nil || s.Checks == nil {
		return errors.New("执行记录查询未配置或环境为空")
	}
	base := "/api/v1/environments/" + url.PathEscape(w.EnvID)
	emit := func(r execution.TrendRecord, typ, route string) {
		row := ExecutionRecordView{ID: r.ID, Type: typ, Status: NormalizeExecutionStatus(r.Status), StartedAt: r.StartedAt.UTC()}
		if w.WithDetails {
			row.Name, row.Object, row.Actor, row.Summary = r.Name, r.Object, r.Actor, r.Summary
			row.TypeLabel = validExecutionTypes[typ]
			switch {
			case route == "/check-runs/":
				row.TypeLabel = "服务检查"
			case r.Kind == execution.KindDeliveryVerify:
				row.TypeLabel = "交付调测"
			case r.Kind == execution.KindContainerDeploy:
				row.TypeLabel = "容器部署"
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
	if q.includes(ExecTypeOpsJob) && q.host == nil {
		if err := s.Checks(ctx, tx, w, func(r execution.TrendRecord) { emit(r, ExecTypeOpsJob, "/check-runs/") }); err != nil {
			return err
		}
	}
	if q.includes(ExecTypeOpsJob) && q.has(ExecTypeOpsJob) {
		w.HostIDs = q.host[ExecTypeOpsJob]
		if err := s.InEnvironment(ctx, tx, w.EnvID, func() error {
			return s.Jobs(ctx, tx, w, func(r execution.TrendRecord) { emit(r, ExecTypeOpsJob, "") })
		}); err != nil {
			return err
		}
	}
	if q.includes(ExecTypeWorkflowRun) && q.host == nil {
		if err := flow.VisitRunsTx(ctx, tx, w, func(r execution.TrendRecord) { emit(r, ExecTypeWorkflowRun, "") }); err != nil {
			return err
		}
	}
	if q.has("kernel") {
		// 普通作业还包括自定义运行。选了作业时，只排除未选中的专用类型。
		exclude := q.includes(ExecTypeOpsJob)
		var kinds []string
		for kind, typ := range kernelTypes {
			if q.includes(typ) != exclude {
				kinds = append(kinds, kind)
			}
		}
		w.HostIDs = q.host["kernel"]
		if err := execution.VisitRunsTx(ctx, tx, w, kinds, exclude, func(r execution.TrendRecord) {
			typ := kernelTypes[r.Kind]
			if typ == "" {
				typ = ExecTypeOpsJob
			}
			emit(r, typ, "/executions/")
		}); err != nil {
			return err
		}
	}
	if q.includes(ExecTypeRelease) && q.has(ExecTypeRelease) {
		w.HostIDs = q.host[ExecTypeRelease]
		return release.VisitReleasesTx(ctx, tx, w, func(r execution.TrendRecord) { emit(r, ExecTypeRelease, "/releases/") })
	}
	return nil
}
