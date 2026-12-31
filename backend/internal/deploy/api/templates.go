package api

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"hiops/internal/deploy/api/listpage"
	"hiops/internal/deploy/api/templateusage"
	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

func (s *Service) handleListTemplates(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, perm.LevelRead)
	if !ok {
		return
	}
	page, ok := listpage.Read(w, r, map[string]string{"name": "v.name", "updatedAt": "v.updated_at"})
	if !ok {
		return
	}
	ctx := r.Context()
	tx, err := scope.snapshot(ctx)
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	defer tx.Rollback()
	const match = `($1='' OR strpos(lower(v.name),lower($1))>0 OR strpos(lower(v.version),lower($1))>0)`
	if err := tx.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER (WHERE `+match+`)`+currentVersion, page.Query).Scan(&page.TabTotal, &page.Total); err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	rows, err := tx.QueryContext(ctx, `SELECT t.id,v.revision,v.version,v.name,v.description,v.source_version_id,v.updated_at,v.updated_by,
 jsonb_array_length(v.steps),jsonb_array_length(v.parameters),
 EXISTS(SELECT 1 FROM jsonb_array_elements(v.steps) step WHERE NOT step @> '{"disable":true}')`+currentVersion+`WHERE `+match+` ORDER BY `+page.Order+`t.seq DESC LIMIT $2 OFFSET $3`,
		page.Query, page.PageSize, page.Offset())
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	defer rows.Close()
	items := make([]DeployTemplateListItem, 0, page.PageSize)
	var ids, editors []string
	for rows.Next() {
		var editor string
		var t DeployTemplateListItem
		var updated time.Time
		if err := rows.Scan(&t.ID, &t.Revision, &t.Version, &t.Name, &t.Description, &t.SourceVersionID, &updated, &editor,
			&t.StepCount, &t.ParameterCount, &t.Runnable); err != nil {
			httpx.ReadError(w, r, err)
			return
		}
		t.UpdatedAt, t.ReadOnly = wireTime(updated), t.SourceVersionID != ""
		items = append(items, t)
		ids, editors = append(ids, t.ID), append(editors, editor)
	}
	if err := rows.Err(); err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	counts, err := templateusage.StackCounts(ctx, tx, ids)
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	names, err := templateusage.MemberNames(ctx, tx, scope.env, scope.actor.ID, editors)
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	for i := range items {
		items[i].UpdatedByName = names[editors[i]]
		items[i].DeployCount = counts[templateusage.Version{TemplateID: items[i].ID, Version: items[i].Version}]
	}
	httpx.WriteJSON(w, http.StatusOK, DeployTemplateList{Items: items, Metadata: page.Metadata})
}

// template reads what the path and the query string select.
func (s *Service) template(w http.ResponseWriter, r *http.Request) (TemplateRecord, bool) {
	scope, ok := s.open(w, r, perm.LevelRead)
	if !ok {
		return TemplateRecord{}, false
	}
	return requestedTemplate(w, r, scope.db, "")
}

func requestedTemplate(w http.ResponseWriter, r *http.Request, db reader, expected string) (TemplateRecord, bool) {
	q, ok := versionQuery(w, r, "version", "revision")
	if !ok {
		return TemplateRecord{}, false
	}
	version := r.PathValue("version")
	if q.Has("version") && version != "" && version != q.Get("version") {
		httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, "路径和查询的版本不一致", map[string]any{"field": "version"})
		return TemplateRecord{}, false
	}
	if version == "" {
		version = q.Get("version")
	}
	t, err := readTemplate(r.Context(), db, r.PathValue("id"), version, q.Get("revision"))
	if expected != "" && (errors.Is(err, sql.ErrNoRows) || err == nil && t.Revision != expected) {
		err = errRevision
	}
	if err != nil {
		writeFailure(w, r, err)
		return TemplateRecord{}, false
	}
	return t, true
}

func (s *Service) handleGetTemplate(w http.ResponseWriter, r *http.Request) {
	if t, ok := s.template(w, r); ok {
		httpx.WriteJSON(w, 200, t)
	}
}

func (s *Service) handleExportTemplate(w http.ResponseWriter, r *http.Request) {
	if t, ok := s.template(w, r); ok {
		httpx.WriteJSON(w, 200, map[string]any{"formatVersion": exportFormat, "template": t})
	}
}

func (s *Service) handleCreateTemplate(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	var in DeployTemplateCreateRequest
	if !readBody(w, r, &in, false) {
		return
	}
	if strings.TrimSpace(in.Name) == "" {
		httpx.FailField(w, "name", "模板名称不能为空")
		return
	}
	s.createTemplate(w, r, scope, TemplateRecord{
		Name: in.Name, Version: in.Version, Description: in.Description, Parameters: in.Parameters, Steps: in.Steps,
	}, "deploy.template.create", nil)
}

func (s *Service) handleImportTemplate(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	var in DeployTemplateImportRequest
	if !readBody(w, r, &in, false) {
		return
	}
	if in.FormatVersion != exportFormat {
		httpx.FailField(w, "formatVersion", wrongExportFile)
		return
	}
	t := in.Template
	if strings.TrimSpace(t.Name) == "" {
		httpx.FailField(w, "template.name", "导入文件里没有模板名称")
		return
	}
	s.createTemplate(w, r, scope, TemplateRecord{
		Name: t.Name, Version: t.Version, Description: t.Description, Parameters: t.Parameters, Steps: t.Steps,
	}, "deploy.template.import", nil)
}

func (s *Service) handleSaveAsTemplate(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	source, ok := requestedTemplate(w, r, scope.db, "")
	if !ok {
		return
	}
	var in DeployTemplateSaveAsRequest
	if !readBody(w, r, &in, true) {
		return
	}
	t := source
	t.SourceVersionID = ""
	t.Name = orDefault(in.Name, source.Name+"-本地副本")
	t.Version = orDefault(in.Version, source.Version)
	t.Description = orDefault(in.Description, source.Description)
	s.createTemplate(w, r, scope, t, "deploy.template.save_as", &source)
}

func orDefault(v, fallback string) string {
	if v = strings.TrimSpace(v); v == "" {
		return fallback
	}
	return v
}

// createTemplate checks and stores a new environment template. The source of a
// copy is read again under the lock and must not have changed.
func (s *Service) createTemplate(w http.ResponseWriter, r *http.Request, scope envScope, t TemplateRecord, action string, source *TemplateRecord) {
	t.ID, t.Version = store.UID(), orDefault(t.Version, "1.0.0")
	if !contract.ValidVersion(t.Version) {
		httpx.FailField(w, "version", "版本号须为 1 至 64 个有效字符")
		return
	}
	if !s.checkTemplate(w, r, scope, &t) {
		return
	}
	tx := scope.begin(w, r, perm.PermDeployTemplateWrite, nil)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	var base TemplateRecord
	if source != nil {
		var ok bool
		base, ok = requestedTemplate(w, r, tx, source.Revision)
		if !ok {
			return
		}
	}
	s.saveTemplate(w, r, tx, scope, base, t, action, http.StatusCreated)
}

// saveTemplate stores checked content and answers with what was saved.
func (s *Service) saveTemplate(w http.ResponseWriter, r *http.Request, tx *sql.Tx, scope envScope, base, req TemplateRecord, action string, status int) {
	if !s.checkSQLFiles(w, r, tx, scope, base, req) || !scope.checkRepositoryFiles(w, r, tx, req.Steps) || !s.storeHostPasswords(w, r, tx, scope, base, req) {
		return
	}
	saved, err := SaveTemplate(r.Context(), tx, scope.actor.ID, req)
	if err != nil {
		writeFailure(w, r, err)
		return
	}
	detail := map[string]any{"name": saved.Name, "version": saved.Version, "revision": saved.Revision}
	if base.ID != "" {
		detail["sourceId"], detail["baseVersion"] = base.ID, base.Version
	}
	if scope.commit(w, r, tx, action, saved.ID, detail) {
		httpx.WriteJSON(w, status, saved)
	}
}

// checkTemplate normalizes the parameters and checks every step against them.
func (s *Service) checkTemplate(w http.ResponseWriter, r *http.Request, scope envScope, t *TemplateRecord) bool {
	params, fields := contract.ValidateAndNormalizeTemplateParams(t.Parameters)
	if len(fields) > 0 {
		httpx.FailFields(w, fields)
		return false
	}
	t.Parameters = params
	return s.validateDeployment(w, r, scope.actor.ID, t.Steps, t.Parameters, false)
}

func (s *Service) handleUpdateTemplate(w http.ResponseWriter, r *http.Request) {
	branch := r.Method == http.MethodPost
	scope, ok := s.open(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	id := r.PathValue("id")
	current, err := readTemplate(r.Context(), scope.db, id, "", "")
	if err != nil {
		writeFailure(w, r, err)
		return
	}
	if current.ReadOnly {
		writeFailure(w, r, errReadOnly)
		return
	}
	var in DeployTemplateUpdateRequest
	if !readBody(w, r, &in, false) {
		return
	}
	if !branch {
		if in.BaseVersion != "" && in.BaseVersion != current.Version {
			writeFailure(w, r, errRevision)
			return
		}
		if in.Version == "" {
			in.Version = current.Version
		}
	}
	if !contract.ValidVersion(in.Version) {
		httpx.FailField(w, "version", "版本号须为 1 至 64 个有效字符")
		return
	}
	if in.ExpectedRevision != "" && in.ExpectedRevision != current.Revision {
		writeFailure(w, r, errRevision)
		return
	}
	base := current
	if in.BaseVersion != "" && in.BaseVersion != current.Version {
		base, err = readTemplate(r.Context(), scope.db, id, in.BaseVersion, "")
		if err != nil {
			writeFailure(w, r, err)
			return
		}
	}
	if in.BaseRevision != "" && in.BaseRevision != base.Revision {
		writeFailure(w, r, errRevision)
		return
	}
	next := base
	next.Version = in.Version
	if strings.TrimSpace(in.Name) != "" {
		next.Name = in.Name
	}
	if in.Description != nil {
		next.Description = *in.Description
	}
	if in.Parameters != nil {
		next.Parameters = in.Parameters
	}
	if in.Steps != nil {
		next.Steps = in.Steps
		if in.BaseVersion == base.Version && in.ExpectedRevision == current.Revision {
			preserveHostCredentials(next.Steps, base.Steps)
		}
	}
	if !s.checkTemplate(w, r, scope, &next) {
		return
	}
	tx := scope.begin(w, r, perm.PermDeployTemplateWrite, nil)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	// Once the model is locked, check both revisions without loading the documents again.
	var unchanged, used bool
	err = tx.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1`+currentVersion+`
 JOIN deploy_template_versions b ON b.template_id=t.id AND b.live AND b.version=$3
 WHERE t.id=$1 AND v.revision=$2 AND b.revision=$4),
 EXISTS(SELECT 1 FROM deploy_template_versions WHERE template_id=$1 AND version=$5 AND live)`,
		id, current.Revision, base.Version, base.Revision, next.Version).Scan(&unchanged, &used)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if !unchanged {
		writeFailure(w, r, errRevision)
		return
	}
	if used && (branch || next.Version != current.Version) {
		httpx.Fail(w, 409, "该模板版本号已存在，请使用新版本号")
		return
	}
	status, action := http.StatusOK, "deploy.template.update"
	if branch {
		status, action = http.StatusCreated, "deploy.template.version.create"
	}
	s.saveTemplate(w, r, tx, scope, base, next, action, status)
}

// TemplateVersionRow is one row of GET .../templates/{id}/versions.
type TemplateVersionRow struct {
	Version         string              `json:"version"`
	Revision        string              `json:"revision"`
	Description     string              `json:"description"`
	StepCount       int                 `json:"stepCount"`
	DeployCount     int64               `json:"deployCount"`
	RunGroups       []RunGroupReference `json:"runGroups" required:"true"`
	UpdatedBy       string              `json:"updatedBy"`
	UpdatedAt       string              `json:"updatedAt"`
	Current         bool                `json:"current"`
	ReadOnly        bool                `json:"readOnly"`
	SourceVersionID string              `json:"sourceVersionId,omitempty"`
}

type TemplateVersionList struct {
	TemplateID     string               `json:"templateId"`
	CurrentVersion string               `json:"currentVersion"`
	Revision       string               `json:"revision"`
	Items          []TemplateVersionRow `json:"items" required:"true"`
}

func (s *Service) handleTemplateVersions(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, perm.LevelRead)
	if !ok {
		return
	}
	ctx, id := r.Context(), r.PathValue("id")
	tx, err := scope.snapshot(ctx)
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	defer tx.Rollback()
	counts, err := templateusage.StackCounts(ctx, tx, []string{id})
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	groups, err := groupReferences(ctx, tx, id, "")
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	rows, err := tx.QueryContext(ctx, `SELECT v.version,v.revision,v.description,jsonb_array_length(v.steps),
 `+store.PersonName("v.updated_by")+`,v.updated_at,v.source_version_id,v.version=t.current_version`+templateSource+`
 WHERE t.id=$1 AND v.live ORDER BY v.created_at,v.seq`, id)
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	defer rows.Close()
	out := TemplateVersionList{TemplateID: id, Items: []TemplateVersionRow{}}
	for rows.Next() {
		var v TemplateVersionRow
		var updated time.Time
		if err := rows.Scan(&v.Version, &v.Revision, &v.Description, &v.StepCount, &v.UpdatedBy, &updated, &v.SourceVersionID, &v.Current); err != nil {
			httpx.ReadError(w, r, err)
			return
		}
		v.UpdatedAt, v.ReadOnly = wireTime(updated), v.SourceVersionID != ""
		if v.Current {
			out.CurrentVersion, out.Revision = v.Version, v.Revision
		}
		v.DeployCount = counts[templateusage.Version{TemplateID: id, Version: v.Version}]
		v.RunGroups = append([]RunGroupReference{}, groups[v.Version]...)
		out.Items = append(out.Items, v)
	}
	if err := rows.Err(); err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	if out.CurrentVersion == "" {
		writeFailure(w, r, sql.ErrNoRows)
		return
	}
	httpx.WriteJSON(w, 200, out)
}

// handleDeleteTemplateVersion removes one saved version. The current version,
// versions from a product and versions used by a run group stay. The content is
// kept by revision for the stacks created from it; it cannot be deployed again.
func (s *Service) handleDeleteTemplateVersion(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	q, ok := versionQuery(w, r, "revision")
	if !ok {
		return
	}
	revision := q.Get("revision")
	ctx, id, version := r.Context(), r.PathValue("id"), r.PathValue("version")
	tx := scope.begin(w, r, perm.PermDeployTemplateWrite, nil)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	var name, savedRevision string
	var readOnly, current bool
	err := tx.QueryRowContext(ctx, `SELECT v.name,v.revision,v.source_version_id<>'',v.version=t.current_version`+templateSource+`
 WHERE t.id=$1 AND v.version=$2 AND v.live`, id, version).Scan(&name, &savedRevision, &readOnly, &current)
	if err != nil {
		writeFailure(w, r, err)
		return
	}
	if revision != "" && revision != savedRevision {
		writeFailure(w, r, errRevision)
		return
	}
	if readOnly {
		writeFailure(w, r, errReadOnly)
		return
	}
	if current {
		httpx.Fail(w, 409, "当前版本不能删除。请先以其他版本为基础另存为新版本")
		return
	}
	groups, err := groupReferences(ctx, tx, id, version)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if refs := groups[version]; len(refs) > 0 {
		names := make([]string, 0, len(refs))
		for _, g := range refs {
			names = append(names, g.Name+" "+g.Version)
		}
		httpx.Fail(w, 409, "该版本被运行组引用，不能删除："+strings.Join(names, "、"))
		return
	}
	if _, err := (exactWriter{tx}).ExecContext(ctx, `UPDATE deploy_template_versions SET live=false,updated_by=$3,updated_at=now() WHERE template_id=$1 AND revision=$2`, id, savedRevision, scope.actor.ID); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if scope.commit(w, r, tx, "deploy.template.version.delete", id, map[string]any{"name": name, "version": version, "revision": savedRevision}) {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "version": version})
	}
}
