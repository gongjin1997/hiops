package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

const runGroupBase = "/environments/{project}/deploy/run-groups/{id}"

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

// DeployRunGroupUpdateRequest is the request payload for PUT /environments/{project}/deploy/run-groups/{id}.
// It overwrites the current version; the name belongs to the whole group.
type DeployRunGroupUpdateRequest struct {
	ExpectedRevision string           `json:"expectedRevision" label:"期望当前修订" required:"true" minLength:"1" desc:"读取运行组时返回的修订"`
	Name             string           `json:"name" label:"运行组名称" required:"true" minLength:"1"`
	Description      string           `json:"description,omitempty" label:"版本说明"`
	Members          []RunGroupMember `json:"members" label:"模板成员列表" required:"true"`
}

// DeployRunGroupVersionCreateRequest is the request payload for POST /environments/{project}/deploy/run-groups/{id}/versions.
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
	Items          []RunGroupVersionRow `json:"items"`
}

// runGroupVersion is one saved version. The current version is mirrored in
// the record's top-level fields, which list, graph and execute read.
type runGroupVersion struct {
	Version     string           `json:"version"`
	Description string           `json:"description,omitempty"`
	Members     []RunGroupMember `json:"members"`
	UpdatedAt   string           `json:"updatedAt,omitempty"`
	UpdatedBy   string           `json:"updatedBy,omitempty"`
}

type runGroupDoc struct {
	RunGroupRecord
	Versions []runGroupVersion `json:"versions,omitempty"`
}

// groupDoc reads a run group with its versions. The revision is a digest of
// the stored payload, so any write changes it.
func (s templateScope) groupDoc(ctx context.Context, q componentReader, id string, lock bool) (runGroupDoc, []byte, error) {
	_, raw, err := s.group(ctx, q, id, lock)
	if err != nil {
		return runGroupDoc{}, nil, err
	}
	var doc runGroupDoc
	if json.Unmarshal(raw, &doc) != nil {
		return doc, nil, errHistory
	}
	doc.ID, doc.Revision = id, store.TokenDigest(string(raw))
	return doc, raw, nil
}

// history lists every version, oldest first. Run groups saved before
// versions existed could not be edited, so their content is one version.
func (d runGroupDoc) history() []runGroupVersion {
	if len(d.Versions) > 0 {
		return d.Versions
	}
	v := d.Version
	if v == "" {
		v = "v1"
	}
	return []runGroupVersion{{Version: v, Description: d.Description, Members: d.Members, UpdatedAt: d.UpdatedAt, UpdatedBy: d.UpdatedBy}}
}

func (d runGroupDoc) current() string {
	if d.Version != "" {
		return d.Version
	}
	h := d.history()
	return h[len(h)-1].Version
}

// at returns one version as a record; an empty version selects the current one.
func (d runGroupDoc) at(version string) (RunGroupRecord, bool) {
	if version == "" {
		version = d.current()
	}
	for _, v := range d.history() {
		if v.Version == version {
			return RunGroupRecord{ID: d.ID, Name: d.Name, Description: v.Description, Members: v.Members, UpdatedAt: v.UpdatedAt,
				UpdatedBy: v.UpdatedBy, Version: v.Version, Revision: d.Revision}, true
		}
	}
	return RunGroupRecord{}, false
}

// saveGroup writes the group back. Unknown stored keys and exact numbers
// stay as they were; the top-level fields mirror the current version.
func (s templateScope) saveGroup(ctx context.Context, tx *sql.Tx, id string, raw []byte, name string, current runGroupVersion, versions []runGroupVersion) (RunGroupRecord, error) {
	d, err := parseDoc(raw)
	if err != nil {
		return RunGroupRecord{}, err
	}
	d["name"], d["description"], d["members"], d["version"] = name, current.Description, current.Members, current.Version
	d["updatedAt"], d["updatedBy"], d["versions"] = current.UpdatedAt, current.UpdatedBy, versions
	delete(d, "revision")
	payload, err := json.Marshal(d)
	if err != nil {
		return RunGroupRecord{}, err
	}
	if _, err := (versionWriter{tx}).ExecContext(ctx, `UPDATE deploy_run_groups SET payload=$2 WHERE family='dp_appgroup_t' AND id=$1`, id, payload); err != nil {
		return RunGroupRecord{}, err
	}
	revision, err := storedRevision(ctx, tx, id)
	if err != nil {
		return RunGroupRecord{}, err
	}
	return RunGroupRecord{ID: id, Name: name, Description: current.Description, Members: current.Members, UpdatedAt: current.UpdatedAt,
		UpdatedBy: current.UpdatedBy, Version: current.Version, Revision: revision}, nil
}

// storedRevision reads the payload back as stored, so the revision matches
// what later reads compute from the normalized JSON.
func storedRevision(ctx context.Context, tx *sql.Tx, id string) (string, error) {
	var stored []byte
	if err := tx.QueryRowContext(ctx, `SELECT payload FROM deploy_run_groups WHERE family='dp_appgroup_t' AND id=$1`, id).Scan(&stored); err != nil {
		return "", err
	}
	return store.TokenDigest(string(stored)), nil
}

func (s *Service) handleGetRunGroup(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	env := r.PathValue("project")
	db, app, err := s.OpenEnvDB(r.Context(), env)
	if err != nil {
		versionFailure(w, err)
		return
	}
	doc, _, err := (templateScope{env, app}).groupDoc(r.Context(), db, r.PathValue("id"), false)
	if err != nil {
		versionFailure(w, err)
		return
	}
	rec, ok := doc.at(r.URL.Query().Get("version"))
	if !ok {
		httpx.Fail(w, 404, "运行组没有这个版本")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rec)
}

func (s *Service) handleUpdateRunGroup(w http.ResponseWriter, r *http.Request) {
	s.writeRunGroup(w, r, false)
}

func (s *Service) handleCreateRunGroupVersion(w http.ResponseWriter, r *http.Request) {
	s.writeRunGroup(w, r, true)
}

// writeRunGroup overwrites the current version, or with branch saves a new
// version and makes it current. Member template versions are pinned on save,
// as on create.
func (s *Service) writeRunGroup(w http.ResponseWriter, r *http.Request, branch bool) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var in DeployRunGroupVersionCreateRequest
	if !deploymentBody(w, r, &in, false) {
		return
	}
	var fields httpx.FieldErrors
	if strings.TrimSpace(in.ExpectedRevision) == "" {
		fields.Add("expectedRevision", "请先读取运行组，再带上修订保存")
	}
	if branch && !validVersion(in.Version) {
		fields.Add("version", "版本号须为 1 至 64 个有效字符")
	}
	req := RunGroupRecord{Name: strings.TrimSpace(in.Name), Description: strings.TrimSpace(in.Description), Members: in.Members}
	ValidateRunGroupCreate(&fields, req)
	if fields.Any() {
		httpx.FailFields(w, fields.List())
		return
	}
	env, id := r.PathValue("project"), r.PathValue("id")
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
	doc, raw, err := scope.groupDoc(r.Context(), tx, id, true)
	if err != nil {
		versionFailure(w, err)
		return
	}
	if in.ExpectedRevision != doc.Revision {
		versionFailure(w, errRevision)
		return
	}
	history, current := doc.history(), doc.current()
	if branch && slices.ContainsFunc(history, func(v runGroupVersion) bool { return v.Version == in.Version }) {
		httpx.Fail(w, 409, "该运行组版本号已存在，请使用新版本号")
		return
	}
	selected, ok := scope.members(w, r, tx, req.Members, true)
	if !ok {
		return
	}
	for i, tpl := range selected {
		req.Members[i].TemplateVersion = tpl.Version
	}
	next := runGroupVersion{Version: current, Description: req.Description, Members: req.Members,
		UpdatedAt: time.Now().UTC().Format(time.RFC3339), UpdatedBy: actor.ID}
	action, status := "deploy.rungroup.update", http.StatusOK
	if branch {
		next.Version, action, status = in.Version, "deploy.rungroup.version", http.StatusCreated
		history = append(history, next)
	} else {
		for i := range history {
			if history[i].Version == current {
				history[i] = next
			}
		}
	}
	saved, err := scope.saveGroup(r.Context(), tx, id, raw, req.Name, next, history)
	if err != nil {
		versionFailure(w, err)
		return
	}
	if scope.commit(w, r, tx, actor, action, id, map[string]any{"name": saved.Name, "version": saved.Version, "members": len(saved.Members)}) {
		httpx.WriteJSON(w, status, saved)
	}
}

// handleRunGroupVersions counts stacks per version. Stacks started before
// run groups had versions carry no version, and the group then had exactly
// one, so they count toward the first version.
func (s *Service) handleRunGroupVersions(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	env, id := r.PathValue("project"), r.PathValue("id")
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
	doc, _, err := (templateScope{env, app}).groupDoc(r.Context(), tx, id, false)
	if err != nil {
		versionFailure(w, err)
		return
	}
	history := doc.history()
	counts := map[string]int64{}
	rows, err := tx.QueryContext(r.Context(), `SELECT coalesce(payload->>'runGroupVersion',''),count(*) FROM deploy_stacks
 WHERE family='dp_stack_v1' AND payload->>'runGroupId'=$1 AND coalesce(payload->>'appId','') IN ('',$2) GROUP BY 1`, id, app)
	if err != nil {
		versionFailure(w, err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var version string
		var n int64
		if err := rows.Scan(&version, &n); err != nil {
			versionFailure(w, err)
			return
		}
		if version == "" {
			version = history[0].Version
		}
		counts[version] += n
	}
	if err := rows.Err(); err != nil {
		versionFailure(w, err)
		return
	}
	current := doc.current()
	items := make([]RunGroupVersionRow, 0, len(history))
	for _, v := range slices.Backward(history) {
		items = append(items, RunGroupVersionRow{Version: v.Version, Description: v.Description, MemberCount: len(v.Members),
			DeployCount: counts[v.Version], UpdatedBy: v.UpdatedBy, UpdatedAt: v.UpdatedAt, Current: v.Version == current})
	}
	httpx.WriteJSON(w, http.StatusOK, RunGroupVersionList{RunGroupID: id, CurrentVersion: current, Revision: doc.Revision, Items: items})
}

// handleDeleteRunGroup marks the group, with all its versions, deleted (D61).
// The row stays under the deleted family with who removed it when; lists,
// starts and template-version references read dp_appgroup_t only. Stacks keep
// their own member snapshot, so stacks already started are not affected.
func (s *Service) handleDeleteRunGroup(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	env, id := r.PathValue("project"), r.PathValue("id")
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
	doc, _, err := scope.groupDoc(r.Context(), tx, id, true)
	if err != nil {
		versionFailure(w, err)
		return
	}
	if revision := strings.TrimSpace(r.URL.Query().Get("revision")); revision != "" && revision != doc.Revision {
		versionFailure(w, errRevision)
		return
	}
	mark, err := contract.DeletedMark(actor.ID, time.Now())
	if err != nil {
		versionFailure(w, err)
		return
	}
	if _, err := (versionWriter{tx}).ExecContext(r.Context(), `UPDATE deploy_run_groups SET family=$2, payload=payload||$3::jsonb WHERE family='dp_appgroup_t' AND id=$1`,
		id, contract.DeletedRunGroupFamily, string(mark)); err != nil {
		versionFailure(w, err)
		return
	}
	if scope.commit(w, r, tx, actor, "deploy.rungroup.delete", id, map[string]any{"name": doc.Name, "versions": len(doc.history())}) {
		httpx.WriteJSON(w, http.StatusOK, map[string]bool{"deleted": true})
	}
}

// RunGroupMemberKey returns the effective execution key for member at index
// without mutating member. Empty keys keep the historical execution alias mN
// (1-based) used by handleExecuteRunGroup.
func RunGroupMemberKey(member RunGroupMember, index int) string {
	if member.Key == "" {
		return fmt.Sprintf("m%d", index+1)
	}
	return member.Key
}

// ValidateRunGroupCreate validates a run-group creation payload (name and
// members) into G05 field errors without mutating rg.
func ValidateRunGroupCreate(fields *httpx.FieldErrors, rg RunGroupRecord) {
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

// ValidateRunGroupExecution runs both ValidateRunGroupMembers and
// ValidateRunGroupCompositeStepKeys without mutating members or templates.
func ValidateRunGroupExecution(fields *httpx.FieldErrors, members []RunGroupMember, memberTemplates []TemplateRecord) {
	if fields == nil {
		return
	}
	ValidateRunGroupMembers(fields, members)
	ValidateRunGroupCompositeStepKeys(fields, members, memberTemplates)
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
