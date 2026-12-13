package ops

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"hiops/internal/execution"
	"hiops/internal/httpx"
)

const BasicPrefix = httpx.LegacyPrefix + "/foundation/api/basicom"
const DeployPrefix = httpx.LegacyPrefix + "/opsAppDeploy/api/deploy"

//go:embed dashboard.sql
var DashboardSchema string

// VisitStandaloneJobsTx reads the scoped environment, where appid identifies
// an application, not the environment. Transport jobs belong to their parent
// execution. Direct stack commands and stack configuration pushes are jobs.
func VisitStandaloneJobsTx(ctx context.Context, tx *sql.Tx, w execution.TrendWindow, visit func(execution.TrendRecord)) error {
	rows, err := tx.QueryContext(ctx, `SELECT j.job_oid,COALESCE(COALESCE(j.start_time,j.created_date) AT TIME ZONE 'UTC',now()),j.status,
 CASE WHEN lower(j.status) IN ('success','succeeded','fail','failed','cancel','cancelled') THEN j.last_updated_date AT TIME ZONE 'UTC' END,
 COALESCE(j.job_name,''),concat_ws('/',NULLIF(j.appid,''),NULLIF(j.job_group,'')),COALESCE(j.created_by,''),COALESCE(j.job_group,'')
 FROM ops_jobs j
 WHERE ($5 OR (COALESCE(j.start_time,j.created_date) >= ($1::timestamptz AT TIME ZONE 'UTC')
 AND COALESCE(j.start_time,j.created_date) < ($2::timestamptz AT TIME ZONE 'UTC')))
 AND j.created_by IS DISTINCT FROM 'execution-kernel'
 AND NOT EXISTS (SELECT 1 FROM ops_basic_jobs b WHERE b.job=j.job_oid AND
    (starts_with(b.fingerprint,$3) OR starts_with(b.fingerprint,$4) OR b.parameters ? 'modelScript'))`,
		w.From, w.Until, ServiceCheckFingerprintPrefix, ModelFileFingerprintPrefix, w.IncludeUndated)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var r execution.TrendRecord
		if err := rows.Scan(&r.ID, &r.StartedAt, &r.Status, &r.FinishedAt, &r.Name, &r.Object, &r.Actor, &r.Summary); err != nil {
			return err
		}
		visit(r)
	}
	return rows.Err()
}

// ReadJobDetailTx retains direct access to transport jobs independently of
// their inclusion in the top-level list.
func ReadJobDetailTx(ctx context.Context, tx *sql.Tx, id string) (execution.RecordDetail, error) {
	var result execution.RecordDetail
	var name, app, group, actor, content, log string
	var start time.Time
	var end sql.NullTime
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(job_name,''),appid,COALESCE(job_group,''),status,COALESCE(created_by,''),COALESCE(content,''),
 COALESCE(COALESCE(start_time,created_date) AT TIME ZONE 'UTC',now()),
 CASE WHEN lower(status) IN ('success','succeeded','fail','failed','cancel','cancelled') THEN last_updated_date AT TIME ZONE 'UTC' END,
 COALESCE((SELECT running_log FROM ops_job_logs WHERE job_oid=$1 ORDER BY created_date DESC LIMIT 1),'')
 FROM ops_jobs WHERE job_oid=$1`, id).Scan(&name, &app, &group, &result.Status, &actor, &content, &start, &end, &log)
	if err != nil {
		return result, err
	}
	result.Fields = map[string]any{"name": name, "appId": app, "jobGroup": group, "actor": actor, "startedAt": start, "endedAt": end.Time, "content": content, "runningLog": log}
	return result, nil
}

func (s opsService) registerDashboard(mux *http.ServeMux) {
	for _, op := range []struct {
		method, path string
		fn           func(*http.Request, httpx.PortalViewer) (httpx.JSONMap, error)
	}{
		{"GET", BasicPrefix + "/job", s.jobs},
		{"POST", DeployPrefix + "/queryLogs", s.deploymentLogs},
	} {
		mux.HandleFunc(op.method+" "+op.path, func(w http.ResponseWriter, r *http.Request) {
			v, ok := s.authorize(w, r, false)
			if !ok {
				return
			}
			value, err := op.fn(r, v)
			if err != nil {
				if r.Method == "POST" {
					value = httpx.JSONMap{"code": "201", "msg": "业务数据查找失败"}
				} else {
					value = httpx.Failed("作业查询失败")
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(value)
		})
	}
}

var jobNamePattern = regexp.MustCompile("^[一-龥a-zA-Z0-9._-]*$")
var jobCodePattern = regexp.MustCompile("^[a-zA-Z0-9._-]*$")

func (s opsService) jobs(r *http.Request, v httpx.PortalViewer) (httpx.JSONMap, error) {
	q := r.URL.Query()
	page, e := strconv.ParseInt(q.Get("pageNum"), 10, 32)
	size, e2 := strconv.ParseInt(q.Get("pageSize"), 10, 32)
	if e != nil || e2 != nil || page < 1 || size < 1 {
		return httpx.Failed("分页参数异常"), nil
	}
	where := " FROM ops_jobs WHERE appid=$1"
	args := []any{v.App}
	for _, f := range []struct {
		k, where string
		pat      *regexp.Regexp
	}{{"jobName", "job_name LIKE", jobNamePattern}, {"jobType", "job_group =", jobCodePattern}, {"status", "status =", jobCodePattern},
		{"applyType", "apply_type =", nil}, {"startTime", "created_date >=", nil}, {"endTime", "created_date <=", nil}} {
		val := q.Get(f.k)
		if val == "" {
			continue
		}
		if f.pat != nil && (!f.pat.MatchString(val) || len([]rune(val)) > 32) {
			return httpx.Failed("作业查询参数错误"), nil
		}
		if f.k == "jobName" {
			val = "%" + val + "%"
		}
		if f.k == "applyType" {
			n, e := strconv.Atoi(val)
			if e != nil || n < 0 || n > 3 {
				return httpx.Failed("关联单号类型参数错误"), nil
			}
		}
		args = append(args, val)
		where += fmt.Sprintf(" AND %s $%d", f.where, len(args))
	}
	var total int64
	if e = s.db.QueryRowContext(r.Context(), "SELECT count(*)"+where, args...).Scan(&total); e != nil {
		return nil, e
	}
	pages := (total + size - 1) / size
	if page > 1 && page > pages {
		return httpx.Failed("页码不能比总页数大"), nil
	}
	query := `SELECT jsonb_strip_nulls(jsonb_build_object('jobOid',job_oid,'jobName',job_name,'jobGroup',job_group,'status',status,'content',content,'timeout',timeout,'applyType',apply_type,'fourName',four_name,'appid',appid,'createdBy',created_by,'createdDate',to_char(created_date,'YYYY-MM-DD HH24:MI:SS'),'lastUpdatedBy',last_updated_by,'lastUpdatedDate',to_char(last_updated_date,'YYYY-MM-DD HH24:MI:SS')))` + where + fmt.Sprintf(" ORDER BY created_date DESC,job_oid LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
	rows, e := s.db.QueryContext(r.Context(), query, append(args, size, (page-1)*size)...)
	if e != nil {
		return nil, e
	}
	items, e := httpx.DecodeJSONRows(rows)
	if e == nil {
		e = rows.Err()
	}
	return httpx.Succeeded(httpx.JSONMap{"list": items, "total": total, "pageNum": page, "pageSize": size, "totalPage": pages}), e
}
func (s opsService) deploymentLogs(r *http.Request, v httpx.PortalViewer) (httpx.JSONMap, error) {
	body, err := httpx.RequestDoc(r)
	if err != nil {
		return httpx.JSONMap{"code": "201", "msg": "请求体错误"}, nil
	}
	where := " FROM deploy_stacks WHERE family='dp_appmodel_job_t' AND payload->>'appId'=$1 AND payload->>'parentId' IS NULL"
	args := []any{v.App}
	for _, k := range []string{"jobId", "jobName", "amName", "amType", "amId", "status", "fourNumber", "fourNumberType", "environmentId"} {
		if val := httpx.StringVal(body[k]); val != "" {
			args = append(args, val)
			if k == "jobId" {
				where += fmt.Sprintf(" AND payload->>'jobId'=$%d", len(args))
			} else {
				where += fmt.Sprintf(" AND strpos(payload->>'%s',$%d)>0", k, len(args))
			}
		}
	}
	if val := body["jobIds"]; val != nil {
		var raw []byte
		if st, ok := val.(string); ok {
			raw = []byte(st)
		} else {
			raw, _ = json.Marshal(val)
		}
		var ids []string
		if err = json.Unmarshal(raw, &ids); err != nil {
			return httpx.JSONMap{"code": "201", "msg": "jobIds格式错误"}, nil
		}
		args = append(args, string(raw))
		where += fmt.Sprintf(" AND payload->>'jobId' IN (SELECT jsonb_array_elements_text($%d::jsonb))", len(args))
	}
	if app := httpx.StringVal(body["appId"]); app != "" && app != v.App {
		return httpx.JSONMap{"code": "201", "msg": "不能查询应用范围外的数据"}, nil
	}
	var total int
	if err = s.db.QueryRowContext(r.Context(), "SELECT count(*)"+where, args...).Scan(&total); err != nil {
		return nil, err
	}
	page, size := httpx.IntVal(body["pageNum"]), httpx.IntVal(body["pageSize"])
	if page <= 0 {
		page, size = 1, 10
	}
	if size <= 0 {
		size = 10
	}
	rows, err := s.db.QueryContext(r.Context(), "SELECT payload"+where+fmt.Sprintf(" ORDER BY payload->>'createDate' DESC,seq LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2), append(args, size, int64(page-1)*int64(size))...)
	if err != nil {
		return nil, err
	}
	entries, err := httpx.DecodeJSONRows(rows)
	if err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if httpx.StringVal(body["jobId"]) != "" {
		for _, job := range entries {
			if err := s.expandJob(r, v.App, job, map[string]bool{}); err != nil {
				return nil, err
			}
		}
	}
	return httpx.JSONMap{"code": "200", "data": entries, "total": total}, nil
}
func (s opsService) related(r *http.Request, app, family, key, value string) ([]httpx.JSONMap, error) {
	table := "deploy_stack_logs"
	switch family {
	case "dp_appmodel_task_t":
		table = "deploy_stack_tasks"
	case "dp_appmodel_job_t":
		table = "deploy_stacks"
	}
	rows, err := s.db.QueryContext(r.Context(), "SELECT payload FROM "+table+" WHERE family=$1 AND payload->>$2=$3 AND (payload->>'appId' IS NULL OR payload->>'appId'=$4) ORDER BY seq", family, key, value, app)
	if err != nil {
		return nil, err
	}
	items, err := httpx.DecodeJSONRows(rows)
	if err != nil {
		return nil, err
	}
	return items, rows.Err()
}
func secretTag(s string) bool {
	s = strings.ToLower(s)
	for _, part := range []string{"pwd", "passwd", "password"} {
		if strings.HasPrefix(s, part) || strings.HasSuffix(s, part) {
			return true
		}
	}
	return false
}
func maskTask(task httpx.JSONMap) {
	raw := httpx.StringVal(task["execBody"])
	var body httpx.JSONMap
	if json.Unmarshal([]byte(raw), &body) != nil {
		return
	}
	for k := range body {
		if secretTag(k) {
			body[k] = "*****"
		}
	}
	var list []any
	switch x := body["scriptParams"].(type) {
	case []any:
		list = x
	case string:
		_ = json.Unmarshal([]byte(x), &list)
	}
	if len(list) > 0 {
		for _, item := range list {
			v, _ := item.(map[string]any)
			if v != nil && (secretTag(httpx.StringVal(v["type"])) || secretTag(httpx.StringVal(v["key"]))) {
				v["value"] = "*****"
			}
		}
		raw, _ := json.Marshal(list)
		body["scriptParams"] = string(raw)
	}
	encoded, _ := json.Marshal(body)
	task["execBody"] = string(encoded)
}
func (s opsService) expandJob(r *http.Request, app string, job httpx.JSONMap, ancestors map[string]bool) error {
	id := httpx.StringVal(job["jobId"])
	if ancestors[id] {
		return fmt.Errorf("cyclic application job")
	}
	ancestors[id] = true
	defer delete(ancestors, id)
	tasks, _ := job["taskList"].([]any)
	for i, item := range tasks {
		entry, _ := item.(map[string]any)
		if entry == nil {
			continue
		}
		id := httpx.StringVal(entry["taskId"])
		typ := strings.ToLower(httpx.StringVal(entry["taskType"]))
		if typ == "app" || typ == "common" {
			rows, err := s.related(r, app, "dp_appmodel_job_t", "jobId", id)
			if err != nil {
				return err
			}
			if len(rows) > 0 {
				if err := s.expandJob(r, app, rows[0], ancestors); err != nil {
					return err
				}
				tasks[i] = rows[0]
			}
		} else {
			rows, err := s.related(r, app, "dp_appmodel_task_t", "taskId", id)
			if err != nil {
				return err
			}
			if len(rows) > 0 {
				maskTask(rows[0])
				logs, err := s.related(r, app, "dp_appmodel_tasklog_t", "taskId", id)
				if err != nil {
					return err
				}
				rows[0]["hostInfos"] = logs
				tasks[i] = rows[0]
			}
		}
	}
	hosts, err := s.related(r, app, "dp_appmodel_joblog_t", "jobId", id)
	if err != nil {
		return err
	}
	view := []httpx.JSONMap{}
	for _, host := range hosts {
		view = append(view, httpx.JSONMap{"ip": host["ipStr"], "hostName": host["hostName"]})
	}
	job["hostAll"] = view
	return nil
}
