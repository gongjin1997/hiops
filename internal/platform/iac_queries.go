package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
	"liveops/internal/iacprovider"
	"liveops/internal/legacymodel"
)

const iacReadPrefix = "/liveops/model/api/deploy/iac"

type iacQuery func(*http.Request) (any, error)

func (s *Server) registerIaCQueries(m *http.ServeMux) {
	for _, op := range []struct {
		path string
		fn   iacQuery
	}{{"/template/detail", s.iacTemplateDetail}, {"/template/version", s.iacTemplateVersions}, {"/stack/parameter", s.iacStackInputs}, {"/progress/subtasks", s.iacSubtasks}} {
		m.Handle("GET "+iacReadPrefix+op.path, s.legacyAccess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			out, err := op.fn(r)
			if err != nil {
				msg := "读取 IaC 数据失败"
				var problem *releaseError
				switch {
				case errors.As(err, &problem):
					msg = problem.message
				case errors.Is(err, iacprovider.ErrNotConfigured):
					msg = err.Error()
				}
				legacymodel.Write(w, r, legacymodel.Response{Code: "5000", Message: msg})
				return
			}
			legacymodel.Write(w, r, legacymodel.Response{Code: "200", Message: "SUCCESS", Data: out})
		})))
	}
}
func iacArgument(r *http.Request, key string) (string, error) {
	v := strings.TrimSpace(r.URL.Query().Get(key))
	if v == "" || len(v) > 512 {
		return "", &releaseError{422, key + "不能为空或超长"}
	}
	return v, nil
}
func (s *Server) iacGet(r *http.Request, path string, q url.Values) (any, error) {
	response, err := s.options.IaCProvider.Do(r.Context(), http.MethodGet, path, q, nil)
	if err != nil {
		return nil, err
	}
	if code := portalText(response, "code"); code != "" && code != "200" && code != "0" && code != "0000" && code != "SUCCESS" {
		return nil, &releaseError{502, "IaC 提供方未完成查询"}
	}
	return response["data"], nil
}

const nativeIaCModels = `SELECT m.id,m.name,m.version,d.detail,m.last_updated_time AS changed,0 AS historical FROM config_model m
 JOIN config_model_detail d ON m.id=d.id WHERE m.app_id=$1 AND m.id=$2 AND lower(m.source)='iac'
 UNION ALL SELECT model_id,name,version,detail,last_updated_time AS changed,1 AS historical FROM config_model_history WHERE app_id=$1 AND model_id=$2 AND lower(source)='iac'`

func (s *Server) iacTemplateDetail(r *http.Request) (any, error) {
	id, err := iacArgument(r, "id")
	if err != nil {
		return nil, err
	}
	version, err := iacArgument(r, "version")
	if err != nil {
		return nil, err
	}
	content, err := readNativeIaCTemplate(r.Context(), s.DB, s.legacyAppID(), id, version)
	if !errors.Is(err, sql.ErrNoRows) {
		return content, err
	}
	return s.readProviderIaCTemplate(r, id, version)
}

type iaCTemplateReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readNativeIaCTemplate(ctx context.Context, db iaCTemplateReader, app, id, version string) (portalInput, error) {
	var raw string
	err := db.QueryRowContext(ctx, "SELECT coalesce(detail,'') FROM ("+nativeIaCModels+") m WHERE version=$3 ORDER BY historical,changed DESC LIMIT 1", app, id, version).Scan(&raw)
	if err != nil {
		return nil, err
	}
	var content portalInput
	var extra any
	if json.Valid([]byte(raw)) {
		decoder := json.NewDecoder(strings.NewReader(raw))
		decoder.UseNumber()
		err = decoder.Decode(&content)
	} else {
		decoder := yaml.NewDecoder(strings.NewReader(raw))
		err = decoder.Decode(&content)
		if err == nil && decoder.Decode(&extra) != io.EOF {
			err = basicInvalid("本地 IaC 模板须为单个声明文档")
		}
	}
	if err != nil || len(content) == 0 {
		return nil, basicInvalid("本地 IaC 模板内容无效")
	}
	if _, err = json.Marshal(content); err != nil {
		return nil, basicInvalid("IaC 模板中的字段或数值无效")
	}
	return content, nil
}

func (s *Server) readProviderIaCTemplate(r *http.Request, id, version string) (portalInput, error) {
	body, err := s.iacGet(r, "/rest/v2/template/detail", url.Values{"id": {id}, "versionid": {id + version}})
	if err != nil {
		return nil, err
	}
	record, _ := body.(map[string]any)
	content := mapField(record, "content")
	if len(content) == 0 {
		return nil, &releaseError{404, "IaC 模板版本没有内容"}
	}
	return content, nil
}

func (s *Server) iacTemplateVersions(r *http.Request) (any, error) {
	id, err := iacArgument(r, "id")
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.QueryContext(r.Context(), `SELECT v FROM (SELECT DISTINCT ON(version) version,changed,jsonb_build_object('id',id,'name',name,'version',version,'versionid',id||version,'lastUpdatedTime',changed) AS v
 FROM (`+nativeIaCModels+`) m ORDER BY version,historical,changed DESC) versions ORDER BY changed DESC NULLS LAST,version DESC`, s.legacyAppID(), id)
	if err != nil {
		return nil, err
	}
	data := []json.RawMessage{}
	for rows.Next() {
		var row json.RawMessage
		if err = rows.Scan(&row); err != nil {
			rows.Close()
			return nil, err
		}
		data = append(data, row)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	if len(data) > 0 {
		return data, nil
	}
	body, err := s.iacGet(r, "/rest/v2/template/version/list", url.Values{"id": {id}})
	if err != nil {
		return nil, err
	}
	list, ok := body.([]any)
	if !ok {
		return nil, &releaseError{502, "IaC 模板版本列表无效"}
	}
	return list, nil
}
func stackInputs(name string, inputs map[string]any, admin bool) []portalInput {
	keys := make([]string, 0, len(inputs))
	for k := range inputs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]portalInput, 0, len(keys))
	for _, k := range keys {
		item, ok := inputs[k].(map[string]any)
		if !ok {
			continue
		}
		value := portalText(item, "value")
		if !admin && (item["sensitive"] == true || item["noEcho"] == true) {
			value = "********"
		}
		out = append(out, portalInput{"mapping": name, "name": k, "value": value})
	}
	return out
}
func (s *Server) iacStackInputs(r *http.Request) (any, error) {
	name, err := iacArgument(r, "name")
	if err != nil {
		return nil, err
	}
	// A completed native installation retains the exact configuration that ran.
	var raw string
	err = s.DB.QueryRowContext(r.Context(), `SELECT config_content FROM relay_releases WHERE project_id=$1 AND status='succeeded'
 AND lower(name)=lower($2) ORDER BY updated_at DESC,id DESC LIMIT 1`, s.legacyProject(), name).Scan(&raw)
	admin := r.Header.Get("LiveOps-Role") == "admin"
	if err == nil {
		var cfg map[string]any
		if json.Unmarshal([]byte(raw), &cfg) == nil {
			if inputs, ok := cfg["inputs"].(map[string]any); ok {
				return stackInputs(name, inputs, admin), nil
			}
		}
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	body, err := s.iacGet(r, "/rest/v1/stack/list", url.Values{"name": {name}, "pageNum": {"1"}, "pageSize": {"100"}})
	if err != nil {
		return nil, err
	}
	stacks, ok := body.([]any)
	if !ok && body != nil {
		return nil, &releaseError{502, "IaC 资源栈列表无效"}
	}
	for _, v := range stacks {
		stack, _ := v.(map[string]any)
		if !strings.EqualFold(portalText(stack, "name"), name) {
			continue
		}
		id := portalText(stack, "id")
		if id == "" {
			continue
		}
		body, err = s.iacGet(r, "/rest/v1/stack/eaas/info", url.Values{"id": {id}, "detail": {"true"}})
		if err != nil {
			return nil, err
		}
		record, _ := body.(map[string]any)
		content, _ := record["content"].(map[string]any)
		inputs, _ := content["inputs"].(map[string]any)
		return stackInputs(name, inputs, admin), nil
	}
	return []any{}, nil
}

const subtaskStatus = `CASE status WHEN 'succeeded' THEN 'SUCCESS' WHEN 'failed' THEN 'FAILED' WHEN 'running' THEN 'RUNNING' WHEN 'cancelled' THEN 'CANCELLED' ELSE 'PENDING' END`

func (s *Server) iacSubtasks(r *http.Request) (any, error) {
	id, err := iacArgument(r, "id")
	if err != nil {
		return nil, err
	}
	q := r.URL.Query()
	page, e1 := strconv.ParseInt(q.Get("pageNum"), 10, 32)
	size, e2 := strconv.ParseInt(q.Get("pageSize"), 10, 32)
	if e1 != nil || e2 != nil || page < 1 || size < 1 {
		return nil, &releaseError{422, "分页参数无效"}
	}
	p := s.legacyProject()
	var exists bool
	err = s.DB.QueryRowContext(r.Context(), "SELECT EXISTS(SELECT 1 FROM relay_releases WHERE project_id=$1 AND id=$2)", p, id).Scan(&exists)
	if err != nil {
		return nil, err
	}
	filter := q.Get("status")
	if exists {
		tx, err := s.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		summary := map[string]int64{"totalNum": 0}
		rows, err := tx.QueryContext(r.Context(), "SELECT "+subtaskStatus+",count(*) FROM relay_release_tasks WHERE release_id=$1 GROUP BY 1", id)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var state string
			var count int64
			if err = rows.Scan(&state, &count); err != nil {
				rows.Close()
				return nil, err
			}
			summary[state] = count
			summary["totalNum"] += count
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
		detail, err := projectRows(r.Context(), tx, `SELECT id,node_name AS name,node_id AS "nodeId",progress,message,attempt,available_at AS "scheduledTime",updated_at AS "updateTime",`+subtaskStatus+` AS status FROM relay_release_tasks
 WHERE release_id=$1 AND ($2='' OR `+subtaskStatus+`=upper($2)) ORDER BY queue_seq LIMIT $3 OFFSET $4`, id, filter, size, (page-1)*size)
		if err != nil {
			return nil, err
		}
		return portalInput{"summary": summary, "detail": detail}, tx.Commit()
	}
	summary, err := s.iacGet(r, "/rest/console/v1/stack/progress", url.Values{"id": {id}})
	if err != nil {
		return nil, err
	}
	params := url.Values{"id": {id}, "pageNum": {q.Get("pageNum")}, "pageSize": {q.Get("pageSize")}}
	if filter != "" {
		params.Set("status", filter)
	}
	detail, err := s.iacGet(r, "/rest/console/v1/stack/subtasks", params)
	if err != nil {
		return nil, err
	}
	if summary == nil {
		summary = portalInput{}
	} else if _, ok := summary.(map[string]any); !ok {
		return nil, &releaseError{502, "IaC 子任务统计无效"}
	}
	if detail == nil {
		detail = []any{}
	} else if _, ok := detail.([]any); !ok {
		return nil, &releaseError{502, "IaC 子任务列表无效"}
	}
	return portalInput{"summary": summary, "detail": detail}, nil
}
