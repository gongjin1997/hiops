package api

import (
	"database/sql"
	"net/http"
	"strings"
	"time"

	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

// DeploymentRecord 只投影已有的堆栈或安装任务。编号与来源一起标识记录，
// 不建立第二份状态，也不把软件的应用名当成交付服务名。
type DeploymentRecord struct {
	FoundationState string    `json:"foundationState,omitempty" enum:"current,history" label:"基础软件当前检查或历史记录"`
	ID              string    `json:"id" label:"记录编号"`
	EnvID           string    `json:"envId" label:"所属环境"`
	Kind            string    `json:"kind" label:"部署来源" enum:"template,run-group,release" required:"true"`
	Name            string    `json:"name" label:"部署名称"`
	ServiceName     string    `json:"serviceName,omitempty" label:"堆栈关联服务"`
	Application     string    `json:"application,omitempty" label:"软件应用"`
	SourceID        string    `json:"sourceId" label:"模板、组合模板或制品编号"`
	SourceName      string    `json:"sourceName" label:"模板、组合模板或制品名称"`
	SourceVersion   string    `json:"sourceVersion" label:"版本"`
	SourceRevision  string    `json:"sourceRevision,omitempty" label:"模板修订"`
	MemberCount     int       `json:"memberCount,omitempty" label:"组合模板成员数"`
	Operation       string    `json:"operation,omitempty" label:"发布操作"`
	ConfigVersionID string    `json:"configVersionId,omitempty" label:"配置修订"`
	NodeCount       int       `json:"nodeCount" required:"true" label:"发布目标数"`
	ExecutionRunID  string    `json:"executionRunId" label:"堆栈执行编号"`
	CanRetry        bool      `json:"canRetry" required:"true" label:"有可重试的步骤或节点"`
	CanRollback     bool      `json:"canRollback" required:"true" label:"有可回滚的节点"`
	Status          string    `json:"status" label:"执行状态"`
	CreatedBy       string    `json:"createdBy" label:"发起人"`
	CreatedAt       time.Time `json:"createdAt" label:"受理时间"`
	StartedAt       string    `json:"startedAt,omitempty" label:"首次开始时间"`
	seq             int64
}

type DeploymentPage struct {
	Items      []DeploymentRecord `json:"items" label:"部署记录" required:"true"`
	NextCursor string             `json:"nextCursor,omitempty" label:"下一页游标"`
}

type recordScope struct{ Env, Kind, Application, Service, Status, Search string }
type recordCursor struct {
	Scope recordScope
	At    time.Time
	Seq   int64
	ID    string
}

func (s *Service) listDeployments(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, perm.LevelRead)
	if !ok {
		return
	}
	pg, ok := httpx.ReadCursorParams(w, r, "before", 100, httpx.MaxPageSize, "kind", "application", "serviceName", "status", "q")
	if !ok {
		return
	}
	q := pg.Values
	f := recordScope{Env: scope.env, Kind: q.Get("kind"), Application: q.Get("application"), Service: q.Get("serviceName"), Status: q.Get("status"), Search: pg.Query}
	fail := func(field string) {
		httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, "部署查询条件无效", map[string]any{"field": field})
	}
	switch {
	case f.Kind != "" && f.Kind != "template" && f.Kind != "run-group" && f.Kind != "release":
		fail("kind")
		return
	case f.Status != "" && f.Status != "queued" && f.Status != stackUnavailable && !execution.ValidStatus(f.Status):
		fail("status")
		return
	case f.Application != "" && (!httpx.ValidSlug(f.Application) || f.Kind != "" && f.Kind != "release" || f.Service != ""):
		fail("application")
		return
	case f.Service != "" && (len([]rune(f.Service)) > 128 || f.Kind == "release" || f.Service != strings.TrimSpace(f.Service)):
		fail("serviceName")
		return
	case len(f.Search) > 256:
		fail("q")
		return
	}
	var before recordCursor
	var at any
	if pg.Cursor != "" {
		if httpx.DecodeCursor(pg.Cursor, &before) != nil || before.Scope != f || before.At.IsZero() || before.ID == "" || strings.ContainsRune(before.ID, 0) || before.Seq < 0 || httpx.EncodeCursor(before) != pg.Cursor {
			fail("before")
			return
		}
		at = before.At
	}
	items, err := store.Rows(r.Context(), scope.db, func(row *sql.Rows, v *DeploymentRecord) error {
		var started sql.NullTime
		v.EnvID = scope.env
		err := row.Scan(&v.ID, &v.Kind, &v.Name, &v.ServiceName, &v.Application, &v.SourceID, &v.SourceName, &v.SourceVersion, &v.SourceRevision,
			&v.MemberCount, &v.Operation, &v.ConfigVersionID, &v.ExecutionRunID, &v.Status, &v.CreatedBy, &v.CreatedAt, &started, &v.seq, &v.FoundationState, &v.NodeCount, &v.CanRetry, &v.CanRollback)
		if started.Valid {
			v.StartedAt = wireTime(started.Time)
		}
		return err
	}, recordsSQL, scope.env, f.Kind, f.Status, f.Search, f.Application, f.Service, at, before.Seq, before.ID, pg.Limit+1)
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	page := DeploymentPage{Items: items}
	if len(items) > pg.Limit {
		last := items[pg.Limit-1]
		page.Items = items[:pg.Limit]
		page.NextCursor = httpx.EncodeCursor(recordCursor{Scope: f, At: last.CreatedAt, Seq: last.seq, ID: last.ID})
	}
	httpx.WriteJSON(w, http.StatusOK, page)
}

// 每侧只取一页候选。相同时间先按堆栈序号，再按发布编号排，游标使用同一顺序。
// 在最终页核对可重试状态和节点数量，不读参数、日志、制品和配置正文。
const retryableStates = `('failed','cancelled','manual_intervention','succeeded_with_warnings')`

var recordsSQL = `WITH page AS MATERIALIZED (
 (SELECT d.id,CASE WHEN d.run_group_id='' THEN 'template' ELSE 'run-group' END AS kind,
 d.name,d.service_name,'' AS application,d.template_id||d.run_group_id AS source_id,
 CASE WHEN d.run_group_id='' THEN d.template_name ELSE coalesce(g.name,'') END AS source_name,
 d.template_version||d.run_group_version AS source_version,d.template_revision,
 jsonb_array_length(d.members),'' AS operation,'' AS config_version_id,coalesce(r.id,'') AS run_id,
 coalesce(r.status,'unavailable') AS status,` + store.PersonName("d.created_by") + ` AS created_by,d.created_at,r.started_at,d.seq,` + foundationState + ` AS foundation_state` + stackSource + `
 WHERE d.environment_id=$1 AND $2<>'release' AND $5='' AND ($2='' OR ($2='run-group')=(d.run_group_id<>''))
 AND ($3='' OR coalesce(r.status,'unavailable')=$3)
 AND ($4='' OR strpos(lower(concat_ws(' ',d.name,d.service_name,d.template_name,g.name)),lower($4))>0)
 AND ($6='' OR d.service_name=$6)
 AND ($7::timestamptz IS NULL OR (d.created_at,d.seq,d.id)<($7,$8::bigint,$9::text))
 ORDER BY d.created_at DESC,d.seq DESC,d.id DESC LIMIT $10)
 UNION ALL
 (SELECT p.id,'release',p.name,'',p.application,p.artifact_id,p.artifact_name,p.artifact_version,'',
 0,p.operation,p.config_version_id,'',p.status,` + store.PersonName("p.requested_by") + `,p.created_at,p.started_at,0::bigint,''
 FROM release_activity p WHERE p.environment_id=$1 AND $2 IN ('','release') AND $6=''
 AND ($3='' OR p.status=$3) AND ($5='' OR p.application=$5)
 AND ($4='' OR strpos(lower(concat_ws(' ',p.name,p.application,p.artifact_name)),lower($4))>0)
 AND ($7::timestamptz IS NULL OR (p.created_at,0::bigint,p.id)<($7,$8,$9))
 ORDER BY p.created_at DESC,p.id DESC LIMIT $10)
 ORDER BY created_at DESC,seq DESC,id DESC LIMIT $10
)
SELECT page.*,
 coalesce(choice.total,0),
 CASE WHEN kind='release' THEN coalesce(choice.retry,false)
 WHEN foundation_state<>'history' AND status IN ` + retryableStates + `
 THEN EXISTS(SELECT FROM exec_steps x WHERE x.run_id=page.run_id AND x.status IN ` + retryableStates + `)
 AND NOT EXISTS(SELECT FROM exec_targets x WHERE x.run_id=page.run_id AND x.status IN ('unconfirmed','manual_intervention'))
 ELSE false END,coalesce(choice.rollback,false)
 FROM page LEFT JOIN (
   SELECT t.release_id,count(*) AS total,
     count(*) FILTER (WHERE t.operation='retry' AND t.blocked_reason='')>0 AS retry,
     count(*) FILTER (WHERE t.operation='rollback' AND t.blocked_reason='')>0 AS rollback
   FROM page p JOIN release_task_options t ON t.release_id=p.id
   WHERE p.kind='release' AND t.environment_id=$1
   GROUP BY t.release_id
 ) choice ON page.kind='release' AND page.id=choice.release_id
 ORDER BY created_at DESC,seq DESC,id DESC`
