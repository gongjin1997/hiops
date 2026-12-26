package executions

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"regexp"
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
	Engineering   func(context.Context, *sql.Tx, execution.TrendWindow, func(execution.TrendRecord), func(kind, id string)) error
	Stacks        func(context.Context, *sql.Tx, execution.TrendWindow, func(r execution.TrendRecord, start, end string)) error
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

var flowAttemptKey = regexp.MustCompile(`^(flow-.+-)[0-9a-f]{8}$`)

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
	total, active, err := s.visitIndependent(ctx, tx, w, nil, func(row ExecutionRecordView) {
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
	out.ReleaseTotal, out.ReleaseActive = total, active
	return out, nil
}

// visitIndependent is the single selection path for the overview and list.
// Resolve parentage and choose the business record before applying the final
// date window. Filtering the mirrors by status first changes the result.
func (s TrendService) visitIndependent(ctx context.Context, tx *sql.Tx, w execution.TrendWindow, onHost map[recordRef]bool, visit func(ExecutionRecordView)) (int64, int64, error) {
	if w.EnvID == "" || s.InEnvironment == nil || s.Jobs == nil || s.Checks == nil || s.Engineering == nil || s.Stacks == nil {
		return 0, 0, errors.New("执行记录查询未配置或环境为空")
	}
	base := "/api/v1/environments/" + url.PathEscape(w.EnvID)
	emit := func(r execution.TrendRecord, typ, route string) {
		if r.StartedAt.Before(w.From) || !r.StartedAt.Before(w.Until) {
			return
		}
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
		row := ExecutionRecordView{ID: r.ID, Type: typ, Status: NormalizeExecutionStatus(r.Status), RawStatus: r.Status, StartedAt: r.StartedAt.UTC()}
		if w.WithDetails {
			row.Name, row.Object, row.Environment, row.Actor, row.Summary = r.Name, r.Object, r.Environment, r.Actor, r.Summary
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
		return 0, 0, err
	}
	children := map[recordRef]bool{}
	child := func(kind, id string) {
		if id != "" && !w.KeepChildren {
			children[recordRef{kind, id}] = true
		}
	}
	if err := s.InEnvironment(ctx, tx, w.EnvID, func() error {
		if err := s.Jobs(ctx, tx, w, func(r execution.TrendRecord) { emit(r, ExecTypeOpsJob, "") }); err != nil {
			return err
		}
		if err := s.Engineering(ctx, tx, w, func(r execution.TrendRecord) { emit(r, ExecTypeEngineeringRun, "") }, child); err != nil {
			return err
		}
		return s.Stacks(ctx, tx, w, func(r execution.TrendRecord, start, end string) {
			if children[recordRef{r.Kind, r.ID}] {
				return
			}
			at, ok := parseExecutionTime(start)
			if !ok {
				if !w.IncludeUndated {
					return
				}
				// Keep undated stacks discoverable in the historical list only.
				at = time.Unix(0, 0).UTC()
			}
			r.StartedAt = at
			if fin, ok := parseExecutionTime(end); ok {
				r.FinishedAt = &fin
			}
			emit(r, ExecTypeDeployStack, "")
		})
	}); err != nil {
		return 0, 0, err
	}
	flowKeys := map[string]bool{}
	if err := flow.VisitRunsTx(ctx, tx, w, func(r execution.TrendRecord) { emit(r, ExecTypeWorkflowRun, "") }, func(id, prefix string) {
		child("release", id)
		flowKeys[prefix] = !w.KeepChildren
	}); err != nil {
		return 0, 0, err
	}

	total, active, links, err := release.OverviewCountsTx(ctx, tx, w)
	if err != nil {
		return 0, 0, err
	}
	isChild := func(id, key string) bool {
		match := flowAttemptKey.FindStringSubmatch(key)
		return children[recordRef{"release", id}] || (match != nil && flowKeys[match[1]])
	}
	if err := visitExecutions(ctx, tx, w, links, isChild, emit); err != nil {
		return 0, 0, err
	}
	return total, active, nil
}

// Native releases own the timestamp, identity and status of linked kernels.
// Both sides are looked up even across the date boundary. Unlinked runs and
// dangling references still represent independent executions.
func visitExecutions(ctx context.Context, tx *sql.Tx, w execution.TrendWindow, links []string, isChild func(id, key string) bool, emit func(execution.TrendRecord, string, string)) error {
	type releaseRun struct {
		record        execution.TrendRecord
		native, child bool
	}
	runs := map[string]*releaseRun{}
	var runIDs []string
	if err := execution.VisitRunsTx(ctx, tx, w, links, func(r execution.TrendRecord, parent string) {
		if r.Kind == execution.KindRelease {
			runs[r.ID] = &releaseRun{record: r, child: parent != ""}
			runIDs = append(runIDs, r.ID)
		} else if parent == "" {
			emit(r, mapKernelKindToExecType(r.Kind), "/executions/")
		}
	}); err != nil {
		return err
	}
	if err := release.VisitReleasesTx(ctx, tx, w, runIDs, func(r execution.TrendRecord, runID, key string) {
		child := isChild(r.ID, key)
		if linked := runs[runID]; linked != nil {
			linked.child = linked.child || child
			prev := linked.record
			if !linked.native || r.StartedAt.Before(prev.StartedAt) || (r.StartedAt.Equal(prev.StartedAt) && r.ID < prev.ID) {
				linked.record, linked.native = r, true
			}
		} else if !child {
			emit(r, ExecTypeRelease, "/releases/")
		}
	}); err != nil {
		return err
	}
	for _, r := range runs {
		if r.child {
			continue
		}
		if r.native {
			emit(r.record, ExecTypeRelease, "/releases/")
		} else {
			emit(r.record, ExecTypeRelease, "/executions/")
		}
	}
	return nil
}
