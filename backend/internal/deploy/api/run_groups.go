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

	"github.com/lib/pq"
	"hiops/internal/deploy/api/listpage"
	"hiops/internal/deploy/contract"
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
	ExpectedRevision string `json:"expectedRevision" label:"期望当前修订" required:"true" minLength:"1" desc:"读取运行组时返回的修订"`
	DeployRunGroupCreateRequest
}

// DeployRunGroupVersionCreateRequest is the request payload for POST /environments/{environment}/deploy/run-groups/{id}/versions.
// The new version becomes current; earlier versions stay readable and startable.
type DeployRunGroupVersionCreateRequest struct {
	Version string `json:"version" label:"新版本号" required:"true" minLength:"1" maxLength:"64"`
	DeployRunGroupUpdateRequest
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
	Items          []RunGroupVersionRow `json:"items"`
}

func scanGroup(row interface{ Scan(...any) error }) (RunGroupRecord, error) {
	var g RunGroupRecord
	var raw []byte
	var updated time.Time
	if err := row.Scan(&g.ID, &g.Name, &g.Revision, &g.Version, &g.Description, &raw, &g.UpdatedBy, &updated); err != nil {
		return RunGroupRecord{}, err
	}
	if err := json.Unmarshal(raw, &g.Members); err != nil {
		return RunGroupRecord{}, errHistory
	}
	g.UpdatedAt = updated.UTC().Format(time.RFC3339Nano)
	return g, nil
}

// 版本号留空时取当前版本。执行预检与详情使用同一查询。
func (s templateScope) group(ctx context.Context, q templateReader, id, version string) (RunGroupRecord, error) {
	return scanGroup(q.QueryRowContext(ctx, listpage.GroupSelect+` AND t.id=$2
 AND v.version=coalesce(nullif($3,''),t.current_version)`, s.app, id, version))
}

// 修订覆盖整个组。提交前只锁定归属行，不必再读取成员或历史。
func (s templateScope) lockGroup(ctx context.Context, tx *sql.Tx, id string) (RunGroupRecord, error) {
	g := RunGroupRecord{ID: id}
	err := tx.QueryRowContext(ctx, `SELECT name,current_version,revision FROM deploy_run_groups
 WHERE id=$1 AND app_id=$2 AND deleted_at IS NULL FOR UPDATE`, id, s.app).Scan(&g.Name, &g.Version, &g.Revision)
	return g, err
}

func (s *Service) handleListRunGroups(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envID := r.PathValue("environment")
	envDB, appID, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	page, ok := listpage.Read(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	tx, err := envDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		versionFailure(w, err)
		return
	}
	defer tx.Rollback()
	rows, err := page.GroupRows(ctx, tx, appID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	items := make([]RunGroupRecord, 0)
	for rows.Next() {
		rec, err := scanGroup(rows)
		if err != nil {
			versionFailure(w, err)
			return
		}
		items = append(items, rec)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if !page.Complete(len(items)) {
		versionFailure(w, errHistory)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, DeployRunGroupList{Items: items, Metadata: page.Metadata()})
}

func (s *Service) handleGetRunGroup(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	env := r.PathValue("environment")
	db, app, err := s.OpenEnvDB(r.Context(), env)
	if err != nil {
		versionFailure(w, err)
		return
	}
	rec, err := (templateScope{env, app}).group(r.Context(), db, r.PathValue("id"), r.URL.Query().Get("version"))
	if err != nil {
		versionFailure(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rec)
}

// 新建、覆盖当前版本和另存新版本共用同一次授权、成员锁定和审计。
func (s *Service) writeRunGroup(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var in DeployRunGroupVersionCreateRequest
	env, id := r.PathValue("environment"), r.PathValue("id")
	create := id == ""
	branch := !create && r.Method == http.MethodPost
	var body any = &in.DeployRunGroupUpdateRequest
	switch {
	case create:
		body = &in.DeployRunGroupCreateRequest
	case branch:
		body = &in
	}
	if !deploymentBody(w, r, body, false) {
		return
	}
	var fields httpx.FieldErrors
	if !create && strings.TrimSpace(in.ExpectedRevision) == "" {
		fields.Add("expectedRevision", "请先读取运行组，再带上修订保存")
	}
	if branch && !contract.ValidVersion(in.Version) {
		fields.Add("version", "版本号须为 1 至 64 个有效字符")
	}
	req := in.DeployRunGroupCreateRequest
	req.Name, req.Description = strings.TrimSpace(req.Name), strings.TrimSpace(req.Description)
	ValidateRunGroupCreate(&fields, req)
	if fields.Any() {
		httpx.FailFields(w, fields.List())
		return
	}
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
	ctx := r.Context()
	action, status, version := "deploy.rungroup.create", http.StatusCreated, "v1"
	if create {
		id = store.UID()
	} else {
		current, err := scope.lockGroup(ctx, tx, id)
		if err != nil {
			versionFailure(w, err)
			return
		}
		if current.Revision != in.ExpectedRevision {
			versionFailure(w, errRevision)
			return
		}
		if branch {
			action, version = "deploy.rungroup.version", in.Version
		} else {
			action, status, version = "deploy.rungroup.update", http.StatusOK, current.Version
		}
	}
	selected, ok := scope.members(w, r, tx, req.Members, true)
	if !ok {
		return
	}
	for i, tpl := range selected {
		req.Members[i].TemplateVersion = tpl.Version
	}
	members, err := json.Marshal(req.Members)
	if err != nil {
		versionFailure(w, err)
		return
	}
	writer := versionWriter{tx}
	if create {
		_, err = writer.ExecContext(ctx, `INSERT INTO deploy_run_groups(id,app_id,name,current_version) VALUES($1,$2,$3,$4)`, id, app, req.Name, version)
	} else {
		_, err = writer.ExecContext(ctx, `UPDATE deploy_run_groups SET name=$2,current_version=$3,revision=DEFAULT WHERE id=$1`, id, req.Name, version)
	}
	if err != nil {
		versionFailure(w, err)
		return
	}
	query := `INSERT INTO deploy_run_group_versions(group_id,version,description,members,updated_by) VALUES($1,$2,$3,$4,$5)`
	if !create && !branch {
		query = `UPDATE deploy_run_group_versions SET description=$3,members=$4,updated_by=$5,updated_at=DEFAULT WHERE group_id=$1 AND version=$2`
	}
	if _, err = writer.ExecContext(ctx, query, id, version, req.Description, members, actor.ID); err != nil {
		var duplicate *pq.Error
		if branch && errors.As(err, &duplicate) && duplicate.Code == "23505" {
			httpx.Fail(w, 409, "该运行组版本号已存在，请使用新版本号")
			return
		}
		versionFailure(w, err)
		return
	}
	saved, err := scope.group(ctx, tx, id, "")
	if err != nil {
		versionFailure(w, err)
		return
	}
	if scope.commit(w, r, tx, actor, action, id, map[string]any{"name": saved.Name, "version": saved.Version, "members": len(saved.Members)}) {
		httpx.WriteJSON(w, status, saved)
	}
}

// 只读取版本摘要。一次查询内按实际启动的运行组版本汇总部署次数。
func (s *Service) handleRunGroupVersions(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	env, id := r.PathValue("environment"), r.PathValue("id")
	db, app, err := s.OpenEnvDB(r.Context(), env)
	if err != nil {
		versionFailure(w, err)
		return
	}
	rows, err := db.QueryContext(r.Context(), `SELECT t.current_version,t.revision,v.version,v.description,
 jsonb_array_length(v.members),v.updated_at,v.updated_by,coalesce(usage.n,0)
 FROM deploy_run_groups t JOIN deploy_run_group_versions v ON v.group_id=t.id
 LEFT JOIN (
   SELECT payload->>'runGroupVersion' AS version,count(*) AS n FROM deploy_stacks
   WHERE family='dp_stack_v1' AND payload->>'runGroupId'=$1 AND payload->>'appId'=$2 GROUP BY 1
 ) usage ON usage.version=v.version
 WHERE t.id=$1 AND t.app_id=$2 AND t.deleted_at IS NULL ORDER BY v.seq DESC`, id, app)
	if err != nil {
		versionFailure(w, err)
		return
	}
	defer rows.Close()
	list := RunGroupVersionList{RunGroupID: id}
	for rows.Next() {
		var item RunGroupVersionRow
		var updated time.Time
		if err := rows.Scan(&list.CurrentVersion, &list.Revision, &item.Version, &item.Description, &item.MemberCount, &updated, &item.UpdatedBy, &item.DeployCount); err != nil {
			versionFailure(w, err)
			return
		}
		item.Current = item.Version == list.CurrentVersion
		item.UpdatedAt = updated.UTC().Format(time.RFC3339Nano)
		list.Items = append(list.Items, item)
	}
	if err := rows.Err(); err != nil {
		versionFailure(w, err)
		return
	}
	if len(list.Items) == 0 {
		versionFailure(w, sql.ErrNoRows)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, list)
}

// 删除时保留所有版本和原有堆栈。列表、启动和模板引用均只看未删除的组。
func (s *Service) handleDeleteRunGroup(w http.ResponseWriter, r *http.Request) {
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
	tx := scope.begin(w, r, db, actor, perm.PermDeployTemplateWrite, nil)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	doc, err := scope.lockGroup(r.Context(), tx, id)
	if err != nil {
		versionFailure(w, err)
		return
	}
	if revision := strings.TrimSpace(r.URL.Query().Get("revision")); revision != "" && revision != doc.Revision {
		versionFailure(w, errRevision)
		return
	}
	var count int
	err = tx.QueryRowContext(r.Context(), `UPDATE deploy_run_groups SET deleted_by=$2,deleted_at=clock_timestamp(),revision=DEFAULT WHERE id=$1
 RETURNING (SELECT count(*) FROM deploy_run_group_versions WHERE group_id=$1)`, id, actor.ID).Scan(&count)
	if err != nil {
		versionFailure(w, err)
		return
	}
	if scope.commit(w, r, tx, actor, "deploy.rungroup.delete", id, map[string]any{"name": doc.Name, "versions": count}) {
		httpx.WriteJSON(w, http.StatusOK, map[string]bool{"deleted": true})
	}
}

// RunGroupMemberKey 为图、依赖校验和执行共用同一个成员标识。
func RunGroupMemberKey(member RunGroupMember, index int) string {
	if member.Key == "" {
		return fmt.Sprintf("m%d", index+1)
	}
	return member.Key
}

// ValidateRunGroupCreate validates a run-group creation payload (name and
// members) into G05 field errors without mutating rg.
func ValidateRunGroupCreate(fields *httpx.FieldErrors, rg DeployRunGroupCreateRequest) {
	if fields == nil {
		return
	}
	if strings.TrimSpace(rg.Name) == "" {
		fields.Add("name", "请填写运行组名称")
	}
	ValidateRunGroupMembers(fields, rg.Members)
}

// ValidateRunGroupMembers validates run-group member keys, template references,
// and member dependency DAG constraints into G05 field errors.
//
// Rules match handleExecuteRunGroup's single-pass memberLastStep DAG projection:
//   - Empty member.Key stays compatible via its 1-based execution alias mN
//     without rewriting input records.
//   - Member keys must not be blank whitespace, have surrounding spaces or
//     control characters, contain ":" (which collides with the "mk:step"
//     composite step-key prefix), or duplicate another member's effective key
//     (including explicit "mN" colliding with an empty-key alias).
//   - Dependencies must be non-blank, clean, colon-free, non-duplicate, not
//     self-referencing, point to a unique existing member, form no cycle, and
//     reference an earlier member (index < current) so execution never silently
//     drops backward or missing references.
func ValidateRunGroupMembers(fields *httpx.FieldErrors, members []RunGroupMember) {
	if fields == nil {
		return
	}
	if len(members) == 0 {
		fields.Add("members", "运行组至少需要一个模板成员")
		return
	}

	n := len(members)
	effKeys := make([]string, n)
	validKey := make([]bool, n)
	firstIdx := make(map[string]int, n)
	keyCount := make(map[string]int, n)
	hadEmptyAlias := make(map[string]bool, n)

	// Pass 1: validate templateId and member key syntax/uniqueness (including mN alias).
	for i, mem := range members {
		if strings.TrimSpace(mem.TemplateID) == "" {
			fields.Add(fmt.Sprintf("members[%d].templateId", i), "请选择成员模板")
		}
		keyField := fmt.Sprintf("members[%d].key", i)
		rawKey := mem.Key
		if rawKey != "" {
			if strings.TrimSpace(rawKey) == "" {
				fields.Add(keyField, "成员标识不能仅包含空白字符")
				continue
			}
			if rawKey != strings.TrimSpace(rawKey) || strings.ContainsAny(rawKey, "\r\n\t\x00") {
				fields.Add(keyField, "成员标识不能包含首尾空格或控制字符")
				continue
			}
			if strings.Contains(rawKey, ":") {
				fields.Add(keyField, "成员标识不能包含冒号（:），避免与组合步骤键前缀冲突")
				continue
			}
		}
		eff := RunGroupMemberKey(mem, i)
		effKeys[i] = eff
		validKey[i] = true
		if prevCount := keyCount[eff]; prevCount == 0 {
			firstIdx[eff] = i
			hadEmptyAlias[eff] = rawKey == ""
		} else if rawKey == "" || hadEmptyAlias[eff] {
			fields.Add(keyField, "成员标识与空键默认执行标识冲突")
		} else {
			fields.Add(keyField, "成员标识不能重复")
		}
		keyCount[eff]++
	}

	// Build directed dependency adjacency list over uniquely identified targets
	// so cycle detection distinguishes true cycles from non-cyclic post-order refs.
	adj := make([][]int, n)
	for i, mem := range members {
		seen := make(map[string]bool, len(mem.DependsOn))
		for _, dep := range mem.DependsOn {
			if dep == "" || strings.TrimSpace(dep) == "" || dep != strings.TrimSpace(dep) ||
				strings.ContainsAny(dep, "\r\n\t\x00") || strings.Contains(dep, ":") {
				continue
			}
			if seen[dep] {
				continue
			}
			seen[dep] = true
			if validKey[i] && dep == effKeys[i] {
				continue
			}
			targetIdx, exists := firstIdx[dep]
			if !exists || keyCount[dep] != 1 {
				continue
			}
			adj[i] = append(adj[i], targetIdx)
		}
	}

	// Pass 2: emit precise G05 field errors for each invalid dependsOn entry.
	for i, mem := range members {
		seen := make(map[string]bool, len(mem.DependsOn))
		for j, dep := range mem.DependsOn {
			depField := fmt.Sprintf("members[%d].dependsOn[%d]", i, j)
			if dep == "" || strings.TrimSpace(dep) == "" {
				fields.Add(depField, "成员依赖标识不能为空")
				continue
			}
			if dep != strings.TrimSpace(dep) || strings.ContainsAny(dep, "\r\n\t\x00") {
				fields.Add(depField, "成员依赖标识不能包含首尾空格或控制字符")
				continue
			}
			if strings.Contains(dep, ":") {
				fields.Add(depField, "成员依赖标识不能包含冒号（:）")
				continue
			}
			if seen[dep] {
				fields.Add(depField, "不能重复依赖同一成员")
				continue
			}
			seen[dep] = true

			if validKey[i] && dep == effKeys[i] {
				fields.Add(depField, "成员不能依赖自身")
				continue
			}
			targetIdx, exists := firstIdx[dep]
			if !exists {
				fields.Add(depField, "引用的成员标识不存在")
				continue
			}
			if keyCount[dep] > 1 {
				fields.Add(depField, "引用的成员标识存在重复，无法唯一确定前置依赖")
				continue
			}
			if canReachRunGroupMember(adj, targetIdx, i) {
				fields.Add(depField, "成员依赖存在循环引用")
				continue
			}
			if targetIdx > i {
				fields.Add(depField, "成员依赖不能引用后置成员，请将前置成员排在当前成员之前")
				continue
			}
		}
	}
}

// ValidateRunGroupCompositeStepKeys verifies that enabled steps across
// different run-group members never collide on composite "mk:step" execution
// step keys. Single-member duplicate step keys remain handled by checkStepKeys.
// It is a no-op when len(memberTemplates) != len(members) and never mutates
// its inputs.
func ValidateRunGroupCompositeStepKeys(fields *httpx.FieldErrors, members []RunGroupMember, memberTemplates []TemplateRecord) {
	if fields == nil || len(memberTemplates) != len(members) {
		return
	}
	compositeOwner := make(map[string]int)
	for mi, mem := range members {
		mk := RunGroupMemberKey(mem, mi)
		tpl := memberTemplates[mi]
		for si, st := range tpl.Steps {
			if st.Disable {
				continue
			}
			composite := mk + ":" + stepKey(st, si)
			if owner, exists := compositeOwner[composite]; !exists {
				compositeOwner[composite] = mi
			} else if owner != mi {
				fields.Add(fmt.Sprintf("members[%d].steps[%d].key", mi, si), "组合步骤键与其他成员冲突，请调整成员标识或步骤标识")
			}
		}
	}
}

func canReachRunGroupMember(adj [][]int, from, target int) bool {
	if from == target {
		return true
	}
	visited := make([]bool, len(adj))
	visited[from] = true
	queue := []int{from}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, next := range adj[cur] {
			if next == target {
				return true
			}
			if !visited[next] {
				visited[next] = true
				queue = append(queue, next)
			}
		}
	}
	return false
}
