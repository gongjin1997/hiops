package legacysystem

import (
	"database/sql"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const BasicPrefix = "/liveops/foundation/api/basicom"
const DeployPrefix = "/liveops/opsAppDeploy/api/deploy"

//go:embed dashboard.sql
var DashboardSchema string

func (s Service) registerDashboard(mux *http.ServeMux) {
	for _, op := range []struct {
		method, path string
		fn           func(*http.Request, Viewer) (jsonMap, error)
	}{
		{"GET", BasicPrefix + "/statis/summary", s.summary}, {"GET", BasicPrefix + "/statis/log", s.monthlyJobs}, {"GET", BasicPrefix + "/job", s.jobs},
		{"POST", DeployPrefix + "/queryStaticLogs", s.deploymentMonths}, {"POST", DeployPrefix + "/queryLogs", s.deploymentLogs},
	} {
		mux.HandleFunc(op.method+" "+op.path, func(w http.ResponseWriter, r *http.Request) {
			v, ok := s.authorize(w, r, false)
			if !ok {
				return
			}
			value, err := op.fn(r, v)
			if err != nil {
				if r.Method == "POST" {
					value = jsonMap{"code": "201", "msg": "业务数据查找失败"}
				} else {
					value = failed("作业查询失败")
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(value)
		})
	}
}
func succeeded(data any) jsonMap { return jsonMap{"code": "200", "message": "SUCCESS", "data": data} }
func failed(message string) jsonMap {
	return jsonMap{"code": "201", "message": message, "data": []any{}}
}
func (s Service) summary(r *http.Request, v Viewer) (jsonMap, error) {
	var files, scripts int64
	err := s.db.QueryRowContext(r.Context(), "SELECT (SELECT count(*) FROM ops_file_t WHERE appid=$1),(SELECT count(*) FROM ops_script_t WHERE appid=$1 OR authority=0)", v.App).Scan(&files, &scripts)
	return succeeded(jsonMap{"hostcount": 0, "assigncount": 0, "filecount": files, "scriptcount": scripts}), err
}
func month0(now time.Time) time.Time {
	return time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
}
func (s Service) monthlyJobs(r *http.Request, v Viewer) (jsonMap, error) {
	months, err := strconv.Atoi(r.URL.Query().Get("month"))
	if err != nil {
		return failed("基础运维统计查询失败"), nil
	}
	if months < 1 || months > 12 {
		return failed("月份请输入1到12之间"), nil
	}
	// Job dates are database-local timestamps. The release counts distinct dates
	// and includes both interval endpoints.
	rows, err := s.db.QueryContext(r.Context(), `
WITH bounds AS (SELECT date_trunc('month', localtimestamp) AS current_month)
SELECT to_char(t, 'YYYY-MM'), count(DISTINCT j.created_date)
FROM bounds CROSS JOIN LATERAL generate_series(
	current_month - ($2::int - 1) * interval '1 month', current_month, interval '1 month'
) AS months(t)
LEFT JOIN ops_job_t j ON j.appid = $1 AND j.created_date BETWEEN t AND t + interval '1 month'
GROUP BY t ORDER BY t`, v.App, months)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []jsonMap{}
	for rows.Next() {
		var month string
		var n int
		if e := rows.Scan(&month, &n); e != nil {
			return nil, e
		}
		out = append(out, jsonMap{"createdDate": month, "count": n})
	}
	return succeeded(out), rows.Err()
}

var jobNamePattern = regexp.MustCompile("^[一-龥a-zA-Z0-9._-]*$")
var jobCodePattern = regexp.MustCompile("^[a-zA-Z0-9._-]*$")

func (s Service) jobs(r *http.Request, v Viewer) (jsonMap, error) {
	q := r.URL.Query()
	page, e := strconv.ParseInt(q.Get("pageNum"), 10, 32)
	size, e2 := strconv.ParseInt(q.Get("pageSize"), 10, 32)
	if e != nil || e2 != nil || page < 1 || size < 1 {
		return failed("分页参数异常"), nil
	}
	where := " FROM ops_job_t WHERE appid=$1"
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
			return failed("作业查询参数错误"), nil
		}
		if f.k == "jobName" {
			val = "%" + val + "%"
		}
		if f.k == "applyType" {
			n, e := strconv.Atoi(val)
			if e != nil || n < 0 || n > 3 {
				return failed("四号类型参数错误"), nil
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
		return failed("页码不能比总页数大"), nil
	}
	query := `SELECT jsonb_strip_nulls(jsonb_build_object('jobOid',job_oid,'jobName',job_name,'jobGroup',job_group,'status',status,'content',content,'timeout',timeout,'applyType',apply_type,'fourName',four_name,'appid',appid,'createdBy',created_by,'createdDate',to_char(created_date,'YYYY-MM-DD HH24:MI:SS'),'lastUpdatedBy',last_updated_by,'lastUpdatedDate',to_char(last_updated_date,'YYYY-MM-DD HH24:MI:SS')))` + where + fmt.Sprintf(" ORDER BY created_date DESC,job_oid LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
	rows, e := s.db.QueryContext(r.Context(), query, append(args, size, (page-1)*size)...)
	if e != nil {
		return nil, e
	}
	items, e := decodeRows(rows)
	return succeeded(jsonMap{"list": items, "total": total, "pageNum": page, "pageSize": size, "totalPage": pages}), e
}
func requestDoc(r *http.Request) (jsonMap, error) {
	var doc jsonMap
	d := json.NewDecoder(r.Body)
	d.UseNumber()
	err := d.Decode(&doc)
	return doc, err
}
func (s Service) deploymentMonths(r *http.Request, v Viewer) (jsonMap, error) {
	body, err := requestDoc(r)
	if err != nil || body["month"] == nil {
		return jsonMap{"code": "201", "msg": "业务执行失败!"}, nil
	}
	months := iValue(body["month"])
	if months < 1 || months > 12 {
		months = 6
	}
	first := month0(time.Now()).AddDate(0, 1-months, 0)
	rows, err := s.db.QueryContext(r.Context(), `SELECT left(payload->>'createDate',7),count(*) FROM liveops_deployment_doc WHERE family='dp_appmodel_job_t' AND payload->>'appId'=$1 AND payload->>'createDate'>$2 GROUP BY 1`, v.App, first.Format("2006-01-02 15:04:05"))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var n int
		var key string
		if err = rows.Scan(&key, &n); err != nil {
			return nil, err
		}
		counts[key] = n
	}
	out := []jsonMap{}
	for i := 0; i < months; i++ {
		month := first.AddDate(0, i, 0).Format("2006-01")
		out = append(out, jsonMap{"createDate": month, "count": counts[month]})
	}
	return jsonMap{"code": "200", "data": out}, rows.Err()
}
func decodeRows(rows *sql.Rows) ([]jsonMap, error) {
	defer rows.Close()
	out := []jsonMap{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var m jsonMap
		d := json.NewDecoder(strings.NewReader(string(raw)))
		d.UseNumber()
		if err := d.Decode(&m); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
func (s Service) deploymentLogs(r *http.Request, v Viewer) (jsonMap, error) {
	body, err := requestDoc(r)
	if err != nil {
		return jsonMap{"code": "201", "msg": "请求体错误"}, nil
	}
	where := " FROM liveops_deployment_doc WHERE family='dp_appmodel_job_t' AND payload->>'appId'=$1 AND payload->>'parentId' IS NULL"
	args := []any{v.App}
	for _, k := range []string{"jobId", "jobName", "amName", "amType", "amId", "status", "fourNumber", "fourNumberType", "environmentId"} {
		if val := stringVal(body[k]); val != "" {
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
			return jsonMap{"code": "201", "msg": "jobIds格式错误"}, nil
		}
		args = append(args, string(raw))
		where += fmt.Sprintf(" AND payload->>'jobId' IN (SELECT jsonb_array_elements_text($%d::jsonb))", len(args))
	}
	if app := stringVal(body["appId"]); app != "" && app != v.App {
		return jsonMap{"code": "201", "msg": "不能查询应用范围外的数据"}, nil
	}
	var total int
	if err = s.db.QueryRowContext(r.Context(), "SELECT count(*)"+where, args...).Scan(&total); err != nil {
		return nil, err
	}
	page, size := iValue(body["pageNum"]), iValue(body["pageSize"])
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
	entries, err := decodeRows(rows)
	if err != nil {
		return nil, err
	}
	if stringVal(body["jobId"]) != "" {
		for _, job := range entries {
			if err := s.expandJob(r, v.App, job, map[string]bool{}); err != nil {
				return nil, err
			}
		}
	}
	return jsonMap{"code": "200", "data": entries, "total": total}, nil
}
func (s Service) related(r *http.Request, app, family, key, value string) ([]jsonMap, error) {
	rows, err := s.db.QueryContext(r.Context(), "SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND payload->>$2=$3 AND (payload->>'appId' IS NULL OR payload->>'appId'=$4) ORDER BY seq", family, key, value, app)
	if err != nil {
		return nil, err
	}
	return decodeRows(rows)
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
func maskTask(task jsonMap) {
	raw := stringVal(task["execBody"])
	var body jsonMap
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
			if v != nil && (secretTag(stringVal(v["type"])) || secretTag(stringVal(v["key"]))) {
				v["value"] = "*****"
			}
		}
		raw, _ := json.Marshal(list)
		body["scriptParams"] = string(raw)
	}
	encoded, _ := json.Marshal(body)
	task["execBody"] = string(encoded)
}
func (s Service) expandJob(r *http.Request, app string, job jsonMap, ancestors map[string]bool) error {
	id := stringVal(job["jobId"])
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
		id := stringVal(entry["taskId"])
		typ := strings.ToLower(stringVal(entry["taskType"]))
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
	// Previous history import deliberately dropped the original task list.
	// Independently reconciled resource steps have their own safe projection.
	if len(tasks) == 0 && stringVal(job["esImportState"]) == "pending-review" &&
		stringVal(job["esImportDigest"]) != "" && stringVal(job["esImportSourceApp"]) != "" {
		recovered, err := s.archivedResourceJobTasks(r, app, id, stringVal(job["esImportSourceApp"]))
		if err != nil {
			return err
		}
		if len(recovered) > 0 {
			job["taskList"] = recovered
		}
	}
	hosts, err := s.related(r, app, "dp_appmodel_joblog_t", "jobId", id)
	if err != nil {
		return err
	}
	view := []jsonMap{}
	for _, host := range hosts {
		view = append(view, jsonMap{"ip": host["ipStr"], "hostName": host["hostName"]})
	}
	job["hostAll"] = view
	return nil
}

func (s Service) archivedResourceJobTasks(r *http.Request, app, job, source string) ([]jsonMap, error) {
	rows, err := s.db.QueryContext(r.Context(), `SELECT jsonb_build_object(
  'taskId',t.id,'taskType',t.payload->'taskType','taskName',t.payload->'taskName',
  'status',t.payload->'status','endDate',t.payload->'endDate','execBody','{}',
  'hostInfos',coalesce((SELECT jsonb_agg(jsonb_build_object(
      'logId',l.id,'taskId',t.id,'taskType',t.payload->'taskType','status',l.payload->'status',
      'endDate',l.payload->'endDate','execResult',l.payload->'execResult') ORDER BY l.seq)
     FROM liveops_deployment_doc l WHERE l.family='dp_appmodel_tasklog_t'
      AND l.payload->>'appId'=$1 AND l.payload->>'taskId'=t.id
      AND ((t.payload->>'taskType'='createCloudDns' AND l.payload->'originalDNSReceipt'='true'::jsonb)
       OR (t.payload->>'taskType'='gaussOp' AND l.payload->>'taskType'='gaussOp'
        AND l.payload->>'esImportSourceApp'=$3 AND l.payload->>'esImportState'='pending-review'
        AND l.payload->>'esImportDigest' IS NOT NULL AND l.payload ? 'originalGaussAcceptedId'
        AND l.payload->>'status'=t.payload->>'status'))),'[]'::jsonb))
 FROM liveops_deployment_doc t WHERE t.family='dp_appmodel_task_t'
  AND t.payload->>'appId'=$1 AND t.payload->>'jobId'=$2 AND t.payload->>'esImportSourceApp'=$3
  AND t.payload->>'esImportState'='pending-review'
  AND t.payload->>'esImportDigest' IS NOT NULL AND t.payload->>'status' IN ('success','fail')
  AND ((t.payload->>'taskType'='createCloudDns' AND t.payload->>'originalDNSReceipt'=t.payload->>'status')
   OR (t.payload->>'taskType'='gaussOp' AND t.payload->>'originalGaussReceipt'=t.payload->>'status'))
 ORDER BY t.seq`, app, job, source)
	if err != nil {
		return nil, err
	}
	return decodeRows(rows)
}
