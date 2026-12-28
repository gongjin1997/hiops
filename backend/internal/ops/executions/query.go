package executions

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
)

// 各来源只提供本环境的独立记录。总览、总数和翻页共用同一投影。
const kernelRows = `SELECT id,
 CASE WHEN kind='template' THEN 'deploy_stack'
      WHEN kind IN ('delivery_plan','delivery_verify') THEN 'delivery_plan' ELSE 'ops_job' END,
 kind,'/executions/', status, COALESCE(started_at,created_at), finished_at, name,
 COALESCE(NULLIF(service_name,''),name), actor,
 COALESCE(NULLIF(manual_reason,''),NULLIF(error_message,''),NULLIF(summary_json::text,'{}'),'')
 FROM exec_runs WHERE environment_id=$1 AND parent_run_id=''`

const jobStatus = `CASE status WHEN 'success' THEN 'succeeded' WHEN 'fail' THEN 'failed' ELSE status END`
const jobRows = `SELECT id,'ops_job','','/executions/ops_job/',` + jobStatus + `,
 started_at,finished_at,name,concat_ws('/',NULLIF(app_id,''),kind),requester,kind
 FROM ops_jobs WHERE `

// 由内核运行和服务检查派发的底层作业不能重复统计或告警。
func standaloneJobs(prefixArg string) string {
	return `run_id IS NULL AND NOT starts_with(fingerprint,` + prefixArg + `)`
}

const checkRows = `SELECT r.id,'ops_job','service_check','/check-runs/',
 CASE r.status WHEN 'passed' THEN 'succeeded' WHEN 'timeout' THEN 'failed' ELSE r.status END,
 r.started_at,r.finished_at,COALESCE(NULLIF(c.name,''),NULLIF(r.check_id,''),r.id),
 COALESCE(NULLIF(r.trigger_ref,''),r.check_id,''),r.started_by,r.summary
 FROM observe_check_runs r LEFT JOIN observe_checks c ON c.environment_id=r.environment_id AND c.id=r.check_id
 WHERE r.environment_id=$1 AND r.trigger_type IN ('manual','periodic','stack')`

const workflowRows = `SELECT r.id,'workflow_run','','/executions/workflow_run/',r.state,
 r.created_at,r.ended_at,COALESCE(t.name,r.template)||' #r'||r.revision,r.template,r.owner_id,'编排版本 r'||r.revision
 FROM flow_runs r LEFT JOIN flow_templates t ON t.environment_id=r.environment_id AND t.id=r.template
 WHERE r.environment_id=$1`

const releaseRows = `SELECT id,'release','','/releases/',
 CASE WHEN status IN ('queued','running') AND EXISTS
  (SELECT 1 FROM release_tasks t WHERE t.release_id=release_records.id AND t.result_uncertain)
 THEN 'unconfirmed' ELSE status END,created_at,
 CASE WHEN status IN ('succeeded','failed','cancelled') THEN updated_at END,
 name,application || COALESCE('@'||NULLIF(artifact_version,''),''),requested_by,operation
 FROM release_records WHERE environment_id=$1`

type recordQuery struct {
	env             string
	from, until     time.Time
	types, statuses []string
	host            map[string][]string
	object, keyword string
}

func (q recordQuery) includes(t string) bool { return q.types == nil || slices.Contains(q.types, t) }
func (q recordQuery) jobs() bool {
	return q.includes(ExecTypeOpsJob) && (q.host == nil || len(q.host[ExecTypeOpsJob]) != 0)
}

// 只有固定的来源和条件片段进入 SQL，所有外部参数交给驱动绑定。
func (q recordQuery) records(prefix string) (string, []any) {
	args := []any{q.env, q.from, q.until}
	bind := func(v any) string { args = append(args, v); return "$" + strconv.Itoa(len(args)) }
	onHost := func(source string) string {
		if q.host == nil {
			return ""
		}
		return " AND id=ANY(" + bind(pq.Array(q.host[source])) + "::text[])"
	}
	var parts []string
	if q.includes(ExecTypeOpsJob) || q.includes(ExecTypeDeployStack) || q.includes(ExecTypeDeliveryPlan) {
		parts = append(parts, kernelRows+onHost("kernel"))
	}
	if q.jobs() {
		parts = append(parts, jobRows+standaloneJobs(bind(prefix))+onHost(ExecTypeOpsJob))
	}
	if q.includes(ExecTypeOpsJob) && q.host == nil {
		parts = append(parts, checkRows)
	}
	if q.includes(ExecTypeWorkflowRun) && q.host == nil {
		parts = append(parts, workflowRows)
	}
	if q.includes(ExecTypeRelease) {
		// 主机页展示实际下发的每次尝试，其他页面将其并入编排。
		filter := " AND flow_run_id IS NULL"
		if q.host != nil {
			filter = onHost(ExecTypeRelease)
		}
		parts = append(parts, releaseRows+filter)
	}
	if len(parts) == 0 {
		return "", nil
	}
	where := "started >= $2 AND started < $3"
	if q.types != nil {
		where += " AND typ=ANY(" + bind(pq.Array(q.types)) + "::text[])"
	}
	if q.statuses != nil {
		where += " AND status=ANY(" + bind(pq.Array(q.statuses)) + "::text[])"
	}
	match := func(value string, fields ...string) {
		if value == "" {
			return
		}
		term := bind(value)
		clauses := make([]string, len(fields))
		for i, field := range fields {
			clauses[i] = "strpos(lower(" + field + "), lower(" + term + "::text))>0"
		}
		where += " AND (" + strings.Join(clauses, " OR ") + ")"
	}
	match(q.object, "id", "name", "object")
	match(q.keyword, "id", "name", "object", "actor", "summary")
	return `WITH sources(id,typ,kind,route,status,started,finished,name,object,actor,summary) AS (` +
		strings.Join(parts, "\nUNION ALL\n") + `), matching AS (SELECT * FROM sources WHERE ` + where + `) `, args
}

func (s TrendService) readRecords(ctx context.Context, tx *sql.Tx, q recordQuery, read func(string, []any) error) error {
	if q.env == "" || s.InEnvironment == nil || s.CheckJobPrefix == "" {
		return errors.New("执行记录查询未配置或环境为空")
	}
	base, args := q.records(s.CheckJobPrefix)
	if base == "" {
		return nil
	}
	if q.jobs() {
		return s.InEnvironment(ctx, tx, q.env, func() error { return read(base, args) })
	}
	return read(base, args)
}

// 使用同一可重复读事务，越界页也保留准确的汇总。只将当前页送到服务端。
func (s TrendService) page(ctx context.Context, tx *sql.Tx, q recordQuery, limit, offset int) (ExecutionRecordPage, error) {
	p := ExecutionRecordPage{Items: []ExecutionRecordView{}, Limit: limit, Offset: offset, CountsByType: map[string]int{}}
	for typ := range validExecutionTypes {
		p.CountsByType[typ] = 0
	}
	err := s.readRecords(ctx, tx, q, func(base string, args []any) error {
		var raw []byte
		if err := tx.QueryRowContext(ctx, base+`SELECT COALESCE(json_object_agg(typ,n),'{}')
    FROM (SELECT typ,count(*) n FROM matching GROUP BY typ) totals`, args...).Scan(&raw); err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &p.CountsByType); err != nil {
			return err
		}
		for _, n := range p.CountsByType {
			p.Total += n
		}
		if offset >= p.Total {
			return nil
		}
		// 按开始时间、编号、详情路径降序排列，C 排序与 Go 字符串比较一致。
		sqlPage := base + `SELECT id,typ,kind,route,status,started,finished,name,object,actor,summary FROM matching
   ORDER BY started DESC,id COLLATE "C" DESC,(route||id) COLLATE "C" DESC
   LIMIT $` + strconv.Itoa(len(args)+1) + " OFFSET $" + strconv.Itoa(len(args)+2)
		rows, err := tx.QueryContext(ctx, sqlPage, append(args, limit, offset)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		prefix := "/api/v1/environments/" + url.PathEscape(q.env)
		for rows.Next() {
			var row ExecutionRecordView
			var kind, route string
			if err := rows.Scan(&row.ID, &row.Type, &kind, &route, &row.Status, &row.StartedAt, &row.FinishedAt, &row.Name, &row.Object, &row.Actor, &row.Summary); err != nil {
				return err
			}
			row.StartedAt = row.StartedAt.UTC()
			if row.FinishedAt != nil {
				finish := row.FinishedAt.UTC()
				row.FinishedAt = &finish
			}
			row.DetailPath = prefix + route + url.PathEscape(row.ID)
			row.TypeLabel = validExecutionTypes[row.Type]
			switch kind {
			case "service_check":
				row.TypeLabel = "服务检查"
			case "delivery_verify":
				row.TypeLabel = "交付调测"
			}
			p.Items = append(p.Items, row)
		}
		return rows.Err()
	})
	return p, err
}

// 查询失败时不能把告警当成已恢复。
func (s TrendService) FailedJobsTx(ctx context.Context, tx *sql.Tx, env string) (ids, names []string, read bool, err error) {
	if s.InEnvironment == nil || s.CheckJobPrefix == "" {
		return
	}
	err = s.InEnvironment(ctx, tx, env, func() error {
		return tx.QueryRowContext(ctx, `SELECT array_agg(id ORDER BY id),array_agg(name ORDER BY id)
 FROM ops_jobs WHERE status='fail' AND started_at>=now()-interval '168 hours' AND started_at<now() AND `+
			standaloneJobs("$1"), s.CheckJobPrefix).Scan(pq.Array(&ids), pq.Array(&names))
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, false, nil
	}
	return ids, names, err == nil, err
}
