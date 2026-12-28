package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"hiops/internal/audit"
	"hiops/internal/deploy/api/listpage"
	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/iam/token"
	"hiops/internal/store"
)

// 运行组与堆栈的成员引用按环境及应用核对。
type templateDoc map[string]any

func parseDoc(raw []byte) (templateDoc, error) {
	var doc templateDoc
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil || doc == nil {
		return nil, errHistory
	}
	return doc, nil
}

func (d templateDoc) text(keys ...string) string {
	for _, k := range keys {
		if v, ok := d[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

func (d templateDoc) matches(want string, keys ...string) bool {
	for _, k := range keys {
		if v, ok := d[k]; ok && v != nil && v != "" && v != want {
			return false
		}
	}
	return true
}

type templateScope struct{ env, app string }

type templateReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (s templateScope) owns(d templateDoc) bool {
	return d.matches(s.app, "appId", "appid") && d.matches(s.env, "envId", "environmentId", "projectId")
}

var (
	errHistory  = errors.New("无法唯一确定模板的历史版本")
	errScope    = errors.New("模板不属于当前环境")
	errRevision = errors.New("版本已变更")
	errReadOnly = errors.New("产品模板")
)

func versionFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows), errors.Is(err, errScope):
		httpx.Fail(w, 404, "当前环境中找不到指定的部署模板或版本")
	case errors.Is(err, errRevision):
		httpx.Fail(w, 409, "模板或运行组已更改，请刷新后重试")
	case errors.Is(err, errHistory):
		httpx.Fail(w, 409, "模板历史记录不一致，请核对版本和归属")
	case errors.Is(err, errReadOnly):
		httpx.FailGate(w, 409, "来自产品版本的模板只读，请另存为独立环境模板", []httpx.GateViolation{{Code: "version_template_readonly", Message: "不能修改产品来源模板"}})
	default:
		httpx.InternalError(w, err)
	}
}

type templateKey struct{ id, version, revision string }

// 只解码命中的修订。归属、只读状态和修订号均来自库内字段。
func scanTemplate(row interface{ Scan(...any) error }) (TemplateRecord, error) {
	var t TemplateRecord
	var params, steps []byte
	var updated time.Time
	if err := row.Scan(&t.ID, &t.storedApp, &t.SourceVersionID, &t.Version, &t.Revision, &t.Name,
		&t.Description, &params, &steps, &t.CreatedBy, &t.updatedBy, &updated); err != nil {
		return TemplateRecord{}, err
	}
	if json.Unmarshal(params, &t.Parameters) != nil || json.Unmarshal(steps, &t.Steps) != nil {
		return TemplateRecord{}, errHistory
	}
	t.UpdatedAt = updated.UTC().Format(time.RFC3339Nano)
	t.ReadOnly = t.SourceVersionID != ""
	readStoredSteps(t.Steps)
	return t, nil
}

func (s templateScope) load(ctx context.Context, q templateReader, k templateKey, lock bool) (TemplateRecord, error) {
	query := listpage.TemplateSelect + " AND t.id=$2"
	args := []any{s.app, k.id}
	switch {
	case k.revision != "":
		query += " AND v.revision=$3"
		args = append(args, k.revision)
		if k.version == "" {
			query += " AND v.version=(SELECT version FROM deploy_template_versions WHERE template_id=t.id AND is_current)"
		} else {
			query += " AND v.version=$4"
			args = append(args, k.version)
		}
	case k.version != "":
		query += " AND v.version=$3 AND v.archived_at IS NULL"
		args = append(args, k.version)
	default:
		query += " AND v.is_current"
	}
	if lock {
		query += " FOR UPDATE OF v"
	}
	return scanTemplate(q.QueryRowContext(ctx, query, args...))
}

func (s templateScope) requested(r *http.Request, q templateReader, lock bool) (TemplateRecord, error) {
	query := r.URL.Query()
	k := templateKey{id: r.PathValue("id"), version: r.PathValue("version")}
	if query.Has("version") {
		v := query.Get("version")
		if len(query["version"]) != 1 || v == "" || k.version != "" && k.version != v {
			return TemplateRecord{}, sql.ErrNoRows
		}
		k.version = v
	}
	if query.Has("revision") {
		k.revision = query.Get("revision")
		if len(query["revision"]) != 1 || k.revision == "" {
			return TemplateRecord{}, sql.ErrNoRows
		}
	}
	return s.load(r.Context(), q, k, lock)
}

func (s *Service) readTemplate(w http.ResponseWriter, r *http.Request) (TemplateRecord, bool) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return TemplateRecord{}, false
	}
	env := r.PathValue("environment")
	db, app, err := s.OpenEnvDB(r.Context(), env)
	if err != nil {
		versionFailure(w, err)
		return TemplateRecord{}, false
	}
	scope := templateScope{env, app}
	snap, err := scope.requested(r, db, false)
	if err != nil {
		versionFailure(w, err)
		return TemplateRecord{}, false
	}
	return snap, true
}

type groupReference struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}
type templateVersionRow struct {
	Version         string           `json:"version"`
	Revision        string           `json:"revision"`
	Description     string           `json:"description"`
	StepCount       int              `json:"stepCount"`
	DeployCount     int64            `json:"deployCount"`
	RunGroups       []groupReference `json:"runGroups"`
	UpdatedBy       string           `json:"updatedBy"`
	UpdatedAt       string           `json:"updatedAt"`
	Current         bool             `json:"current"`
	ReadOnly        bool             `json:"readOnly"`
	SourceVersionID string           `json:"sourceVersionId,omitempty"`
}

// 同一堆栈中的重复成员在每个版本下只计一次。
func (s templateScope) versionUsage(ctx context.Context, tx *sql.Tx, id, current string) (map[string]int64, map[string][]groupReference, error) {
	counts := map[string]int64{}
	groups := map[string][]groupReference{}
	rows, err := tx.QueryContext(ctx, `SELECT family,id,payload FROM deploy_run_groups WHERE family='dp_appgroup_t'
 AND (payload->'members' @> jsonb_build_array(jsonb_build_object('templateId',$1::text))
 OR payload->'versions' @> jsonb_build_array(jsonb_build_object('members',jsonb_build_array(jsonb_build_object('templateId',$1::text)))))
 UNION ALL SELECT family,id,payload - 'run' - 'parameters' FROM deploy_stacks WHERE family='dp_stack_v1'
 AND (payload->>'templateId'=$1 OR payload->'members' @> jsonb_build_array(jsonb_build_object('templateId',$1::text)))
 ORDER BY 1,2`, id)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	seen := map[struct{ id, groupVersion, version string }]bool{}
	for rows.Next() {
		var family, groupID string
		var raw []byte
		if err := rows.Scan(&family, &groupID, &raw); err != nil {
			return nil, nil, err
		}
		d, err := parseDoc(raw)
		if err != nil {
			return nil, nil, err
		}
		if !s.owns(d) || !d.matches(groupID, "id") {
			continue
		}
		if family == "dp_stack_v1" {
			used := map[string]bool{}
			for _, binding := range append(d.children("members"), d) {
				if v := binding.text("templateVersion"); v != "" && binding.text("templateId") == id && s.owns(binding) && !used[v] {
					counts[v]++
					used[v] = true
				}
			}
			continue
		}
		versions := []templateDoc{d}
		if len(d.children("versions")) > 0 {
			// Every saved run group version can still be started.
			versions = d.children("versions")
		}
		for _, g := range versions {
			if !s.owns(g) || !g.matches(groupID, "groupId", "id") {
				continue
			}
			ref := groupReference{ID: groupID, Name: g.text("name"), Version: g.text("version")}
			if ref.Name == "" {
				ref.Name = d.text("name")
			}
			for _, m := range g.children("members") {
				if m.text("templateId") != id || !s.owns(m) {
					continue
				}
				v := m.text("templateVersion")
				if v == "" {
					v = current
				}
				key := struct{ id, groupVersion, version string }{groupID, ref.Version, v}
				if !seen[key] {
					groups[v] = append(groups[v], ref)
					seen[key] = true
				}
			}
		}
	}
	return counts, groups, rows.Err()
}

func (d templateDoc) children(key string) []templateDoc {
	arr, _ := d[key].([]any)
	out := make([]templateDoc, 0, len(arr))
	for _, v := range arr {
		if child, ok := v.(map[string]any); ok {
			out = append(out, child)
		}
	}
	return out
}
func (s *Service) handleTemplateVersions(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	env, id := r.PathValue("environment"), r.PathValue("id")
	db, app, err := s.OpenEnvDB(r.Context(), env)
	if err != nil {
		versionFailure(w, err)
		return
	}
	tx, err := db.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		versionFailure(w, err)
		return
	}
	defer tx.Rollback()
	scope := templateScope{env, app}
	rows, err := tx.QueryContext(r.Context(), `SELECT v.version,v.revision,v.description,jsonb_array_length(v.steps),
 v.updated_by,v.updated_at,v.is_current,coalesce(t.source_version_id,'')
 FROM deploy_templates t JOIN deploy_template_versions v ON v.template_id=t.id
 WHERE t.app_id=$1 AND t.id=$2 AND v.archived_at IS NULL ORDER BY v.updated_at,v.revision`, app, id)
	if err != nil {
		versionFailure(w, err)
		return
	}
	defer rows.Close()
	var current, revision string
	var items []templateVersionRow
	for rows.Next() {
		var x templateVersionRow
		var updated time.Time
		if err := rows.Scan(&x.Version, &x.Revision, &x.Description, &x.StepCount, &x.UpdatedBy, &updated, &x.Current, &x.SourceVersionID); err != nil {
			versionFailure(w, err)
			return
		}
		x.UpdatedAt = updated.UTC().Format(time.RFC3339Nano)
		x.ReadOnly = x.SourceVersionID != ""
		if x.Current {
			current, revision = x.Version, x.Revision
		}
		items = append(items, x)
	}
	if err := rows.Err(); err != nil {
		versionFailure(w, err)
		return
	}
	if current == "" {
		versionFailure(w, sql.ErrNoRows)
		return
	}
	counts, groups, err := scope.versionUsage(r.Context(), tx, id, current)
	if err != nil {
		versionFailure(w, err)
		return
	}
	for i := range items {
		x := &items[i]
		x.DeployCount = counts[x.Version]
		x.RunGroups = append([]groupReference{}, groups[x.Version]...)
	}
	httpx.WriteJSON(w, 200, map[string]any{"templateId": id, "currentVersion": current, "revision": revision, "items": items})
}

// 归档后释放版本号，已建堆栈仍能按修订读取。
func (s *Service) handleDeleteTemplateVersion(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	env, id, version := r.PathValue("environment"), r.PathValue("id"), r.PathValue("version")
	db, app, err := s.OpenEnvDB(r.Context(), env)
	if err != nil {
		versionFailure(w, err)
		return
	}
	scope := templateScope{env, app}
	tx := scope.begin(w, r, db, actor, perm.PermDeployTemplateWrite, nil)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	current, err := scope.load(r.Context(), tx, templateKey{id: id}, true)
	if err != nil {
		versionFailure(w, err)
		return
	}
	x, err := scope.load(r.Context(), tx, templateKey{id: id, version: version}, true)
	if err != nil {
		versionFailure(w, err)
		return
	}
	if revision := strings.TrimSpace(r.URL.Query().Get("revision")); revision != "" && revision != x.Revision {
		versionFailure(w, errRevision)
		return
	}
	if x.ReadOnly {
		versionFailure(w, errReadOnly)
		return
	}
	if version == current.Version {
		httpx.Fail(w, 409, "当前版本不能删除。请先以其他版本为基础另存为新版本")
		return
	}
	_, groups, err := scope.versionUsage(r.Context(), tx, id, current.Version)
	if err != nil {
		versionFailure(w, err)
		return
	}
	if refs := groups[version]; len(refs) > 0 {
		names := make([]string, 0, len(refs))
		for _, g := range refs {
			names = append(names, strings.TrimSpace(g.Name+" "+g.Version))
		}
		httpx.Fail(w, 409, "该版本被运行组引用，不能删除："+strings.Join(names, "、"))
		return
	}
	if _, err := (versionWriter{tx}).ExecContext(r.Context(), `UPDATE deploy_template_versions SET archived_at=clock_timestamp()
 WHERE template_id=$1 AND revision=$2 AND archived_at IS NULL AND NOT is_current`, id, x.Revision); err != nil {
		versionFailure(w, err)
		return
	}
	if scope.commit(w, r, tx, actor, "deploy.template.version.delete", id, map[string]any{"name": x.Name, "version": version, "revision": x.Revision}) {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "version": version})
	}
}

// 取得部署写锁后重新确认操作者和环境权限。
func (s templateScope) begin(w http.ResponseWriter, r *http.Request, db *sql.DB, actor httpx.Actor, permission string, confirm *string) *sql.Tx {
	ctx := r.Context()
	tx, err := (contract.Service{DB: db}).LockWrites(ctx)
	if err != nil {
		versionFailure(w, err)
		return nil
	}
	if !s.authorized(r, tx, actor, permission, confirm) {
		tx.Rollback()
		httpx.Fail(w, 403, "当前环境不可写或操作权限已失效")
		return nil
	}
	return tx
}

func (s templateScope) authorized(r *http.Request, tx *sql.Tx, actor httpx.Actor, permission string, confirm *string) bool {
	ctx := r.Context()
	var admin bool
	if tx.QueryRowContext(ctx, `SELECT is_admin FROM iam_users WHERE id=$1 AND account_status='active' FOR SHARE`, actor.ID).Scan(&admin) != nil {
		return false
	}
	if !admin {
		var level string
		if tx.QueryRowContext(ctx, `SELECT level FROM iam_memberships WHERE environment_id=$1 AND user_id=$2 FOR SHARE`, s.env, actor.ID).Scan(&level) != nil {
			return false
		}
	}
	var name, class string
	if tx.QueryRowContext(ctx, `SELECT name,environment_class FROM env_environments WHERE id=$1 FOR SHARE`, s.env).Scan(&name, &class) != nil {
		return false
	}
	if confirm != nil && httpx.CheckProductionConfirm(class, name, *confirm) != nil {
		return false
	}
	if raw, ok := token.IsIAMBearerToken(r.Header.Get("Authorization")); ok {
		var tokenID string
		if tx.QueryRowContext(ctx, `SELECT id FROM iam_tokens WHERE token_hash=$1 AND owner_id=$2 AND owner_type='user' AND revoked_at IS NULL AND expires_at>clock_timestamp() FOR SHARE`, store.TokenDigest(raw), actor.ID).Scan(&tokenID) != nil {
			return false
		}
	} else if actor.SubjectType == store.SubjectTypePersonalToken || store.SubjectTypeFromContext(ctx) == store.SubjectTypePersonalToken {
		return false
	} else if _, err := r.Cookie(httpx.SessionCookieName); err == nil {
		if _, _, err := iam.LockLocalSession(r, tx, actor.ID, false); err != nil {
			return false
		}
	}
	decision, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{SubjectID: actor.ID, EnvID: s.env, Permission: permission, ScopeType: perm.ScopeEnvironment})
	return err == nil && decision.Allowed
}

// A trigger may skip an INSERT without returning a SQL error. Treat a
// missing document or success audit as a failed write.
type versionWriter struct{ *sql.Tx }

func (w versionWriter) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	result, err := w.Tx.ExecContext(ctx, query, args...)
	if err == nil && (strings.HasPrefix(query, "INSERT INTO ") || strings.HasPrefix(query, "UPDATE ")) {
		n, e := result.RowsAffected()
		if e != nil {
			return nil, e
		}
		if n != 1 {
			return nil, errors.New("部署写入影响的记录数不等于一")
		}
	}
	return result, err
}

func (s templateScope) commit(w http.ResponseWriter, r *http.Request, tx *sql.Tx, actor httpx.Actor, action, id string, detail map[string]any) bool {
	kind := actor.SubjectType
	if kind == "" || kind == store.SubjectTypePersonalToken {
		kind = "user"
	}
	err := audit.RecordEnv(r.Context(), versionWriter{tx}, audit.Event{ProjectID: s.env, ActorID: actor.ID, ActorName: actor.Username, ActorType: kind, Action: action, ResourceType: "deploy", ResourceID: id, Outcome: "success", Detail: detail})
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		versionFailure(w, err)
		return false
	}
	return true
}

func validVersion(v string) bool {
	return strings.TrimSpace(v) == v && v != "" && v != "." && v != ".." && utf8.RuneCountInString(v) <= 64 && !strings.ContainsAny(v, "/\\?#") && strings.IndexFunc(v, unicode.IsControl) < 0
}

// DeployTemplateUpdateRequest is the request payload for PUT /environments/{environment}/deploy/templates/{id} (G01).
type DeployTemplateUpdateRequest struct {
	Name             string                   `json:"name,omitempty" label:"模板名称"`
	Version          string                   `json:"version,omitempty" label:"模板版本号" maxLength:"64" desc:"省略时沿用当前版本"`
	BaseVersion      string                   `json:"baseVersion,omitempty" label:"基础版本号" maxLength:"64"`
	ExpectedRevision string                   `json:"expectedRevision,omitempty" label:"期望当前修订" desc:"用于并发编辑乐观锁校验"`
	BaseRevision     string                   `json:"baseRevision,omitempty" label:"基础版本修订"`
	Description      *string                  `json:"description,omitempty" label:"模板描述"`
	Steps            []TemplateStep           `json:"steps,omitempty" label:"部署步骤列表"`
	Parameters       []contract.TemplateParam `json:"parameters,omitempty" label:"模板参数列表"`
}

// DeployTemplateVersionCreateRequest is the request payload for POST /environments/{environment}/deploy/templates/{id}/versions (G01).
type DeployTemplateVersionCreateRequest struct {
	Name             string                   `json:"name,omitempty" label:"模板名称"`
	Version          string                   `json:"version" label:"新模板版本号" required:"true" minLength:"1" maxLength:"64"`
	BaseVersion      string                   `json:"baseVersion,omitempty" label:"基础版本号" maxLength:"64"`
	ExpectedRevision string                   `json:"expectedRevision,omitempty" label:"期望当前修订" desc:"用于并发编辑乐观锁校验"`
	BaseRevision     string                   `json:"baseRevision,omitempty" label:"基础版本修订"`
	Description      *string                  `json:"description,omitempty" label:"模板描述"`
	Steps            []TemplateStep           `json:"steps,omitempty" label:"部署步骤列表"`
	Parameters       []contract.TemplateParam `json:"parameters,omitempty" label:"模板参数列表"`
}

func (s *Service) editTemplate(w http.ResponseWriter, r *http.Request, branch bool) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	env, id := r.PathValue("environment"), r.PathValue("id")
	db, app, err := s.OpenEnvDB(r.Context(), env)
	if err != nil {
		versionFailure(w, err)
		return
	}
	scope := templateScope{env, app}
	current, err := scope.load(r.Context(), db, templateKey{id: id}, false)
	if err != nil {
		versionFailure(w, err)
		return
	}
	if current.ReadOnly {
		versionFailure(w, errReadOnly)
		return
	}
	var edit DeployTemplateUpdateRequest
	if !deploymentBody(w, r, &edit, false) {
		return
	}
	if !branch {
		if edit.BaseVersion != "" && edit.BaseVersion != current.Version {
			versionFailure(w, errRevision)
			return
		}
		if edit.Version == "" {
			edit.Version = current.Version
		}
	}
	if !validVersion(edit.Version) && edit.Version != current.Version {
		httpx.FailField(w, "version", "版本号须为 1 至 64 个有效字符")
		return
	}
	if edit.ExpectedRevision != "" && edit.ExpectedRevision != current.Revision {
		versionFailure(w, errRevision)
		return
	}
	if branch && edit.Version == current.Version {
		httpx.Fail(w, 409, "该模板版本号已存在，请使用新版本号")
		return
	}
	base := current
	if edit.BaseVersion != "" && edit.BaseVersion != current.Version {
		base, err = scope.load(r.Context(), db, templateKey{id: id, version: edit.BaseVersion}, false)
	}
	if err != nil {
		versionFailure(w, err)
		return
	}
	if base.ReadOnly {
		versionFailure(w, errReadOnly)
		return
	}
	if edit.BaseRevision != "" && edit.BaseRevision != base.Revision {
		versionFailure(w, errRevision)
		return
	}
	req := base
	req.Version = edit.Version
	if strings.TrimSpace(edit.Name) != "" {
		req.Name = edit.Name
	}
	if edit.Description != nil {
		req.Description = *edit.Description
	}
	if edit.Steps != nil {
		req.Steps = edit.Steps
		if edit.BaseVersion == base.Version && edit.ExpectedRevision == current.Revision && base.storedApp == app {
			preserveHostCredentials(req.Steps, base.Steps)
		}
	}
	if edit.Parameters != nil {
		req.Parameters = edit.Parameters
	}
	var fields []httpx.FieldError
	req.Parameters, fields = contract.ValidateAndNormalizeTemplateParams(req.Parameters)
	if len(fields) > 0 {
		httpx.FailFields(w, fields)
		return
	}
	if !s.validateDeployment(w, r, actor.ID, req.Steps, req.Parameters, false) {
		return
	}
	tx := scope.begin(w, r, db, actor, perm.PermDeployTemplateWrite, nil)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	locked, err := scope.load(r.Context(), tx, templateKey{id: id}, true)
	if err != nil {
		versionFailure(w, err)
		return
	}
	if locked.Revision != current.Revision || locked.ReadOnly {
		versionFailure(w, errRevision)
		return
	}
	source := locked
	if base.Version != current.Version {
		source, err = scope.load(r.Context(), tx, templateKey{id: id, version: base.Version}, true)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			versionFailure(w, err)
			return
		}
		if source.Revision != base.Revision {
			versionFailure(w, errRevision)
			return
		}
	}
	if req.Version != current.Version {
		var used bool
		if err := tx.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT FROM deploy_template_versions WHERE template_id=$1 AND version=$2 AND archived_at IS NULL)`, id, req.Version).Scan(&used); err != nil {
			versionFailure(w, err)
			return
		}
		if used {
			httpx.Fail(w, 409, "该模板版本号已存在，请使用新版本号")
			return
		}
	}
	status, action := 200, "deploy.template.update"
	if branch {
		status, action = 201, "deploy.template.version.create"
	}
	s.writer(scope, db).persist(w, r, tx, actor, source, req, action, status)
}

// 新建、导入和另存均创建本地模板，另存时在锁内重查原修订。
func (s templateWriter) create(w http.ResponseWriter, r *http.Request, actor httpx.Actor, req TemplateRecord, action string, source *TemplateRecord) {
	if !validVersion(req.Version) {
		httpx.FailField(w, "version", "版本号须为 1 至 64 个有效字符")
		return
	}
	tx := s.begin(w, r, s.db, actor, perm.PermDeployTemplateWrite, nil)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	var base TemplateRecord
	if source != nil {
		selected, err := s.requested(r, tx, true)
		if err != nil || selected.Revision != source.Revision {
			versionFailure(w, errRevision)
			return
		}
		base = selected
	}
	s.persist(w, r, tx, actor, base, req, action, 201)
}

func (s templateWriter) persist(w http.ResponseWriter, r *http.Request, tx *sql.Tx, actor httpx.Actor, base, req TemplateRecord, action string, status int) {
	if !s.checkSQLFiles(w, r, tx, actor, base, req) || !s.checkRepositoryWrites(w, r, tx, actor, base, req) {
		return
	}
	if !s.storeHostPasswords(w, r, tx, base, req) {
		return
	}
	params, err := json.Marshal(req.Parameters)
	if err != nil {
		versionFailure(w, err)
		return
	}
	steps, err := json.Marshal(storedSteps(req.Steps))
	if err != nil {
		versionFailure(w, err)
		return
	}
	writer := versionWriter{tx}
	ctx := r.Context()
	creator := actor.ID
	if base.ID == req.ID {
		// 同版本保存只归档上一修订。另存新版本时原版本仍可用。
		if base.Version == req.Version {
			creator = base.CreatedBy
		}
		_, err = writer.ExecContext(ctx, `UPDATE deploy_template_versions SET is_current=false,
 archived_at=CASE WHEN version=$2 THEN clock_timestamp() END
 WHERE template_id=$1 AND is_current`, req.ID, req.Version)
	} else {
		_, err = writer.ExecContext(ctx, `INSERT INTO deploy_templates(id,app_id) VALUES($1,$2)`, req.ID, s.app)
	}
	if err != nil {
		versionFailure(w, err)
		return
	}
	_, err = writer.ExecContext(ctx, `INSERT INTO deploy_template_versions
 (template_id,version,name,description,parameters,steps,created_by,updated_by)
 VALUES ($1,$2,$3,$4,coalesce(nullif($5::jsonb,'null'::jsonb),'[]'::jsonb),$6,$7,$8)`,
		req.ID, req.Version, req.Name, req.Description, params, steps, creator, actor.ID)
	if err != nil {
		versionFailure(w, err)
		return
	}
	snap, err := s.load(ctx, tx, templateKey{id: req.ID}, false)
	if err != nil {
		versionFailure(w, err)
		return
	}
	if snap.Version != req.Version {
		versionFailure(w, errRevision)
		return
	}
	detail := map[string]any{"name": req.Name, "version": req.Version, "revision": snap.Revision}
	if base.ID != "" {
		detail["sourceId"], detail["baseVersion"] = base.ID, base.Version
	}
	if s.commit(w, r, tx, actor, action, req.ID, detail) {
		httpx.WriteJSON(w, status, snap)
	}
}

// StackOpsMemberSteps reads the exact creation revision, including a
// same-version edit archived by the template writer. Only a full, unique
// host parameter used by a registered script identifies a member group.
func StackOpsMemberSteps(ctx context.Context, tx *sql.Tx, env, app, id, version, revision string) (string, map[string][2]string, error) {
	scope := templateScope{env, app}
	if revision == "" || version == "" {
		return "", nil, nil
	}
	x, err := scope.load(ctx, tx, templateKey{id, version, revision}, false)
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, errScope) || errors.Is(err, errHistory) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	if x.ReadOnly {
		return "", nil, nil
	}
	host := ""
	for _, p := range x.Parameters {
		if p.Type != contract.ParamTypeHost {
			continue
		}
		if host != "" || p.Key == "" || p.Sensitive {
			return "", nil, nil
		}
		host = p.Key
	}
	if host == "" {
		return "", nil, nil
	}
	steps := map[string][2]string{}
	for i, st := range x.Steps {
		if st.Disable || st.Type != "script" {
			continue
		}
		ref, provided, ok := contract.FormatHostParamValue(st.Config["hosts"])
		if !ok || !provided || ref != "${"+host+"}" {
			continue
		}
		id, _ := st.Config["scriptId"].(string)
		digest, _ := st.Config["scriptDigest"].(string)
		if id == "" || len(st.inputErrors) > 0 || st.Config["scriptContent"] != nil && st.Config["scriptContent"] != "" {
			continue
		}
		key := stepKey(st, i)
		if _, dup := steps[key]; dup {
			return "", nil, nil
		}
		steps[key] = [2]string{id, strings.ToLower(digest)}
	}
	return host, steps, nil
}

// StackOpsSharedParams returns the stack's verified, non-sensitive, non-host
// shared parameter values declared in the pinned creation template revision and
// recorded in deploy_stacks.payload->'parameters'.
func StackOpsSharedParams(ctx context.Context, tx *sql.Tx, env, app, stackID, id, version, revision string) (map[string]string, error) {
	scope := templateScope{env, app}
	if revision == "" || version == "" {
		return nil, nil
	}
	x, err := scope.load(ctx, tx, templateKey{id, version, revision}, false)
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, errScope) || errors.Is(err, errHistory) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if x.ReadOnly {
		return nil, nil
	}
	allowed := map[string]bool{}
	for _, p := range x.Parameters {
		if p.Key == "" || p.Sensitive || p.Type == contract.ParamTypeHost || p.Key == "hostName" || p.Key == "hostIp" || p.Key == "stackId" {
			continue
		}
		allowed[p.Key] = true
	}
	out := map[string]string{}
	if len(allowed) == 0 {
		return out, nil
	}
	var raw []byte
	err = tx.QueryRowContext(ctx, `SELECT payload->'parameters' FROM deploy_stacks WHERE family='dp_stack_v1' AND id=$1 AND payload->>'appId'=$2`, stackID, app).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) || len(raw) == 0 || string(raw) == "null" {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	var stored map[string]any
	if json.Unmarshal(raw, &stored) != nil || stored == nil {
		return out, nil
	}
	for k := range allowed {
		v, ok := stored[k]
		if !ok || v == nil {
			continue
		}
		switch val := v.(type) {
		case string:
			if strings.ContainsRune(val, 0) {
				continue
			}
			out[k] = val
		case bool:
			out[k] = strconv.FormatBool(val)
		case float64:
			if !math.IsNaN(val) && !math.IsInf(val, 0) {
				out[k] = strconv.FormatFloat(val, 'f', -1, 64)
			}
		}
	}
	return out, nil
}
