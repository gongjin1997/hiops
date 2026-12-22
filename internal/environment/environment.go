package environment

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/configcenter"
	"hiops/internal/environment/dbconn"
	"hiops/internal/httpx"
	"hiops/internal/openapi"

	auditpkg "hiops/internal/audit"
	"hiops/internal/iam/perm"
	"hiops/internal/release"
	"hiops/internal/store"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	archivedAppDisabledReason  = "应用已归档，不可选择"
	protectedTargetDescription = "受保护目标"
	candidateKindApplications  = "applications"
	candidateKindTargets       = "deployment-targets"
)

// CandidateItem represents one selectable option in unified G03 dropdown candidate lists.
type CandidateItem struct {
	ID             string `json:"id" label:"候选标识" required:"true"`
	Name           string `json:"name" label:"展示名称" required:"true"`
	Description    string `json:"description" label:"说明"`
	Disabled       bool   `json:"disabled" label:"是否禁用" required:"true"`
	DisabledReason string `json:"disabledReason" label:"禁用原因"`
}

// CandidateListResponse is the unified G03 cursor-paginated candidate list envelope.
type CandidateListResponse struct {
	Items      []CandidateItem `json:"items" label:"候选项列表" required:"true"`
	NextCursor string          `json:"nextCursor" label:"下一页游标"`
}

type candidateCursor struct {
	Kind     string `json:"k"`
	Archived bool   `json:"a,omitempty"`
	Slug     string `json:"s"`
	Scope    string `json:"sc"`
}

func candidateCursorScope(kind, env string, actor httpx.Actor, q, slug string, archived bool) string {
	arch := "0"
	if archived {
		arch = "1"
	}
	return store.TokenDigest(strings.Join([]string{
		kind, env, actor.SubjectType, actor.ID, q, arch, slug,
	}, "\x00"))
}

func candidateQueryParams() []map[string]any {
	return []map[string]any{
		{
			"name":        "q",
			"in":          "query",
			"required":    false,
			"description": "按标识、名称或说明关键字筛选（不区分大小写）",
			"schema":      map[string]any{"type": "string"},
		},
		{
			"name":        "limit",
			"in":          "query",
			"required":    false,
			"description": "单页条数（默认 20，最大 200）",
			"schema":      map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "default": httpx.DefaultPageSize},
		},
		{
			"name":        "cursor",
			"in":          "query",
			"required":    false,
			"description": "上一页返回的稳定翻页游标",
			"schema":      map[string]any{"type": "string"},
		},
	}
}

func init() {
	openapi.RegisterFragment(openapi.Fragment{
		Name: "environment_candidates",
		Operations: map[string]openapi.OperationOverride{
			"DELETE /system/environments/{env}":             {QueryParameters: []map[string]any{openapi.StringParameter("query", "revision", "原环境修订号", false)}},
			"GET /system/environments/{env}/members/lookup": {QueryParameters: []map[string]any{openapi.StringParameter("query", "username", "待授权账号的登录名", true)}},
			"POST /system/environments":                     {SuccessStatus: "201"},
			"GET /environments/{project}/applications": {
				Summary:         "查询本环境应用候选列表",
				QueryParameters: candidateQueryParams(),
			},
			"GET /environments/{project}/deployment-targets": {
				Summary:         "查询本环境部署目标候选列表",
				QueryParameters: candidateQueryParams(),
			},
		},
	})
}

const environmentSchema = `
CREATE TABLE IF NOT EXISTS project_environments(project_id text NOT NULL REFERENCES projects(id),slug text NOT NULL,name text NOT NULL,
 protected boolean NOT NULL,revision int NOT NULL DEFAULT 1,PRIMARY KEY(project_id,slug));
CREATE OR REPLACE FUNCTION initialize_project_environments() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN INSERT INTO project_environments(project_id,slug,name,protected) VALUES(NEW.id,'production','生产环境',true),(NEW.id,'staging','预发布',false),(NEW.id,'development','开发环境',false) ON CONFLICT DO NOTHING;RETURN NEW;END $$;
DROP TRIGGER IF EXISTS initialize_relay_environments ON projects;
CREATE TRIGGER initialize_relay_environments AFTER INSERT ON projects FOR EACH ROW EXECUTE FUNCTION initialize_project_environments();
INSERT INTO project_environments(project_id,slug,name,protected) SELECT p.id,v.slug,v.name,v.protected FROM projects p CROSS JOIN (VALUES('production','生产环境',true),('staging','预发布',false),('development','开发环境',false))v(slug,name,protected) ON CONFLICT DO NOTHING;
INSERT INTO project_environments(project_id,slug,name,protected) SELECT DISTINCT project_id,environment,environment,lower(environment)='production' FROM (SELECT project_id,environment FROM nodes UNION SELECT project_id,environment FROM config_versions) v ON CONFLICT DO NOTHING;
CREATE TABLE IF NOT EXISTS project_apps(project_id text NOT NULL REFERENCES projects(id),slug text NOT NULL,name text NOT NULL,description text NOT NULL DEFAULT '',
 archived boolean NOT NULL DEFAULT false,revision int NOT NULL DEFAULT 1,PRIMARY KEY(project_id,slug));
INSERT INTO project_apps(project_id,slug,name) SELECT DISTINCT project_id,application,application FROM relay_releases ON CONFLICT DO NOTHING;
CREATE TABLE IF NOT EXISTS parameter_sets(project_id text NOT NULL,environment text NOT NULL,tag text NOT NULL,revision int NOT NULL,body jsonb NOT NULL,
 PRIMARY KEY(project_id,environment,tag),FOREIGN KEY(project_id,environment) REFERENCES project_environments(project_id,slug));
CREATE TABLE IF NOT EXISTS parameter_history(project_id text NOT NULL,environment text NOT NULL,tag text NOT NULL,revision int NOT NULL,body jsonb NOT NULL,
 actor text NOT NULL,at timestamptz NOT NULL DEFAULT now(), PRIMARY KEY(project_id,environment,tag,revision),FOREIGN KEY(project_id,environment,tag) REFERENCES parameter_sets(project_id,environment,tag));
CREATE TABLE IF NOT EXISTS config_origins(version_id text PRIMARY KEY REFERENCES config_versions(id),project_id text NOT NULL,source_kind text NOT NULL,source_ref text NOT NULL);
`

func requireEnvironment(ctx context.Context, tx *sql.Tx, p, env string) (bool, error) {
	var protected bool
	e := tx.QueryRowContext(ctx, "SELECT protected FROM env_targets WHERE project_id=$1 AND slug=$2", p, env).Scan(&protected)
	if errors.Is(e, sql.ErrNoRows) {
		return false, httpx.ChangeBad("请先在本环境登记目标环境")
	}
	return protected, e
}
func (s *Service) RegisterEnvironment(m *http.ServeMux) {
	s.registerDatabaseConnections(m)
	p := "/environments/{project}/settings"
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: p, Permission: perm.PermEnvSettingsRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "查询当前环境部署目标、应用与参数组设置"}, s.settingsRead)
	s.registerDeclared(m, httpx.RouteSpec{Method: "POST", Pattern: p + "/commands", Permission: perm.PermEnvSettingsWrite, AnyOf: []string{perm.PermConfigItemWrite}, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "执行当前环境目标、应用与参数配置命令", Request: EnvSettingsCommandRequest{}}, s.settingsCommand)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: p + "/parameters/{environment}/{tag}", Response: []configcenter.ParameterHistoryEntry{}, Permission: perm.PermConfigItemRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "查询指定环境参数组的修订历史"}, s.settingsHistory)
	s.registerDeclared(m, httpx.RouteSpec{
		Method:     http.MethodGet,
		Pattern:    "/environments/{project}/applications",
		Permission: perm.PermEnvSettingsRead,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Tag:        "environment",
		Summary:    "查询本环境应用候选列表",
		Response:   CandidateListResponse{},
	}, s.listApplicationCandidates)
	s.registerDeclared(m, httpx.RouteSpec{
		Method:     http.MethodGet,
		Pattern:    "/environments/{project}/deployment-targets",
		Permission: perm.PermEnvSettingsRead,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Tag:        "environment",
		Summary:    "查询本环境部署目标候选列表",
		Response:   CandidateListResponse{},
	}, s.listDeploymentTargetCandidates)
}

func escapeLikePattern(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(s) + "%"
}

func readCandidatePagination(w http.ResponseWriter, r *http.Request, kind, env string, actor httpx.Actor) (q string, limit int, cur candidateCursor, hasCur bool, ok bool) {
	bad := func(field, msg string) {
		httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, msg, map[string]any{"field": field})
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		bad("q", "候选查询参数无效")
		return "", 0, candidateCursor{}, false, false
	}
	for _, key := range []string{"q", "limit", "pageSize", "cursor", "before"} {
		if len(values[key]) > 1 {
			bad(key, "候选查询参数不能重复")
			return "", 0, candidateCursor{}, false, false
		}
		v := values.Get(key)
		if !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
			bad(key, "候选查询参数无效")
			return "", 0, candidateCursor{}, false, false
		}
	}
	pg, valid := httpx.ReadCursorParams(w, r, httpx.DefaultPageSize, httpx.MaxPageSize)
	if !valid {
		return "", 0, candidateCursor{}, false, false
	}
	if utf8.RuneCountInString(pg.Query) > 512 {
		bad("q", "搜索词不能超过 512 个字符")
		return "", 0, candidateCursor{}, false, false
	}
	rawCursor := strings.TrimSpace(values.Get("cursor"))
	rawBefore := strings.TrimSpace(values.Get("before"))
	if rawCursor != "" && rawBefore != "" {
		bad("cursor", "翻页游标无效")
		return "", 0, candidateCursor{}, false, false
	}
	if rawCursor == "" {
		rawCursor = rawBefore
	}
	if rawCursor != "" {
		if len(rawCursor) > 32768 ||
			httpx.DecodeCursor(rawCursor, &cur) != nil ||
			cur.Kind != kind ||
			strings.TrimSpace(cur.Slug) == "" ||
			!utf8.ValidString(cur.Slug) ||
			strings.ContainsRune(cur.Slug, 0) ||
			cur.Scope != candidateCursorScope(kind, env, actor, pg.Query, cur.Slug, cur.Archived) ||
			httpx.EncodeCursor(cur) != rawCursor {
			bad("cursor", "翻页游标无效")
			return "", 0, candidateCursor{}, false, false
		}
		hasCur = true
	}
	return pg.Query, pg.Limit, cur, hasCur, true
}

func candidateDisplayName(name, slug string) string {
	if trimmed := strings.TrimSpace(name); trimmed != "" {
		return trimmed
	}
	return slug
}

func (s *Service) listApplicationCandidates(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := s.IAM.Project(w, r, "viewer")
	if !ok {
		return
	}
	ctx, p := r.Context(), r.PathValue("project")
	q, limit, cur, hasCur, ok := readCandidatePagination(w, r, candidateKindApplications, p, actor)
	if !ok {
		return
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()

	where := "WHERE project_id=$1"
	args := []any{p}
	if q != "" {
		args = append(args, escapeLikePattern(q))
		n := len(args)
		where += fmt.Sprintf(` AND (slug ILIKE $%d ESCAPE '\' OR name ILIKE $%d ESCAPE '\' OR description ILIKE $%d ESCAPE '\')`, n, n, n)
	}
	if hasCur {
		args = append(args, cur.Archived, cur.Slug)
		where += fmt.Sprintf(` AND (archived, slug COLLATE "C") > ($%d, $%d COLLATE "C")`, len(args)-1, len(args))
	}
	args = append(args, limit+1)
	rows, err := tx.QueryContext(ctx,
		`SELECT slug, name, description, archived FROM env_apps `+where+fmt.Sprintf(` ORDER BY archived ASC, slug COLLATE "C" ASC LIMIT $%d`, len(args)),
		args...,
	)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()

	type appRow struct {
		item     CandidateItem
		archived bool
	}
	fetched := make([]appRow, 0, limit+1)
	for rows.Next() {
		var slug, name, desc string
		var archived bool
		if err := rows.Scan(&slug, &name, &desc, &archived); err != nil {
			httpx.InternalError(w, err)
			return
		}
		item := CandidateItem{
			ID:          slug,
			Name:        candidateDisplayName(name, slug),
			Description: strings.TrimSpace(desc),
			Disabled:    archived,
		}
		if archived {
			item.DisabledReason = archivedAppDisabledReason
		}
		fetched = append(fetched, appRow{item: item, archived: archived})
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	nextCursor := ""
	if len(fetched) > limit {
		fetched = fetched[:limit]
		last := fetched[limit-1]
		nextCursor = httpx.EncodeCursor(candidateCursor{
			Kind:     candidateKindApplications,
			Archived: last.archived,
			Slug:     last.item.ID,
			Scope:    candidateCursorScope(candidateKindApplications, p, actor, q, last.item.ID, last.archived),
		})
	}
	items := make([]CandidateItem, len(fetched))
	for i, row := range fetched {
		items[i] = row.item
	}
	httpx.WriteJSON(w, http.StatusOK, CandidateListResponse{
		Items:      items,
		NextCursor: nextCursor,
	})
}

func (s *Service) listDeploymentTargetCandidates(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := s.IAM.Project(w, r, "viewer")
	if !ok {
		return
	}
	ctx, p := r.Context(), r.PathValue("project")
	q, limit, cur, hasCur, ok := readCandidatePagination(w, r, candidateKindTargets, p, actor)
	if !ok {
		return
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()

	where := "WHERE project_id=$1"
	args := []any{p}
	if q != "" {
		args = append(args, escapeLikePattern(q), protectedTargetDescription)
		patIdx := len(args) - 1
		descIdx := len(args)
		where += fmt.Sprintf(` AND (slug ILIKE $%d ESCAPE '\' OR name ILIKE $%d ESCAPE '\' OR (protected AND $%d::text ILIKE $%d ESCAPE '\'))`, patIdx, patIdx, descIdx, patIdx)
	}
	if hasCur {
		args = append(args, cur.Slug)
		where += fmt.Sprintf(` AND slug COLLATE "C" > $%d COLLATE "C"`, len(args))
	}
	args = append(args, limit+1)
	rows, err := tx.QueryContext(ctx,
		`SELECT slug, name, protected FROM env_targets `+where+fmt.Sprintf(` ORDER BY slug COLLATE "C" ASC LIMIT $%d`, len(args)),
		args...,
	)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()

	items := make([]CandidateItem, 0, limit+1)
	for rows.Next() {
		var slug, name string
		var protected bool
		if err := rows.Scan(&slug, &name, &protected); err != nil {
			httpx.InternalError(w, err)
			return
		}
		desc := ""
		if protected {
			desc = protectedTargetDescription
		}
		items = append(items, CandidateItem{
			ID:          slug,
			Name:        candidateDisplayName(name, slug),
			Description: desc,
			Disabled:    false,
		})
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	nextCursor := ""
	if len(items) > limit {
		items = items[:limit]
		lastSlug := items[limit-1].ID
		nextCursor = httpx.EncodeCursor(candidateCursor{
			Kind:  candidateKindTargets,
			Slug:  lastSlug,
			Scope: candidateCursorScope(candidateKindTargets, p, actor, q, lastSlug, false),
		})
	}
	httpx.WriteJSON(w, http.StatusOK, CandidateListResponse{
		Items:      items,
		NextCursor: nextCursor,
	})
}
func (s *Service) settingsRead(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Project(w, r, "viewer"); !ok {
		return
	}
	ctx, p := r.Context(), r.PathValue("project")
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	out := map[string]any{}
	for _, item := range []struct{ k, q string }{
		{"environments", "SELECT slug,name,protected,revision FROM env_targets WHERE project_id=$1 ORDER BY slug"},
		{"applications", "SELECT slug,name,description,archived,restricted,revision FROM env_apps WHERE project_id=$1 ORDER BY slug"},
	} {
		out[item.k], e = store.ProjectRows(ctx, tx, item.q, p)
		if e != nil {
			httpx.InternalError(w, e)
			return
		}
	}
	var params []configcenter.ParameterSetEntry
	e = s.withEnvTables(ctx, tx, p, false, func() error {
		var err error
		params, err = configcenter.ListParameterLabelsTx(ctx, tx, p)
		return err
	})
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	out["parameters"] = params
	if e = tx.Commit(); e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, out)
}
func (s *Service) settingsHistory(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Project(w, r, "viewer"); !ok {
		return
	}
	ctx, p := r.Context(), r.PathValue("project")
	envSlug, tag := r.PathValue("environment"), r.PathValue("tag")
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	var rows []configcenter.ParameterHistoryEntry
	e = s.withEnvTables(ctx, tx, p, false, func() error {
		var err error
		rows, err = configcenter.ListParameterHistoryTx(ctx, tx, p, envSlug, tag)
		return err
	})
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	if len(rows) == 0 {
		httpx.Fail(w, 404, "参数组不存在")
		return
	}
	// Resolve actor display names from control users table after search_path is restored.
	for i := range rows {
		if rows[i].ActorID != "" {
			var name string
			if err := tx.QueryRowContext(ctx, `SELECT name FROM iam_users WHERE id=$1`, rows[i].ActorID).Scan(&name); err == nil && name != "" {
				rows[i].ActorName = name
			}
		}
	}
	httpx.WriteJSON(w, 200, rows)
}

// EnvSettingsCommandRequest is the request payload for POST /api/v1/environments/{project}/settings/commands.
type EnvSettingsCommandRequest struct {
	Action         string         `json:"action" label:"配置操作类型" required:"true" enum:"environment,app,parameters,materialize,promote"`
	Slug           string         `json:"slug" label:"目标或应用标识" maxLength:"64"`
	Name           string         `json:"name" label:"显示名称" maxLength:"150"`
	Description    string         `json:"description" label:"说明" maxLength:"1500"`
	Environment    string         `json:"environment" label:"目标环境标识"`
	Tag            string         `json:"tag" label:"参数组标签"`
	SourceVersion  string         `json:"sourceVersion" label:"来源配置版本编号"`
	Revision       int            `json:"revision" label:"当前修订号" minimum:"0"`
	SourceRevision int            `json:"sourceRevision" label:"来源参数修订号" minimum:"0"`
	Protected      bool           `json:"protected" label:"是否受保护"`
	Archived       bool           `json:"archived" label:"是否归档"`
	Body           map[string]any `json:"body" label:"参数内容"`
}

func validParameters(v map[string]any) error {
	if v == nil || len(v) > 1000 {
		return httpx.ChangeBad("需要至多 1000 个有名称的参数")
	}
	for k, x := range v {
		if !release.ApplicationSlug.MatchString(k) {
			return httpx.ChangeBad("参数标识无效")
		}
		switch t := x.(type) {
		case string:
			if len(t) > 16384 {
				return httpx.ChangeBad("参数文本过长")
			}
		case bool, float64:
		default:
			return httpx.ChangeBad("参数值须为文本、数字或布尔值")
		}
	}
	return nil
}
func (s *Service) settingsCommand(w http.ResponseWriter, r *http.Request) {
	var in EnvSettingsCommandRequest
	if !httpx.Decode(w, r, &in) {
		return
	}
	role := "admin"
	switch in.Action {
	case "app", "environment":
	case "parameters", "materialize", "promote":
		role = "operator"
	default:
		httpx.FailField(w, "action", "未知配置操作")
		return
	}
	a, ok := s.IAM.Project(w, r, role)
	if !ok {
		return
	}
	key, e := release.ChangeKey(r)
	if e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	ctx, p := r.Context(), r.PathValue("project")
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	if e = store.LockReleaseProject(ctx, tx, p); e == nil {
		e = release.AuthorizeChange(ctx, tx, p, a.ID, role)
	}
	if e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	raw, _ := json.Marshal(in)
	fp := release.ReleaseHash(raw)
	key = "settings:" + key
	var old, id string
	e = tx.QueryRowContext(ctx, "SELECT fingerprint,result FROM cmdb_command_keys WHERE project_id=$1 AND actor=$2 AND intent_key=$3", p, a.ID, key).Scan(&old, &id)
	if e == nil {
		if old != fp {
			httpx.Fail(w, 409, "同一请求键对应不同操作")
			return
		}
		httpx.WriteJSON(w, 200, map[string]string{"id": id})
		return
	}
	if !errors.Is(e, sql.ErrNoRows) {
		httpx.InternalError(w, e)
		return
	}
	e = nil
	in.Name = strings.TrimSpace(in.Name)
	switch in.Action {
	case "environment", "app":
		var fe httpx.FieldErrors
		if !release.ApplicationSlug.MatchString(in.Slug) {
			fe.Add("slug", "标识无效")
		}
		if !httpx.ValidLabel(in.Name) {
			fe.Add("name", "名称不能为空或超过 150 个字符")
		}
		if len(in.Description) > 1500 {
			fe.Add("description", "说明不能超过 1500 个字符")
		}
		if fe.Any() {
			httpx.FailFields(w, fe.List())
			return
		}
		id = in.Slug
		if in.Action == "environment" {
			if strings.EqualFold(id, "production") && !in.Protected {
				httpx.Fail(w, 409, "生产环境须保留审批")
				return
			}
			if in.Revision == 0 {
				_, e = tx.ExecContext(ctx, "INSERT INTO env_targets(project_id,slug,name,protected) VALUES($1,$2,$3,$4)", p, id, in.Name, in.Protected)
			} else {
				var r int
				e = tx.QueryRowContext(ctx, "UPDATE env_targets SET name=$3,protected=$4,revision=revision+1 WHERE project_id=$1 AND slug=$2 AND revision=$5 AND (NOT protected OR $4) RETURNING revision", p, id, in.Name, in.Protected, in.Revision).Scan(&r)
			}
		} else {
			if in.Archived {
				var active bool
				e = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM release_records WHERE project_id=$1 AND application=$2 AND status IN ('queued','running')) OR EXISTS(SELECT 1 FROM release_change_plans WHERE project_id=$1 AND spec->>'application'=$2 AND state IN('submitted','approved','running','paused','review'))", p, id).Scan(&active)
				if e != nil {
					break
				}
				if active {
					e = httpx.ReleaseConflict("应用仍有在途发布或变更")
					break
				}
			}
			if in.Revision == 0 {
				_, e = tx.ExecContext(ctx, "INSERT INTO env_apps(project_id,slug,name,description,archived) VALUES($1,$2,$3,$4,$5)", p, id, in.Name, in.Description, in.Archived)
			} else {
				var rev int
				e = tx.QueryRowContext(ctx, "UPDATE env_apps SET name=$3,description=$4,archived=$5,revision=revision+1 WHERE project_id=$1 AND slug=$2 AND revision=$6 RETURNING revision", p, id, in.Name, in.Description, in.Archived, in.Revision).Scan(&rev)
			}
		}
	case "parameters":
		if !release.ApplicationSlug.MatchString(in.Tag) {
			e = httpx.ChangeBad("参数组标签无效")
			break
		}
		if _, e = requireEnvironment(ctx, tx, p, in.Environment); e != nil {
			break
		}
		if e = validParameters(in.Body); e != nil {
			break
		}
		raw, _ := json.Marshal(in.Body)
		if len(raw) > release.MaxConfigurationBytes {
			e = httpx.ChangeBad("参数组超过 1 MiB")
			break
		}
		e = s.withEnvTables(ctx, tx, p, true, func() error {
			_, err := configcenter.UpsertParameterLabelTx(ctx, tx, p, in.Environment, in.Tag, a.ID, in.Revision, in.Body)
			return err
		})
		id = in.Environment + "/" + in.Tag
	case "materialize", "promote":
		if !httpx.ValidLabel(in.Name) {
			e = httpx.ChangeBad("需要目标配置名称")
			break
		}
		if _, e = requireEnvironment(ctx, tx, p, in.Environment); e != nil {
			break
		}
		cfg := release.CatalogConfig{ID: store.UID(), Name: in.Name, Environment: in.Environment, VersionID: store.UID(), Version: 1}
		e = s.withEnvTables(ctx, tx, p, true, func() error {
			content, src := "", ""
			if in.Action == "promote" {
				var fileID, enc string
				var rawContent []byte
				if err := tx.QueryRowContext(ctx, `SELECT f.id, r.contents, r.content_encoding
 FROM config_file_revisions r
 JOIN config_files f ON f.id=r.file_id
 WHERE r.version_id=$1 AND (f.project_id=$2 OR f.appid=$2)`, in.SourceVersion, p).Scan(&fileID, &rawContent, &enc); err != nil {
					return err
				}
				var err error
				content, err = configcenter.DecodeConfigRevisionContent(fileID, enc, rawContent, s.Delivery.CredentialKey)
				if err != nil {
					return err
				}
				src = in.SourceVersion
			} else {
				var err error
				content, err = configcenter.ReadParameterRevisionBodyTx(ctx, tx, p, in.Environment, in.Tag, in.SourceRevision)
				if err != nil {
					return err
				}
				src = in.Environment + "/" + in.Tag + "@" + strconv.Itoa(in.SourceRevision)
			}
			cfg.Content = content
			if in.Revision == 0 {
				if _, err := tx.ExecContext(ctx, `INSERT INTO config_files(
 id, appid, project_id, group_name, environment, file_name, file_kind, description, current_version, created_by, updated_by
) VALUES($1,$2,$2,$3,$3,$4,'release','',1,$5,$5)`, cfg.ID, p, cfg.Environment, cfg.Name, a.ID); err != nil {
					return err
				}
			} else {
				if err := tx.QueryRowContext(ctx, `UPDATE config_files
 SET current_version=current_version+1, updated_by=$5, updated_at=now()
 WHERE file_kind='release' AND project_id=$1 AND file_name=$2 AND environment=$3 AND current_version=$4
 RETURNING id, current_version`, p, cfg.Name, cfg.Environment, in.Revision, a.ID).Scan(&cfg.ID, &cfg.Version); err != nil {
					return err
				}
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO config_file_revisions(
 file_id, revision, version_id, contents, content_encoding, source_kind, source_ref, created_by
) VALUES($1,$2,$3,$4,'utf8',$5,$6,$7)`, cfg.ID, cfg.Version, cfg.VersionID, []byte(cfg.Content), in.Action, src, a.ID)
			return err
		})
		id = cfg.VersionID
	}
	if errors.Is(e, sql.ErrNoRows) {
		e = httpx.ReleaseConflict("引用不存在、修订已变化，或保护约束不允许该修改")
	}
	if e == nil {
		_, e = tx.ExecContext(ctx, "INSERT INTO cmdb_command_keys VALUES($1,$2,$3,$4,$5)", p, a.ID, key, fp, id)
	}
	if e == nil {
		e = auditpkg.Record(ctx, tx, p, a.ID, "settings."+in.Action, id)
	}
	if e == nil {
		e = tx.Commit()
	}
	if e != nil {
		httpx.InventoryError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, map[string]string{"id": id})
}

const databasePath = "/environments/{project}/database-connections"

func init() {
	params := candidateQueryParams()
	params[0]["description"] = "按连接名称搜索，忽略大小写"
	openapi.RegisterFragment(openapi.Fragment{Name: "environment_database_connections", Operations: map[string]openapi.OperationOverride{
		"GET " + databasePath:                 {QueryParameters: params},
		"GET " + databasePath + "/candidates": {QueryParameters: params, Description: "候选 id 和 name 均为登记名称，数据库脚本用 config.connectionRef 引用。"},
		"POST " + databasePath:                {SuccessStatus: "201"},
	}})
}

func (s *Service) registerDatabaseConnections(m *http.ServeMux) {
	api := dbconn.API{DB: s.controlDB(), IAM: s.IAM, Key: s.credentialKey}
	reg := func(method, path, permission, id, summary string, in, out any, h http.HandlerFunc) {
		s.registerDeclared(m, httpx.RouteSpec{Method: method, Pattern: databasePath + path, Permission: permission, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "environment", OperationID: id, Summary: summary, Request: in, Response: out}, h)
	}
	const write = perm.PermEnvSettingsWrite
	reg("GET", "", perm.PermEnvSettingsRead, "listDatabaseConnections", "查询本环境数据库连接摘要", nil, dbconn.DatabaseConnectionList{}, s.databaseList(false))
	reg("GET", "/candidates", perm.PermDeployTemplateRead, "listDatabaseConnectionCandidates", "按名称选择本环境数据库连接", nil, CandidateListResponse{}, s.databaseList(true))
	reg("GET", "/{id}", write, "getDatabaseConnection", "读取本环境数据库连接配置，不返回密码", nil, dbconn.DatabaseConnectionDetail{}, api.Detail)
	reg("POST", "", write, "createDatabaseConnection", "登记本环境数据库连接", dbconn.DatabaseConnectionInput{}, dbconn.DatabaseConnectionDetail{}, api.Save)
	reg("PUT", "/{id}", write, "updateDatabaseConnection", "按修订编辑本环境数据库连接", dbconn.DatabaseConnectionInput{}, dbconn.DatabaseConnectionDetail{}, api.Save)
	reg("POST", "/{id}/test", write, "testDatabaseConnection", "仅测试当前已保存的连接", dbconn.DatabaseConnectionTestInput{}, dbconn.DatabaseConnectionTest{}, api.Test)
}

func (s *Service) databaseList(candidates bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		actor, ok := s.IAM.Project(w, r, "viewer")
		if !ok {
			return
		}
		env := r.PathValue("project")
		kind := "databases"
		if candidates {
			kind = "database-options"
		}
		q, limit, cur, _, ok := readCandidatePagination(w, r, kind, env, actor)
		if !ok {
			return
		}
		rows, err := s.controlDB().QueryContext(r.Context(), `SELECT name,id,dbname,revision,last_test FROM env_database_connections
 WHERE env_id=$1 AND strpos(lower(name),lower($2))>0 AND ($3='' OR lower(name) COLLATE "C">lower($3) COLLATE "C")
 ORDER BY lower(name) COLLATE "C" LIMIT $4`, env, q, cur.Slug, limit+1)
		if err != nil {
			dbconn.RespondError(w, err)
			return
		}
		defer rows.Close()
		list := dbconn.DatabaseConnectionList{Items: []dbconn.DatabaseConnectionSummary{}}
		opts := CandidateListResponse{Items: []CandidateItem{}}
		for rows.Next() {
			var x dbconn.DatabaseConnectionSummary
			var last []byte
			if err = rows.Scan(&x.Name, &x.ID, &x.DBName, &x.Revision, &last); err != nil {
				dbconn.RespondError(w, err)
				return
			}
			if len(list.Items) == limit {
				lastName := list.Items[limit-1].Name
				list.NextCursor = httpx.EncodeCursor(candidateCursor{
					Kind:  kind,
					Slug:  lastName,
					Scope: candidateCursorScope(kind, env, actor, q, lastName, false),
				})
				break
			}
			if last != nil && !candidates {
				if err = json.Unmarshal(last, &x.LastTest); err != nil {
					dbconn.RespondError(w, err)
					return
				}
			}
			x.HasPassword = true
			list.Items = append(list.Items, x)
			if candidates {
				opts.Items = append(opts.Items, CandidateItem{ID: x.Name, Name: x.Name})
			}
		}
		if err = rows.Err(); err != nil {
			dbconn.RespondError(w, err)
			return
		}
		if candidates {
			opts.NextCursor = list.NextCursor
			httpx.WriteJSON(w, 200, opts)
			return
		}
		httpx.WriteJSON(w, 200, list)
	}
}
