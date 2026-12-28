package flow

import (
	"encoding/json"
	"hiops/internal/iam/perm"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"hiops/internal/httpx"
	"hiops/internal/openapi"
)

type WorkflowRevision struct {
	ID        string           `json:"id" label:"模板编号"`
	Name      string           `json:"name" label:"模板名称"`
	Revision  int              `json:"revision" label:"修订号"`
	Spec      FlowTemplateSpec `json:"spec" label:"本修订的步骤定义"`
	CreatedAt time.Time        `json:"createdAt" label:"修订时间"`
}

type WorkflowRevisionOption struct {
	ID              string `json:"id" label:"修订候选标识"`
	Template        string `json:"template" label:"模板编号"`
	Name            string `json:"name" label:"模板名称"`
	Revision        int    `json:"revision" label:"修订号"`
	StepCount       int    `json:"stepCount" label:"步骤数"`
	HasDeliveryPlan bool   `json:"hasDeliveryPlan" label:"包含交付工程计划"`
}

type WorkflowRevisionOptions struct {
	Items      []WorkflowRevisionOption `json:"items" label:"当前页修订"`
	NextCursor string                   `json:"nextCursor,omitempty" label:"下一页游标"`
}

func revisionParams() []map[string]any {
	return []map[string]any{
		openapi.StringParameter("query", "q", "模板名称或修订号", false),
		openapi.StringParameter("query", "template", "限定模板编号", false),
		openapi.StringParameter("query", "deploy", "仅列出有应用发布步骤的修订时传 1", false),
		{"name": "limit", "in": "query", "description": "每页条数", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": 100, "default": 20}},
		openapi.StringParameter("query", "cursor", "上一页返回的游标", false),
	}
}

type revisionFilter struct {
	Environment string `json:"e"`
	Actor       string `json:"a"`
	Search      string `json:"q"`
	Template    string `json:"t"`
	Deploy      bool   `json:"d"`
}
type revisionCursor struct {
	Filter   revisionFilter `json:"filter"`
	Name     string         `json:"n"`
	Revision int            `json:"r"`
}

func (s *Service) revisionOptions(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ProjectAuth(w, r, perm.LevelRead)
	if !ok {
		return
	}
	invalid := func(field string) {
		httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, "模板修订查询条件无效", map[string]any{"field": field})
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		invalid("q")
		return
	}
	for key := range q {
		switch key {
		case "q", "template", "deploy", "limit", "cursor":
		default:
			invalid("query")
			return
		}
		v := q.Get(key)
		if len(q[key]) > 1 || !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
			invalid(key)
			return
		}
	}
	p, ok := httpx.ReadCursorParams(w, r, 20, 100)
	if !ok {
		return
	}
	filter := revisionFilter{Environment: r.PathValue("environment"), Actor: a.ID, Search: p.Query, Template: q.Get("template"), Deploy: q.Get("deploy") == "1"}
	if len(filter.Search) > 512 {
		invalid("q")
		return
	}
	if len(filter.Template) > 128 {
		invalid("template")
		return
	}
	if q.Get("deploy") != "" && !filter.Deploy {
		invalid("deploy")
		return
	}
	cursor := revisionCursor{Filter: filter}
	if token := q.Get("cursor"); token != "" {
		if len(token) > 8192 || httpx.DecodeCursor(token, &cursor) != nil || cursor.Filter != filter ||
			!httpx.ValidLabel(cursor.Name) || strings.ContainsRune(cursor.Name, 0) || cursor.Revision < 1 || cursor.Revision > 2147483647 || httpx.EncodeCursor(cursor) != token {
			invalid("cursor")
			return
		}
	}

	// Template names are unique within an environment and remain fixed across revisions.
	// The cursor is exclusive. Inserting a newer revision does not move the next page.
	rows, err := s.DB.QueryContext(r.Context(), `
SELECT t.id,t.name,v.revision,COALESCE(v.step_count,0),v.has_delivery_plan
FROM flow_templates t JOIN flow_versions v
 ON (t.environment_id,t.id)=(v.environment_id,v.template)
WHERE t.environment_id=$1
 AND ($2::text='' OR t.id=$2)
 AND ($3::text='' OR strpos(lower(t.name),lower($3))>0 OR v.revision::text=$4)
 AND ($5::text='' OR t.name>$5 OR (t.name=$5 AND v.revision<$6))
 AND (NOT $7 OR v.has_deploy)
ORDER BY t.name,v.revision DESC LIMIT $8`,
		filter.Environment, filter.Template, filter.Search, strings.TrimPrefix(strings.ToLower(filter.Search), "v"),
		cursor.Name, cursor.Revision, filter.Deploy, p.Limit+1)
	if err != nil {
		httpx.StoreError(w, err)
		return
	}
	defer rows.Close()
	page := WorkflowRevisionOptions{Items: make([]WorkflowRevisionOption, 0, p.Limit)}
	for rows.Next() {
		if len(page.Items) == p.Limit {
			last := page.Items[p.Limit-1]
			page.NextCursor = httpx.EncodeCursor(revisionCursor{Filter: filter, Name: last.Name, Revision: last.Revision})
			break
		}
		var option WorkflowRevisionOption
		if err := rows.Scan(&option.Template, &option.Name, &option.Revision, &option.StepCount, &option.HasDeliveryPlan); err != nil {
			httpx.StoreError(w, err)
			return
		}
		option.ID = option.Template + ":" + strconv.Itoa(option.Revision)
		page.Items = append(page.Items, option)
	}
	if err := rows.Err(); err != nil {
		httpx.StoreError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, page)
}

func (s *Service) readRevision(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	value := r.PathValue("revision")
	revision, err := strconv.ParseInt(value, 10, 32)
	if err != nil || revision <= 0 || strconv.FormatInt(revision, 10) != value {
		httpx.Fail(w, http.StatusBadRequest, "模板修订号无效")
		return
	}
	var item WorkflowRevision
	var raw []byte
	err = s.DB.QueryRowContext(r.Context(), `
SELECT t.id,t.name,v.revision,v.spec,v.created_at FROM flow_versions v
 JOIN flow_templates t ON (t.environment_id,t.id)=(v.environment_id,v.template)
 WHERE v.environment_id=$1 AND v.template=$2 AND v.revision=$3`, r.PathValue("environment"), r.PathValue("template"), revision).
		Scan(&item.ID, &item.Name, &item.Revision, &raw, &item.CreatedAt)
	if err == nil {
		err = json.Unmarshal(raw, &item.Spec)
	}
	if err != nil {
		httpx.StoreError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, item)
}
