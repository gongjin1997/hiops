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

	"hiops/internal/deploy/binding"
)

// 各来源只提供本环境的独立记录。总览、总数和翻页共用同一投影。
const kernelRows = `SELECT id,
 CASE WHEN kind='template' THEN 'deploy_stack'
      WHEN kind IN ('delivery_plan','delivery_verify') THEN 'delivery_plan' ELSE 'ops_job' END,
 kind,'kernel', status, COALESCE(started_at,created_at), finished_at, name,
 COALESCE(NULLIF(service_name,''),name), actor,
 COALESCE(NULLIF(manual_reason,''),NULLIF(error_message,''),NULLIF(summary_json::text,'{}'),'')
 FROM `

const jobStatus = `CASE status WHEN 'success' THEN 'succeeded' WHEN 'fail' THEN 'failed' ELSE status END`
const jobRows = `SELECT id,'ops_job','','job',` + jobStatus + `,
 started_at,finished_at,name,kind,requester,kind
 FROM `

// 由内核运行和服务检查派发的底层作业不能重复统计或告警。
func standaloneJobs(prefixArg string) string {
	return `run_id IS NULL AND NOT starts_with(fingerprint,` + prefixArg + `)`
}

const checkRows = `SELECT r.id,'ops_job','service_check','check',
 CASE r.status WHEN 'passed' THEN 'succeeded' WHEN 'timeout' THEN 'failed' ELSE r.status END,
 r.started_at,r.finished_at,COALESCE(NULLIF(c.name,''),NULLIF(r.check_id,''),r.id),
 COALESCE(NULLIF(r.trigger_ref,''),r.check_id,''),r.started_by,r.summary
 FROM observe_check_runs r LEFT JOIN observe_checks c ON c.environment_id=r.environment_id AND c.id=r.check_id
 WHERE r.environment_id=$1 AND r.trigger_type IN ('manual','periodic','stack')`

const workflowRows = `SELECT r.id,'workflow_run','','workflow',r.state,
 r.created_at,r.ended_at,t.name||' #r'||r.revision,r.template,r.owner_id,'编排版本 r'||r.revision
 FROM flow_runs r JOIN flow_templates t ON t.environment_id=r.environment_id AND t.id=r.template
 WHERE r.environment_id=$1`

const releaseRows = `SELECT id,'release','','release',
 status,created_at,
 CASE WHEN status IN ('succeeded','failed','cancelled') THEN updated_at END,
 name,application || COALESCE('@'||NULLIF(artifact_version,''),''),requested_by,operation
 FROM release_activity WHERE environment_id=$1`

var detailPaths = map[string]string{
	"kernel":   "/executions/",
	"workflow": "/workflows/runs/",
	"job":      "/ops/jobs/",
	"release":  "/releases/",
	"check":    "/check-runs/",
}

type recordQuery struct {
	env             string
	from, until     time.Time
	types, statuses []string
	host            string
	object, keyword string
}

func (q recordQuery) includes(t string) bool { return q.types == nil || slices.Contains(q.types, t) }

// 只有固定的来源和条件片段进入 SQL，所有外部参数交给驱动绑定。
func (q recordQuery) records(prefix string) (string, []any) {
	args := []any{q.env, q.from, q.until}
	bind := func(v any) string { args = append(args, v); return "$" + strconv.Itoa(len(args)) }
	common, runs, jobs := "WITH ", "exec_runs", "ops_jobs"
	if q.host != "" {
		args = append(args, q.host)
		common += hostHistorySQL
		runs = "run JOIN exec_runs USING(id)"
		jobs = "job"
	}
	var parts []string
	if q.includes(ExecTypeOpsJob) || q.includes(ExecTypeDeployStack) || q.includes(ExecTypeDeliveryPlan) {
		parts = append(parts, kernelRows+runs+" WHERE exec_runs.environment_id=$1 AND exec_runs.parent_run_id=''")
	}
	if q.includes(ExecTypeOpsJob) {
		parts = append(parts, jobRows+jobs+" WHERE "+standaloneJobs(bind(prefix)))
	}
	if q.includes(ExecTypeOpsJob) && q.host == "" {
		parts = append(parts, checkRows)
	}
	if q.includes(ExecTypeWorkflowRun) && q.host == "" {
		parts = append(parts, workflowRows)
	}
	if q.includes(ExecTypeRelease) {
		// 主机页展示实际下发的每次尝试，其他页面将其并入编排。
		filter := " AND flow_run_id IS NULL"
		if q.host != "" {
			filter = " AND EXISTS(SELECT 1 FROM release_tasks t WHERE t.release_id=release_activity.id AND t.node_id IN (SELECT id FROM node))"
		}
		parts = append(parts, releaseRows+filter)
	}
	// 单独查询编排时主机没有直接记录，仍须区分空列表和不存在的主机。
	if len(parts) == 0 {
		parts = append(parts, kernelRows+"exec_runs WHERE FALSE")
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
	return common + `sources(id,typ,kind,source,status,started,finished,name,object,actor,summary) AS NOT MATERIALIZED (` +
		strings.Join(parts, "\nUNION ALL\n") + `), matching AS NOT MATERIALIZED (SELECT * FROM sources WHERE ` + where + `) `, args
}

func (s TrendService) readRecords(ctx context.Context, tx *sql.Tx, q recordQuery, read func(string, []any) error) error {
	if q.env == "" || s.InEnvironment == nil || s.CheckJobPrefix == "" {
		return errors.New("执行记录查询未配置或环境为空")
	}
	base, args := q.records(s.CheckJobPrefix)
	if q.host != "" || q.includes(ExecTypeOpsJob) || q.includes(ExecTypeDeployStack) {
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
		// 只用编号、来源和时间排序。不同来源可以同号，取本页详情时还要按来源关联。
		stmt := base + `, keys AS (SELECT id,typ,started,source FROM matching), batch AS (
 SELECT id,source FROM keys ORDER BY started DESC,id COLLATE "C" DESC,source COLLATE "C" DESC
 LIMIT $` + strconv.Itoa(len(args)+1) + " OFFSET $" + strconv.Itoa(len(args)+2) + `), page AS (
 SELECT id,typ AS type,kind,source,status,started AS "startedAt",finished AS "finishedAt",name,object,actor,summary
 FROM batch JOIN sources USING(id,source))
 SELECT (SELECT COALESCE(json_object_agg(typ,n),'{}') FROM (SELECT typ,count(*) n FROM keys GROUP BY typ) totals),
 (SELECT COALESCE(json_agg(page ORDER BY "startedAt" DESC,id COLLATE "C" DESC,source COLLATE "C" DESC),'[]') FROM page)`
		if q.host != "" {
			stmt += " FROM selected_host"
		}
		var counts, data []byte
		if err := tx.QueryRowContext(ctx, stmt, append(args, limit, offset)...).Scan(&counts, &data); err != nil {
			return err
		}
		if err := json.Unmarshal(counts, &p.CountsByType); err != nil {
			return err
		}
		for _, n := range p.CountsByType {
			p.Total += n
		}
		if offset >= p.Total {
			return nil
		}
		n := min(limit, p.Total-offset)
		rows := make([]struct {
			ExecutionRecordView
			Kind, Source string
		}, 0, n)
		if err := json.Unmarshal(data, &rows); err != nil {
			return err
		}
		var runs []string
		for _, item := range rows {
			if item.Source == "kernel" && item.Type == ExecTypeDeployStack {
				runs = append(runs, item.ID)
			}
		}
		stacks, err := binding.StackIDs(ctx, tx, q.env, runs)
		if err != nil {
			return err
		}
		prefix := "/api/v1/environments/" + url.PathEscape(q.env)
		p.Items = make([]ExecutionRecordView, 0, n)
		for _, item := range rows {
			row := item.ExecutionRecordView
			row.StartedAt = row.StartedAt.UTC()
			if row.FinishedAt != nil {
				finish := row.FinishedAt.UTC()
				row.FinishedAt = &finish
			}
			path, ok := detailPaths[item.Source]
			if !ok {
				return errors.New("未知的执行记录来源")
			}
			id := row.ID
			if item.Source == "kernel" && stacks[id] != "" {
				row.StackID = stacks[id]
				path, id = "/deploy/stacks/", row.StackID
			}
			row.DetailPath = prefix + path + url.PathEscape(id)
			row.TypeLabel = validExecutionTypes[row.Type]
			switch item.Kind {
			case "service_check":
				row.TypeLabel = "服务检查"
			case "delivery_verify":
				row.TypeLabel = "交付调测"
			}
			p.Items = append(p.Items, row)
		}
		return nil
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
