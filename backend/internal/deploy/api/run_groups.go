package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"hiops/internal/deploy/api/listpage"
	"hiops/internal/deploy/contract"
	"hiops/internal/execution/hoststep"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

const runGroupBase = "/environments/{environment}/deploy/run-groups/{id}"

func init() {
	openapi.RegisterFragment(openapi.Fragment{Name: "deploy_run_groups", Operations: map[string]openapi.OperationOverride{
		"GET " + runGroupBase: {QueryParameters: []map[string]any{
			{"name": "version", "in": "query", "description": "运行组版本，省略时读当前版本", "schema": map[string]any{"type": "string", "maxLength": 64}},
		}},
		"PUT " + runGroupBase: {RequestSchema: "DeployRunGroupUpdateRequest"},
		"DELETE " + runGroupBase: {QueryParameters: []map[string]any{
			{"name": "revision", "in": "query", "description": "指定时拒绝删除已变更的运行组", "schema": map[string]any{"type": "string"}},
		}},
		"POST " + runGroupBase + "/versions": {RequestSchema: "DeployRunGroupVersionCreateRequest", SuccessStatus: "201"},
	}})
}

// DeployRunGroupUpdateRequest is the request payload for PUT /environments/{environment}/deploy/run-groups/{id}.
// It overwrites the current version; the name belongs to the whole group.
type DeployRunGroupUpdateRequest struct {
	ExpectedRevision string           `json:"expectedRevision" label:"期望当前修订" required:"true" minLength:"1" desc:"读取运行组时返回的修订"`
	Name             string           `json:"name" label:"运行组名称" required:"true" minLength:"1"`
	Description      string           `json:"description,omitempty" label:"版本说明"`
	Members          []RunGroupMember `json:"members" label:"模板成员列表" required:"true"`
}

// DeployRunGroupVersionCreateRequest is the request payload for POST /environments/{environment}/deploy/run-groups/{id}/versions.
// The new version becomes current; earlier versions stay readable and startable.
type DeployRunGroupVersionCreateRequest struct {
	Version          string           `json:"version" label:"新版本号" required:"true" minLength:"1" maxLength:"64"`
	ExpectedRevision string           `json:"expectedRevision" label:"期望当前修订" required:"true" minLength:"1" desc:"读取运行组时返回的修订"`
	Name             string           `json:"name" label:"运行组名称" required:"true" minLength:"1"`
	Description      string           `json:"description,omitempty" label:"版本说明"`
	Members          []RunGroupMember `json:"members" label:"模板成员列表" required:"true"`
}

// RunGroupVersionRow is one row of GET .../run-groups/{id}/versions.
type RunGroupVersionRow struct {
	Version     string `json:"version"`
	Description string `json:"description"`
	MemberCount int    `json:"memberCount"`
	DeployCount int64  `json:"deployCount"`
	UpdatedBy   string `json:"updatedBy"`
	UpdatedAt   string `json:"updatedAt"`
	Current     bool   `json:"current"`
}

// RunGroupVersionList lists the versions of a run group, newest first.
type RunGroupVersionList struct {
	RunGroupID     string               `json:"runGroupId"`
	CurrentVersion string               `json:"currentVersion"`
	Revision       string               `json:"revision"`
	Items          []RunGroupVersionRow `json:"items" required:"true"`
}

// groupSource joins each run group that is not deleted with its versions.
const (
	groupSource  = ` FROM deploy_run_groups g JOIN deploy_run_group_versions v ON v.group_id=g.id AND g.deleted_at IS NULL `
	groupColumns = `g.id,g.name,g.revision,v.version,v.description,v.members,v.updated_by,v.updated_at`
)

func scanRunGroup(row rowScanner) (RunGroupRecord, error) {
	var g RunGroupRecord
	var members []byte
	var updated time.Time
	if err := row.Scan(&g.ID, &g.Name, &g.Revision, &g.Version, &g.Description, &members, &g.UpdatedBy, &updated); err != nil {
		return RunGroupRecord{}, err
	}
	g.UpdatedAt = wireTime(updated)
	if err := json.Unmarshal(members, &g.Members); err != nil {
		return RunGroupRecord{}, fmt.Errorf("读取运行组 %s 的成员: %w", g.ID, err)
	}
	return g, nil
}

// readRunGroup reads one version; an empty version is the current one.
func readRunGroup(ctx context.Context, q reader, id, version string) (RunGroupRecord, error) {
	return scanRunGroup(q.QueryRowContext(ctx, `SELECT `+groupColumns+groupSource+`
 WHERE g.id=$1 AND v.version=CASE WHEN $2='' THEN g.current_version ELSE $2 END`, id, version))
}

// saveRunGroup writes one version and makes it the current one.
func saveRunGroup(ctx context.Context, tx *sql.Tx, actor string, g RunGroupRecord) (RunGroupRecord, error) {
	members, err := json.Marshal(g.Members)
	if err != nil {
		return g, err
	}
	write := exactWriter{tx}
	if _, err := write.ExecContext(ctx, `INSERT INTO deploy_run_groups(id,name,current_version,revision) VALUES($1,$2,$3,$4)
 ON CONFLICT (id) DO UPDATE SET name=excluded.name,current_version=excluded.current_version,revision=excluded.revision`, g.ID, g.Name, g.Version, store.UID()); err != nil {
		return g, err
	}
	if _, err := write.ExecContext(ctx, `INSERT INTO deploy_run_group_versions(group_id,version,description,members,updated_by,updated_at) VALUES($1,$2,$3,$4,$5,now())
 ON CONFLICT (group_id,version) DO UPDATE SET description=excluded.description,members=excluded.members,updated_by=excluded.updated_by,updated_at=excluded.updated_at`,
		g.ID, g.Version, g.Description, string(members), actor); err != nil {
		return g, err
	}
	return readRunGroup(ctx, tx, g.ID, g.Version)
}

func (s *Service) handleListRunGroups(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, perm.LevelRead)
	if !ok {
		return
	}
	page, ok := listpage.Read(w, r)
	if !ok {
		return
	}
	tx, err := scope.snapshot(r.Context())
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	defer tx.Rollback()
	const match = `($1='' OR strpos(lower(g.name),lower($1))>0)`
	if err := tx.QueryRowContext(r.Context(), `SELECT count(*),count(*) FILTER (WHERE `+match+`) FROM deploy_run_groups g WHERE g.deleted_at IS NULL`, page.Query).Scan(&page.TabTotal, &page.Total); err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	rows, err := tx.QueryContext(r.Context(), `SELECT `+groupColumns+groupSource+`AND v.version=g.current_version WHERE `+match+` ORDER BY g.seq DESC LIMIT $2 OFFSET $3`,
		page.Query, page.PageSize, page.Offset())
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	defer rows.Close()
	items := make([]RunGroupRecord, 0, page.PageSize)
	for rows.Next() {
		g, err := scanRunGroup(rows)
		if err != nil {
			httpx.ReadError(w, r, err)
			return
		}
		items = append(items, g)
	}
	if err := rows.Err(); err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, DeployRunGroupList{Items: items, Metadata: page.Metadata})
}

// runGroup reads the version named in the query string.
func (s *Service) runGroup(w http.ResponseWriter, r *http.Request) (RunGroupRecord, bool) {
	scope, ok := s.open(w, r, perm.LevelRead)
	if !ok {
		return RunGroupRecord{}, false
	}
	g, err := readRunGroup(r.Context(), scope.db, r.PathValue("id"), r.URL.Query().Get("version"))
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 404, "找不到这个运行组或版本")
		return RunGroupRecord{}, false
	}
	if err != nil {
		httpx.ReadError(w, r, err)
		return RunGroupRecord{}, false
	}
	return g, true
}

func (s *Service) handleGetRunGroup(w http.ResponseWriter, r *http.Request) {
	if g, ok := s.runGroup(w, r); ok {
		httpx.WriteJSON(w, http.StatusOK, g)
	}
}

func (s *Service) handleCreateRunGroup(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	var in DeployRunGroupCreateRequest
	if !readBody(w, r, &in, false) {
		return
	}
	g := RunGroupRecord{ID: store.UID(), Version: "v1", Name: strings.TrimSpace(in.Name), Description: strings.TrimSpace(in.Description), Members: in.Members}
	if fields := ValidateRunGroup(g.Name, g.Members); len(fields) > 0 {
		httpx.FailFields(w, fields)
		return
	}
	tx := scope.begin(w, r, perm.PermDeployTemplateWrite, nil)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	scope.writeRunGroup(w, r, tx, g, "deploy.rungroup.create", http.StatusCreated)
}

// handleUpdateRunGroup overwrites the current version, or with POST saves a
// new version and makes it current.
func (s *Service) handleUpdateRunGroup(w http.ResponseWriter, r *http.Request) {
	branch := r.Method == http.MethodPost
	scope, ok := s.open(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	var in DeployRunGroupVersionCreateRequest
	if !readBody(w, r, &in, false) {
		return
	}
	var fields httpx.FieldErrors
	if strings.TrimSpace(in.ExpectedRevision) == "" {
		fields.Add("expectedRevision", "请先读取运行组，再带上修订保存")
	}
	if branch && !contract.ValidVersion(in.Version) {
		fields.Add("version", "版本号须为 1 至 64 个有效字符")
	}
	id := r.PathValue("id")
	g := RunGroupRecord{ID: id, Name: strings.TrimSpace(in.Name), Description: strings.TrimSpace(in.Description), Members: in.Members}
	if all := append(fields.List(), ValidateRunGroup(g.Name, g.Members)...); len(all) > 0 {
		httpx.FailFields(w, all)
		return
	}
	tx := scope.begin(w, r, perm.PermDeployTemplateWrite, nil)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	current, err := readRunGroup(r.Context(), tx, id, "")
	if err != nil {
		writeFailure(w, r, err)
		return
	}
	if in.ExpectedRevision != current.Revision {
		writeFailure(w, r, errRevision)
		return
	}
	if !branch {
		g.Version = current.Version
		scope.writeRunGroup(w, r, tx, g, "deploy.rungroup.update", http.StatusOK)
		return
	}
	g.Version = in.Version
	if _, err := readRunGroup(r.Context(), tx, id, in.Version); err == nil {
		httpx.Fail(w, 409, "该运行组版本号已存在，请使用新版本号")
		return
	} else if !errors.Is(err, sql.ErrNoRows) {
		httpx.InternalError(w, err)
		return
	}
	scope.writeRunGroup(w, r, tx, g, "deploy.rungroup.version", http.StatusCreated)
}

// writeRunGroup saves checked content. Each member keeps the template version
// that is current now unless it names one.
func (s envScope) writeRunGroup(w http.ResponseWriter, r *http.Request, tx *sql.Tx, g RunGroupRecord, action string, status int) {
	templates, ok := memberTemplates(w, r, tx, g.Members)
	if !ok {
		return
	}
	for i, t := range templates {
		g.Members[i].TemplateVersion = t.Version
	}
	saved, err := saveRunGroup(r.Context(), tx, s.actor.ID, g)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if s.commit(w, r, tx, action, saved.ID, map[string]any{"name": saved.Name, "version": saved.Version, "members": len(saved.Members)}) {
		httpx.WriteJSON(w, status, saved)
	}
}

// memberTemplates reads the template version of every member.
func memberTemplates(w http.ResponseWriter, r *http.Request, q reader, members []RunGroupMember) ([]TemplateRecord, bool) {
	var fields httpx.FieldErrors
	templates := make([]TemplateRecord, len(members))
	for i, m := range members {
		t, err := readTemplate(r.Context(), q, m.TemplateID, m.TemplateVersion, "")
		if errors.Is(err, sql.ErrNoRows) {
			var exists bool
			err = q.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM deploy_templates WHERE id=$1)`, m.TemplateID).Scan(&exists)
			if err == nil && exists {
				fields.Add(fmt.Sprintf("members[%d].templateVersion", i), "模板版本不存在，请重新选择")
			} else if err == nil {
				fields.Add(fmt.Sprintf("members[%d].templateId", i), "找不到当前环境中的模板，请重新选择")
			}
		}
		if err != nil {
			httpx.InternalError(w, err)
			return nil, false
		}
		templates[i] = t
	}
	if fields.Any() {
		httpx.FailFields(w, fields.List())
		return nil, false
	}
	return templates, true
}

func (s *Service) handleRunGroupVersions(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, perm.LevelRead)
	if !ok {
		return
	}
	tx, err := scope.snapshot(r.Context())
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	defer tx.Rollback()
	id := r.PathValue("id")
	current, err := readRunGroup(r.Context(), tx, id, "")
	if err != nil {
		writeFailure(w, r, err)
		return
	}
	rows, err := tx.QueryContext(r.Context(), `SELECT v.version,v.description,jsonb_array_length(v.members),v.updated_by,v.updated_at,
 (SELECT count(*) FROM deploy_stacks s WHERE s.run_group_id=v.group_id AND s.run_group_version=v.version)
 FROM deploy_run_group_versions v WHERE v.group_id=$1 ORDER BY v.seq DESC`, id)
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	defer rows.Close()
	out := RunGroupVersionList{RunGroupID: id, CurrentVersion: current.Version, Revision: current.Revision, Items: []RunGroupVersionRow{}}
	for rows.Next() {
		var v RunGroupVersionRow
		var updated time.Time
		if err := rows.Scan(&v.Version, &v.Description, &v.MemberCount, &v.UpdatedBy, &updated, &v.DeployCount); err != nil {
			httpx.ReadError(w, r, err)
			return
		}
		v.UpdatedAt, v.Current = wireTime(updated), v.Version == current.Version
		out.Items = append(out.Items, v)
	}
	if err := rows.Err(); err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// handleDeleteRunGroup hides the group with all its versions (D61). The rows
// stay with who removed it and when; stacks already started are not affected.
func (s *Service) handleDeleteRunGroup(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	tx := scope.begin(w, r, perm.PermDeployTemplateWrite, nil)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	id := r.PathValue("id")
	g, err := readRunGroup(r.Context(), tx, id, "")
	if err != nil {
		writeFailure(w, r, err)
		return
	}
	if revision := strings.TrimSpace(r.URL.Query().Get("revision")); revision != "" && revision != g.Revision {
		writeFailure(w, r, errRevision)
		return
	}
	if _, err := (exactWriter{tx}).ExecContext(r.Context(), `UPDATE deploy_run_groups SET deleted_by=$2,deleted_at=now() WHERE id=$1`, id, scope.actor.ID); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if scope.commit(w, r, tx, "deploy.rungroup.delete", id, map[string]any{"name": g.Name}) {
		httpx.WriteJSON(w, http.StatusOK, map[string]bool{"deleted": true})
	}
}

// handleExecuteRunGroup starts all member templates as one run.
func (s *Service) handleExecuteRunGroup(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	var in DeployRunGroupExecuteRequest
	if !readBody(w, r, &in, true) {
		return
	}
	ctx, id := r.Context(), r.PathValue("id")
	group, err := readRunGroup(ctx, scope.db, id, in.Version)
	if errors.Is(err, sql.ErrNoRows) && in.Version != "" {
		if _, err = readRunGroup(ctx, scope.db, id, ""); err == nil {
			httpx.FailField(w, "version", "运行组版本不存在，请重新选择")
			return
		}
	}
	if err != nil {
		writeFailure(w, r, err)
		return
	}
	templates, ok := memberTemplates(w, r, scope.db, group.Members)
	if !ok {
		return
	}
	plan := stackPlan{group: &group, templates: templates, members: group.Members}
	if runsOnHostsOrAPI(templates) {
		if err := httpx.RequireProductionConfirm(ctx, s.ControlDB, scope.env, in.ConfirmEnvironment); err != nil {
			httpx.RespondReleaseError(w, err)
			return
		}
		plan.confirm = &in.ConfirmEnvironment
	}
	availability, err := s.loadStepAvailability(ctx, scope.env, scope.db)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	var fields httpx.FieldErrors
	params := mergeRunGroupMemberParams(&fields, templates)
	builder := stepContext{ctx: ctx, db: scope.db, actor: scope.actor.ID, confirm: in.ConfirmEnvironment, apiParams: map[string]bool{},
		values: contract.ResolveStackParameters(&fields, params, in.Parameters), definitions: params}
	ends := map[string][]string{}
	for i, m := range group.Members {
		var before []string
		for j, dep := range m.DependsOn {
			steps, ok := ends[dep]
			if !ok {
				fields.Add(fmt.Sprintf("members[%d].dependsOn[%d]", i, j), "前置成员没有可执行步骤，请调整依赖")
				continue
			}
			before = append(before, steps...)
		}
		part, err := s.deploymentSpecs(r, builder, &fields, availability, templates[i], i+1, m.Key+":", before)
		if err != nil {
			repositoryStepError(w, err)
			return
		}
		if len(part) > 0 {
			// P-05: a dependent member waits for every open end of this one.
			ends[m.Key] = OpenEnds(part)
		}
		plan.steps = append(plan.steps, part...)
	}
	if fields.Any() {
		httpx.FailFields(w, fields.List())
		return
	}
	if len(plan.steps) == 0 {
		httpx.Fail(w, http.StatusUnprocessableEntity, "运行组未包含可执行步骤")
		return
	}
	plan.stack = StackRecord{StackInfo: StackInfo{Name: stackName(in.Name, group.Name), RunGroupID: id, RunGroupVersion: group.Version, RunGroupName: group.Name,
		ServiceName: strings.TrimSpace(in.ServiceName)}, Parameters: builder.stackParameters()}
	s.admitStack(w, r, scope, plan)
}

func runsOnHostsOrAPI(templates []TemplateRecord) bool {
	if includesAPI(templates) {
		return true
	}
	for _, t := range templates {
		for _, st := range t.Steps {
			if !st.Disable && hoststep.Fields(st.Type) != nil {
				return true
			}
		}
	}
	return false
}
