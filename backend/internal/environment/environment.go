package environment

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	auditpkg "hiops/internal/audit"
	"hiops/internal/environment/dbconn"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

const (
	archivedAppDisabledReason = "应用已归档，不可选择"
	candidateKindApplications = "applications"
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

func init() {
	openapi.RegisterFragment(openapi.Fragment{
		Name: "environment_candidates",
		Operations: map[string]openapi.OperationOverride{
			"DELETE /system/environments/{environment}":             {QueryParameters: []map[string]any{openapi.StringParameter("query", "revision", "原环境修订号", false)}},
			"GET /system/environments/{environment}/members/lookup": {QueryParameters: []map[string]any{openapi.StringParameter("query", "username", "待授权账号的登录名", true)}},
			"POST /system/environments":                             {SuccessStatus: "201"},
			"PUT /environments/{environment}/integrations/{kind}": {
				QueryParameters: []map[string]any{openapi.StringParameter("header", "If-None-Match", "首次登记使用 *，已有登记时不覆盖", false)},
				ErrorStatuses:   map[string]string{"412": "本环境已登记该连接，请重新读取。"},
			},
			"GET /environments/{environment}/applications": {
				Summary:         "查询本环境应用候选列表",
				QueryParameters: openapi.CandidateParameters("按标识、名称或说明关键字筛选（不区分大小写）", httpx.DefaultPageSize),
			},
		},
	})
}

func (s *Service) RegisterEnvironment(m *http.ServeMux) {
	s.registerDatabaseConnections(m)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: "/environments/{environment}/settings", Permission: perm.PermEnvSettingsRead, Scope: httpx.ScopeEnvironment, Summary: "查询当前环境登记的应用", Response: EnvironmentSettings{}}, s.settingsRead)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "PUT", Pattern: "/environments/{environment}/applications/{slug}", Permission: perm.PermEnvSettingsWrite, Scope: httpx.ScopeEnvironment, Summary: "新增或修改当前环境的应用", Request: ApplicationSaveRequest{}, Response: Application{}}, s.saveApplicationHTTP)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:     http.MethodGet,
		Pattern:    "/environments/{environment}/applications",
		Permission: perm.PermEnvSettingsRead,
		Scope:      httpx.ScopeEnvironment,
		Tag:        "environment",
		Summary:    "查询本环境应用候选列表",
		Response:   CandidateListResponse{},
	}, s.listApplicationCandidates)
}

func readCandidatePagination(w http.ResponseWriter, r *http.Request, kind, env string, actor httpx.Actor) (httpx.CursorParams, candidateCursor, bool) {
	pg, ok := httpx.ReadCandidateParams(w, r, httpx.DefaultPageSize)
	var cur candidateCursor
	if !ok {
		return pg, cur, false
	}
	if utf8.RuneCountInString(pg.Query) > 512 {
		httpx.FailCode(w, 400, httpx.ErrCodeBadRequest, "搜索词不能超过 512 个字符", map[string]any{"field": "q"})
		return pg, cur, false
	}
	if raw := pg.Cursor; raw != "" && (httpx.DecodeCursor(raw, &cur) != nil || cur.Kind != kind ||
		strings.TrimSpace(cur.Slug) == "" || !utf8.ValidString(cur.Slug) || strings.ContainsRune(cur.Slug, 0) ||
		cur.Scope != candidateCursorScope(kind, env, actor, pg.Query, cur.Slug, cur.Archived) || httpx.EncodeCursor(cur) != raw) {
		httpx.FailCode(w, 400, httpx.ErrCodeBadRequest, "翻页游标无效", map[string]any{"field": "cursor"})
		return pg, candidateCursor{}, false
	}
	return pg, cur, true
}

func (s *Service) listApplicationCandidates(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := s.IAM.Project(w, r, perm.LevelRead)
	if !ok {
		return
	}
	env := r.PathValue("environment")
	pg, cur, ok := readCandidatePagination(w, r, candidateKindApplications, env, actor)
	if !ok {
		return
	}
	rows, err := s.DB.QueryContext(r.Context(), `SELECT slug,name,description,archived FROM env_apps
 WHERE environment_id=$1 AND ($2='' OR strpos(lower(slug),lower($2))>0 OR strpos(lower(name),lower($2))>0 OR strpos(lower(description),lower($2))>0)
 AND ($3='' OR (archived,slug COLLATE "C")>($4,$3 COLLATE "C"))
 ORDER BY archived,slug COLLATE "C" LIMIT $5`, env, pg.Query, cur.Slug, cur.Archived, pg.Limit+1)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	page := CandidateListResponse{Items: make([]CandidateItem, 0, pg.Limit)}
	for rows.Next() {
		if len(page.Items) == pg.Limit {
			last := page.Items[pg.Limit-1]
			page.NextCursor = httpx.EncodeCursor(candidateCursor{
				Kind: candidateKindApplications, Archived: last.Disabled, Slug: last.ID,
				Scope: candidateCursorScope(candidateKindApplications, env, actor, pg.Query, last.ID, last.Disabled),
			})
			break
		}
		var item CandidateItem
		if err := rows.Scan(&item.ID, &item.Name, &item.Description, &item.Disabled); err != nil {
			httpx.InternalError(w, err)
			return
		}
		item.Name = cmp.Or(strings.TrimSpace(item.Name), item.ID)
		item.Description = strings.TrimSpace(item.Description)
		if item.Disabled {
			item.DisabledReason = archivedAppDisabledReason
		}
		page.Items = append(page.Items, item)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, page)
}

func (s *Service) settingsRead(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Project(w, r, perm.LevelRead); !ok {
		return
	}
	rows, err := s.DB.QueryContext(r.Context(), "SELECT slug,name,description,archived,revision FROM env_apps WHERE environment_id=$1 ORDER BY slug", r.PathValue("environment"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	out := EnvironmentSettings{Applications: []Application{}}
	for rows.Next() {
		var app Application
		if err = rows.Scan(&app.Slug, &app.Name, &app.Description, &app.Archived, &app.Revision); err != nil {
			httpx.InternalError(w, err)
			return
		}
		out.Applications = append(out.Applications, app)
	}
	if err = rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, out)
}

// Application 是环境里登记的一个应用。
type Application struct {
	Slug        string `json:"slug" label:"应用标识"`
	Name        string `json:"name" label:"显示名称"`
	Description string `json:"description" label:"说明"`
	Archived    bool   `json:"archived" label:"是否归档"`
	Revision    int    `json:"revision" label:"当前修订号"`
}

// EnvironmentSettings 是环境设置页要的全部应用，含已归档的。
type EnvironmentSettings struct {
	Applications []Application `json:"applications"`
}

// ApplicationSaveRequest 保存一个应用；revision 为 0 表示新增。
type ApplicationSaveRequest struct {
	Name        string `json:"name" label:"显示名称" required:"true" maxLength:"150"`
	Description string `json:"description" label:"说明" maxLength:"1500"`
	Revision    int    `json:"revision" label:"当前修订号" minimum:"0"`
	Archived    bool   `json:"archived" label:"是否归档"`
}

// saveApplication 新增或修改应用。还有发布没跑完的应用不能归档。
func saveApplication(ctx context.Context, tx *sql.Tx, env, slug string, in ApplicationSaveRequest) (Application, error) {
	app := Application{Slug: slug, Name: in.Name, Description: in.Description, Archived: in.Archived}
	if in.Archived {
		var active bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM release_records WHERE environment_id=$1 AND application=$2 AND status IN ('queued','running'))", env, slug).Scan(&active); err != nil {
			return app, err
		}
		if active {
			return app, httpx.ReleaseConflict("应用仍有在途发布")
		}
	}
	query := "UPDATE env_apps SET name=$3,description=$4,archived=$5,revision=revision+1 WHERE environment_id=$1 AND slug=$2 AND revision=$6 RETURNING revision"
	if in.Revision == 0 {
		query = "INSERT INTO env_apps(environment_id,slug,name,description,archived,revision) VALUES($1,$2,$3,$4,$5,$6+1) ON CONFLICT DO NOTHING RETURNING revision"
	}
	err := tx.QueryRowContext(ctx, query, env, slug, in.Name, in.Description, in.Archived, in.Revision).Scan(&app.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		if in.Revision == 0 {
			return app, httpx.ReleaseConflict("应用标识已存在")
		}
		return app, httpx.ReleaseConflict("应用不存在或已被别人改过，请刷新后重试")
	}
	return app, err
}

func (s *Service) saveApplicationHTTP(w http.ResponseWriter, r *http.Request) {
	var in ApplicationSaveRequest
	if !httpx.Decode(w, r, &in) {
		return
	}
	a, ok := s.IAM.Project(w, r, perm.LevelManage)
	if !ok {
		return
	}
	ctx, p, slug := r.Context(), r.PathValue("environment"), r.PathValue("slug")
	in.Name = strings.TrimSpace(in.Name)
	var fe httpx.FieldErrors
	if !httpx.ValidSlug(slug) {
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
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if err = store.LockReleaseProject(ctx, tx, p); err == nil {
		err = httpx.AuthorizeChange(ctx, tx, p, a.ID, perm.LevelManage)
	}
	if err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	app, err := saveApplication(ctx, tx, p, slug, in)
	if err == nil {
		err = auditpkg.Record(ctx, tx, p, a.ID, "settings.app", slug)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.StoreError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, app)
}

const databasePath = "/environments/{environment}/database-connections"

func init() {
	params := openapi.CandidateParameters("按连接名称搜索，忽略大小写", httpx.DefaultPageSize)
	openapi.RegisterFragment(openapi.Fragment{Name: "environment_database_connections", Operations: map[string]openapi.OperationOverride{
		"GET " + databasePath:                 {QueryParameters: params},
		"GET " + databasePath + "/candidates": {QueryParameters: params, Description: "候选 id 和 name 均为登记名称，数据库脚本用 config.connectionRef 引用。"},
		"POST " + databasePath:                {SuccessStatus: "201"},
	}})
}

func (s *Service) registerDatabaseConnections(m *http.ServeMux) {
	api := dbconn.API{DB: s.DB, IAM: s.IAM, Key: s.CredentialKey}
	reg := func(method, path, permission, id, summary string, in, out any, h http.HandlerFunc) {
		httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: method, Pattern: databasePath + path, Permission: permission, Scope: httpx.ScopeEnvironment, Tag: "environment", OperationID: id, Summary: summary, Request: in, Response: out}, h)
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
		actor, ok := s.IAM.Project(w, r, perm.LevelRead)
		if !ok {
			return
		}
		env := r.PathValue("environment")
		kind := "databases"
		if candidates {
			kind = "database-options"
		}
		pg, cur, ok := readCandidatePagination(w, r, kind, env, actor)
		if !ok {
			return
		}
		q, limit := pg.Query, pg.Limit
		rows, err := s.DB.QueryContext(r.Context(), `SELECT name,id,dbname,revision,last_test FROM env_database_connections
 WHERE environment_id=$1 AND strpos(lower(name),lower($2))>0 AND ($3='' OR lower(name) COLLATE "C">lower($3) COLLATE "C")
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
