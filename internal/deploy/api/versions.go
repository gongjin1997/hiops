package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"hiops/internal/audit"
	"hiops/internal/deploy/api/listpage"
	"hiops/internal/deploy/api/stackparams"
	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/iam/token"
	"hiops/internal/store"
)

// Keep unknown legacy fields and exact JSON numbers when editing a sibling.
// Only the normalized TemplateRecord is a public representation.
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

func (d templateDoc) product() bool {
	return d["readOnly"] == true || d.text("sourceVersionId") != ""
}

type templateScope struct{ env, app string }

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

type templateSnapshot struct {
	TemplateRecord
	doc templateDoc
}
type templateHistory struct {
	parent    templateDoc
	current   string
	versions  map[string]templateSnapshot
	order     []string
	archived  map[string]any
	original  map[string]templateDoc
	hasBridge bool
}

// Include version identity even when cloning identical contents. The legacy
// bridge omits deployNum and sometimes adds share. Neither is editable content.
func (s templateScope) snapshot(id string, d, parent templateDoc) (templateSnapshot, error) {
	if d == nil || !s.owns(d) || !d.matches(id, "amId", "templateId", "id") {
		return templateSnapshot{}, errScope
	}
	for _, doc := range []templateDoc{d, parent} {
		if v, ok := doc["readOnly"]; ok && v != true && v != false {
			return templateSnapshot{}, errHistory
		}
		if _, ok := doc["sourceVersionId"].(string); !ok && doc["sourceVersionId"] != nil {
			return templateSnapshot{}, errHistory
		}
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return templateSnapshot{}, err
	}
	tpl := decodeTemplatePayload(id, raw)
	if tpl.Name == "" {
		tpl.Name = parent.text("amName", "name")
	}
	if tpl.Version == "" {
		tpl.Version = "v1"
	}
	if !d.matches(tpl.Version, "version", "amVersion") {
		return templateSnapshot{}, errHistory
	}
	if tpl.CreatedBy == "" {
		tpl.CreatedBy = d.text("createBy")
	}
	if tpl.UpdatedAt == "" {
		tpl.UpdatedAt = d.text("lasteUpadteDate", "lastUpdateDate", "createDate")
	}
	if tpl.SourceVersionID == "" {
		tpl.SourceVersionID = parent.text("sourceVersionId")
	}
	tpl.ReadOnly = tpl.ReadOnly || tpl.SourceVersionID != "" || d.product() || parent.product()
	if tpl.SourceVersionID != "" {
		projectVersionTemplate(&tpl)
	}
	identity, err := json.Marshal([]any{s.env, s.app, id, tpl.Version, tpl.Name, tpl.Description, tpl.ReadOnly, tpl.SourceVersionID,
		d["appId"], d["amType"], d["steps"], d["parameters"], d["declaredVars"], d["stepParams"]})
	if err != nil {
		return templateSnapshot{}, err
	}
	tpl.Revision = store.TokenDigest(string(identity))
	return templateSnapshot{tpl, d}, nil
}

// The two reads share a PostgreSQL statement snapshot. The current bridge
// wins for default reads, including pre-existing V1-only edits. A table-only
// model must identify its latest version, never silently pick an arbitrary row.
func (s templateScope) history(ctx context.Context, q componentReader, id string, lock bool) (*templateHistory, error) {
	suffix := ""
	if lock {
		suffix = " FOR UPDATE"
	}
	var parent, bridge []byte
	err := q.QueryRowContext(ctx, `SELECT (SELECT payload FROM deploy_template_versions WHERE id=$1`+suffix+`),
 (SELECT payload FROM deploy_templates WHERE family='dp_appmodel_t' AND id=$1`+suffix+`)`, id).Scan(&parent, &bridge)
	if err != nil {
		return nil, err
	}
	return s.readHistory(id, parent, bridge)
}

func (s templateScope) readHistory(id string, parent, bridge []byte) (*templateHistory, error) {
	h := &templateHistory{parent: templateDoc{}, versions: map[string]templateSnapshot{}, archived: map[string]any{}}
	if len(parent) > 0 {
		h.original = map[string]templateDoc{}
		p, err := parseDoc(parent)
		if err != nil {
			return nil, err
		}
		if !s.owns(p) || !p.matches(id, "id", "templateId", "amId") {
			return nil, errScope
		}
		h.parent = p
		if saved, ok := p["v1Revisions"]; ok {
			h.archived, ok = saved.(map[string]any)
			if !ok {
				return nil, errHistory
			}
		}
		versions, ok := p["versions"].([]any)
		if !ok {
			return nil, errHistory
		}
		for _, v := range versions {
			doc, ok := v.(map[string]any)
			if !ok || templateDoc(doc).text("amVersion", "version") == "" {
				return nil, errHistory
			}
			snap, err := s.snapshot(id, doc, p)
			if err != nil {
				return nil, err
			}
			if _, duplicate := h.versions[snap.Version]; duplicate {
				return nil, errHistory
			}
			h.original[snap.Version] = doc
			h.versions[snap.Version] = snap
			h.order = append(h.order, snap.Version)
		}
		h.current = p.text("latestVersion")
		if h.current == "" && len(h.order) == 1 {
			h.current = h.order[0]
		}
	}
	if len(bridge) > 0 {
		h.hasBridge = true
		d, err := parseDoc(bridge)
		if err != nil {
			return nil, err
		}
		version := d.text("version", "amVersion")
		if version == "" {
			version = "v1"
		}
		prev, found := h.versions[version]
		if found {
			// Keep the old counter on the history row even if its bridge has no counter.
			if n, ok := prev.doc["deployNum"]; ok {
				d["deployNum"] = n
			}
			if prev.ReadOnly {
				d["readOnly"] = true
				d["sourceVersionId"] = prev.SourceVersionID
			}
		} else {
			h.order = append(h.order, version)
		}
		snap, err := s.snapshot(id, d, h.parent)
		if err != nil {
			return nil, err
		}
		if found {
			if snap.Revision != prev.Revision {
				h.archived[prev.Revision] = prev.doc
				delete(h.original, version)
			} else {
				// A legacy bridge may omit version-specific extension fields.
				merged := maps.Clone(prev.doc)
				maps.Copy(merged, d)
				snap.doc = merged
			}
		}
		h.versions[version] = snap
		h.current = version
	}
	if len(parent) == 0 && len(bridge) == 0 {
		return nil, sql.ErrNoRows
	}
	if _, ok := h.versions[h.current]; !ok {
		return nil, errHistory
	}
	return h, nil
}

// Use the ordinary template reader for ownership, current-bridge precedence
// and historical versions. Only the reduced headers from the reference query
// carry this computed boolean. Archived revisions are not selectable versions.
func visibleScriptVersions(env, app, id string, parent, bridge []byte) []listpage.ScriptTemplateReference {
	if strings.TrimSpace(id) == "" {
		return nil
	}
	h, err := (templateScope{env, app}).readHistory(id, parent, bridge)
	if err != nil {
		return nil
	}
	slices.Sort(h.order)
	out := make([]listpage.ScriptTemplateReference, 0, len(h.order))
	for _, v := range h.order {
		snap := h.versions[v]
		if !validVersion(v) {
			continue
		}
		item := listpage.ScriptTemplateReference{TemplateID: id, TemplateName: snap.Name, TemplateVersion: v}
		if snap.doc["directScriptStep"] == true {
			item.Kinds = []string{"step"}
		}
		out = append(out, item)
	}
	return out
}

func (h *templateHistory) selectVersion(v string) (templateSnapshot, error) {
	if v == "" {
		v = h.current
	}
	if x, ok := h.versions[v]; ok {
		return x, nil
	}
	return templateSnapshot{}, sql.ErrNoRows
}

func (s templateScope) requested(r *http.Request, h *templateHistory) (templateSnapshot, error) {
	query := r.URL.Query()
	v := r.PathValue("version")
	if query.Has("version") {
		if len(query["version"]) != 1 || query.Get("version") == "" || v != "" && v != query.Get("version") {
			return templateSnapshot{}, sql.ErrNoRows
		}
		v = query.Get("version")
	}
	x, err := h.selectVersion(v)
	if !query.Has("revision") || (err != nil && v == "") {
		return x, err
	}
	rev := query.Get("revision")
	if len(query["revision"]) != 1 || rev == "" {
		return templateSnapshot{}, sql.ErrNoRows
	}
	if err == nil && x.Revision == rev {
		return x, nil
	}
	// A deleted version is archived, so stacks created from it still open.
	if v == "" {
		v = x.Version
	}
	doc, ok := h.archived[rev].(map[string]any)
	if !ok {
		return templateSnapshot{}, sql.ErrNoRows
	}
	old, err := s.snapshot(r.PathValue("id"), doc, h.parent)
	if err != nil {
		return templateSnapshot{}, err
	}
	if old.Version != v || old.Revision != rev {
		return templateSnapshot{}, sql.ErrNoRows
	}
	return old, nil
}

// pinned finds the revision a stack was created from: the version as saved
// now, or the copy archived when that version was overwritten or deleted.
func (s templateScope) pinned(h *templateHistory, id, version, revision string) (templateSnapshot, bool) {
	if x, err := h.selectVersion(version); err == nil && x.Revision == revision {
		return x, true
	}
	doc, ok := h.archived[revision].(map[string]any)
	if !ok {
		return templateSnapshot{}, false
	}
	x, err := s.snapshot(id, doc, h.parent)
	return x, err == nil && x.Version == version && x.Revision == revision
}

func (s *Service) readTemplate(w http.ResponseWriter, r *http.Request) (TemplateRecord, bool) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return TemplateRecord{}, false
	}
	env := r.PathValue("project")
	db, app, err := s.OpenEnvDB(r.Context(), env)
	if err != nil {
		versionFailure(w, err)
		return TemplateRecord{}, false
	}
	scope := templateScope{env, app}
	h, err := scope.history(r.Context(), db, r.PathValue("id"), false)
	if err != nil {
		versionFailure(w, err)
		return TemplateRecord{}, false
	}
	snap, err := scope.requested(r, h)
	if err != nil {
		versionFailure(w, err)
		return TemplateRecord{}, false
	}
	return snap.TemplateRecord, true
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

// Count an explicitly bound V1 stack once per version. Old deployment jobs
// already contributed to deployNum. Unversioned old stacks are not evidence.
func (s templateScope) versionUsage(ctx context.Context, tx *sql.Tx, id, current string) (map[string]int64, map[string][]groupReference, error) {
	counts := map[string]int64{}
	groups := map[string][]groupReference{}
	rows, err := tx.QueryContext(ctx, `SELECT family,id,payload FROM deploy_run_groups WHERE family IN ('dp_appgroup_t','dp_appmodelgroup_t')
 AND (payload->'members' @> jsonb_build_array(jsonb_build_object('templateId',$1::text))
 OR payload->'versions' @> jsonb_build_array(jsonb_build_object('members',jsonb_build_array(jsonb_build_object('templateId',$1::text))))
 OR payload->'amMembers' @> jsonb_build_array(jsonb_build_object('amId',$1::text)))
 UNION ALL SELECT 'group_versions',id,payload FROM deploy_run_group_versions
 WHERE payload->'versions' @> jsonb_build_array(jsonb_build_object('amMembers',jsonb_build_array(jsonb_build_object('amId',$1::text))))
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
		if family == "group_versions" {
			if !d.matches(groupID, "groupId") {
				continue
			}
			versions = d.children("versions")
		} else if family == "dp_appgroup_t" && len(d.children("versions")) > 0 {
			// Every saved run group version can still be started.
			versions = d.children("versions")
		}
		for _, g := range versions {
			if !s.owns(g) || !g.matches(groupID, "groupId", "id") {
				continue
			}
			ref := groupReference{ID: groupID, Name: g.text("name", "groupName"), Version: g.text("groupVersion", "version")}
			if ref.Name == "" {
				ref.Name = d.text("name", "groupName")
			}
			for _, m := range append(g.children("members"), g.children("amMembers")...) {
				if m.text("templateId", "amId") != id || !s.owns(m) || !m.matches(id, "amId", "templateId") {
					continue
				}
				v := m.text("templateVersion", "amVersion")
				if !m.matches(v, "templateVersion", "amVersion") {
					continue
				}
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

// Use the selected version's counter, never the parent total. Legacy
// writers have used both JSON numbers and decimal strings.
func (d templateDoc) deployNumText() string {
	if num, ok := d["deployNum"].(json.Number); ok {
		return num.String()
	}
	return d.text("deployNum")
}

func deploymentCount(n string, stacks int64) (int64, error) {
	if n == "" {
		n = "0"
	}
	prior, err := strconv.ParseInt(n, 10, 64)
	if err != nil || prior < 0 || stacks < 0 || prior > math.MaxInt64-stacks {
		return 0, errHistory
	}
	return prior + stacks, nil
}

func (s *Service) handleTemplateVersions(w http.ResponseWriter, r *http.Request) {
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
	scope := templateScope{env, app}
	h, err := scope.history(r.Context(), tx, id, false)
	if err != nil {
		versionFailure(w, err)
		return
	}
	counts, groups, err := scope.versionUsage(r.Context(), tx, id, h.current)
	if err != nil {
		versionFailure(w, err)
		return
	}
	items := make([]templateVersionRow, 0, len(h.order))
	for _, v := range h.order {
		x := h.versions[v]
		total, err := deploymentCount(x.doc.deployNumText(), counts[v])
		if err != nil {
			versionFailure(w, err)
			return
		}
		items = append(items, templateVersionRow{
			Version: v, Revision: x.Revision, Description: x.Description, StepCount: len(x.Steps), DeployCount: total,
			RunGroups: append([]groupReference{}, groups[v]...), UpdatedBy: x.doc.text("updatedBy", "lastUpdateBy", "lasteUpdateBy", "createdBy", "createBy"),
			UpdatedAt: x.UpdatedAt, Current: v == h.current, ReadOnly: x.ReadOnly, SourceVersionID: x.SourceVersionID,
		})
	}
	httpx.WriteJSON(w, 200, map[string]any{"templateId": id, "currentVersion": h.current, "revision": h.versions[h.current].Revision, "items": items})
}

// handleDeleteTemplateVersion removes one saved version. The current version
// and versions from a product version stay; so does a version that a run group
// version or a composite template still pins. Stacks keep their runs, and the
// version is archived under its revision so their stack ops and the creation
// revision still read it; it can no longer be selected or deployed.
func (s *Service) handleDeleteTemplateVersion(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	env, id, version := r.PathValue("project"), r.PathValue("id"), r.PathValue("version")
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
	h, err := scope.history(r.Context(), tx, id, true)
	if err != nil {
		versionFailure(w, err)
		return
	}
	x, found := h.versions[version]
	if !found {
		httpx.Fail(w, 404, "模板没有这个版本")
		return
	}
	if revision := strings.TrimSpace(r.URL.Query().Get("revision")); revision != "" && revision != x.Revision {
		versionFailure(w, errRevision)
		return
	}
	if x.ReadOnly || x.SourceVersionID != "" {
		versionFailure(w, errReadOnly)
		return
	}
	if version == h.current {
		httpx.Fail(w, 409, "当前版本不能删除。请先以其他版本为基础另存为新版本")
		return
	}
	_, groups, err := scope.versionUsage(r.Context(), tx, id, h.current)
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
	saved, ok := h.original[version]
	list, isList := h.parent["versions"].([]any)
	if !ok || !isList {
		versionFailure(w, errHistory)
		return
	}
	kept := make([]any, 0, len(list))
	for _, v := range list {
		if doc, isDoc := v.(map[string]any); !isDoc || templateDoc(doc).text("amVersion", "version") != version {
			kept = append(kept, v)
		}
	}
	archived := maps.Clone(saved)
	if templateDoc(archived).text("amName", "name") == "" {
		archived["amName"] = x.Name
	}
	h.archived[x.Revision] = archived
	now := time.Now().UTC().Format(time.RFC3339Nano)
	p := h.parent
	p["versions"], p["v1Revisions"], p["lastUpdateBy"], p["lasteUpadteDate"] = kept, h.archived, actor.ID, now
	raw, err := json.Marshal(p)
	if err != nil {
		versionFailure(w, err)
		return
	}
	if _, err := (versionWriter{tx}).ExecContext(r.Context(), `UPDATE deploy_template_versions SET payload=$2 WHERE id=$1`, id, raw); err != nil {
		versionFailure(w, err)
		return
	}
	if scope.commit(w, r, tx, actor, "deploy.template.version.delete", id, map[string]any{"name": x.Name, "version": version, "revision": x.Revision}) {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "version": version})
	}
}

// Authorization is re-evaluated after acquiring the same lock as the legacy
// model service. Hold the actor, membership, environment and token until commit.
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
	if actor.SubjectType == store.SubjectTypeServiceAccount || store.SubjectTypeFromContext(ctx) == store.SubjectTypeServiceAccount {
		return false
	}
	var admin bool
	if tx.QueryRowContext(ctx, `SELECT is_admin FROM iam_users WHERE id=$1 AND account_status='active' FOR SHARE`, actor.ID).Scan(&admin) != nil {
		return false
	}
	if !admin {
		var level string
		if tx.QueryRowContext(ctx, `SELECT level FROM iam_memberships WHERE project_id=$1 AND user_id=$2 FOR SHARE`, s.env, actor.ID).Scan(&level) != nil {
			return false
		}
	}
	var name, class string
	if tx.QueryRowContext(ctx, `SELECT name,environment_class FROM env_environments WHERE id=$1 AND NOT maintenance_readonly FOR SHARE`, s.env).Scan(&name, &class) != nil {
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

// DeployTemplateUpdateRequest is the request payload for PUT /environments/{project}/deploy/templates/{id} (G01).
type DeployTemplateUpdateRequest struct {
	Name                  string          `json:"name,omitempty" label:"模板名称"`
	Version               string          `json:"version,omitempty" label:"模板版本号" maxLength:"64" desc:"省略时沿用当前版本"`
	BaseVersion           string          `json:"baseVersion,omitempty" label:"基础版本号" maxLength:"64"`
	ExpectedRevision      string          `json:"expectedRevision,omitempty" label:"期望当前修订" desc:"用于并发编辑乐观锁校验"`
	BaseRevision          string          `json:"baseRevision,omitempty" label:"基础版本修订"`
	RemovedLegacyStepKeys []string        `json:"removedLegacyStepKeys,omitempty" label:"确认移除的旧步骤标识列表"`
	Description           *string         `json:"description,omitempty" label:"模板描述"`
	Steps                 []TemplateStep  `json:"steps,omitempty" label:"部署步骤列表"`
	Parameters            []TemplateParam `json:"parameters,omitempty" label:"模板参数列表"`
}

// DeployTemplateVersionCreateRequest is the request payload for POST /environments/{project}/deploy/templates/{id}/versions (G01).
type DeployTemplateVersionCreateRequest struct {
	Name                  string          `json:"name,omitempty" label:"模板名称"`
	Version               string          `json:"version" label:"新模板版本号" required:"true" minLength:"1" maxLength:"64"`
	BaseVersion           string          `json:"baseVersion,omitempty" label:"基础版本号" maxLength:"64"`
	ExpectedRevision      string          `json:"expectedRevision,omitempty" label:"期望当前修订" desc:"用于并发编辑乐观锁校验"`
	BaseRevision          string          `json:"baseRevision,omitempty" label:"基础版本修订"`
	RemovedLegacyStepKeys []string        `json:"removedLegacyStepKeys,omitempty" label:"确认移除的旧步骤标识列表"`
	Description           *string         `json:"description,omitempty" label:"模板描述"`
	Steps                 []TemplateStep  `json:"steps,omitempty" label:"部署步骤列表"`
	Parameters            []TemplateParam `json:"parameters,omitempty" label:"模板参数列表"`
}

// Run before stepWriteFields can synthesize missing step keys, then again
// against the locked source. Only an explicit removal of every original key
// may introduce a new step. Position, display name and disable are not proof.
func (edit DeployTemplateUpdateRequest) checkLegacyRemoval(w http.ResponseWriter, source, current templateSnapshot) bool {
	if edit.BaseRevision != "" && edit.BaseRevision != source.Revision {
		versionFailure(w, errRevision)
		return false
	}
	legacy := map[string]bool{}
	counts := map[string]int{}
	first := -1
	for i, st := range source.Steps {
		counts[stepKey(st, i)]++
		if st.legacyCustom() {
			if first < 0 {
				first = i
			}
			legacy[st.Key] = true
		}
	}
	if first < 0 {
		if len(edit.RemovedLegacyStepKeys) > 0 {
			httpx.FailField(w, "removedLegacyStepKeys", "原版本中没有这些旧自定义操作")
			return false
		}
		return true
	}
	reject := func(i int) bool {
		httpx.FailField(w, "steps["+strconv.Itoa(i)+"].type", legacyCustomReason)
		return false
	}
	if source.ID == "" || source.ID != current.ID || edit.Steps == nil || edit.BaseVersion != source.Version || edit.BaseRevision != source.Revision || edit.ExpectedRevision != current.Revision {
		return reject(first)
	}
	removed := map[string]bool{}
	for _, key := range edit.RemovedLegacyStepKeys {
		if key == "" || strings.TrimSpace(key) != key || counts[key] != 1 || !legacy[key] || removed[key] {
			return reject(first)
		}
		removed[key] = true
	}
	for i, st := range source.Steps {
		if st.legacyCustom() && !removed[st.Key] {
			return reject(i)
		}
	}
	for _, st := range edit.Steps {
		suffix, prefix := strings.CutPrefix(st.Key, "step-")
		index, err := strconv.Atoi(suffix)
		synthesized := prefix && err == nil && index > 0 && counts[st.Key] == 0
		if st.Key == "" || legacy[st.Key] || synthesized {
			return reject(first)
		}
	}
	return true
}

func (s *Service) editTemplate(w http.ResponseWriter, r *http.Request, branch bool) {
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
	initial, err := scope.history(r.Context(), db, id, false)
	if err != nil {
		versionFailure(w, err)
		return
	}
	current := initial.versions[initial.current]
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
	if _, used := initial.versions[edit.Version]; used && (branch || edit.Version != current.Version) {
		httpx.Fail(w, 409, "该模板版本号已存在，请使用新版本号")
		return
	}
	base, err := initial.selectVersion(edit.BaseVersion)
	if err != nil {
		versionFailure(w, err)
		return
	}
	if base.storedApp != app && includesAPI([]TemplateRecord{base.TemplateRecord}) {
		versionFailure(w, errScope)
		return
	}
	if base.ReadOnly {
		versionFailure(w, errReadOnly)
		return
	}
	if !edit.checkLegacyRemoval(w, base, current) {
		return
	}
	req := base.TemplateRecord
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
	} else if rawSteps, exists := base.doc["steps"]; exists && rawSteps != nil {
		if _, ok := rawSteps.([]any); !ok {
			httpx.FailField(w, "steps", "原模板的步骤必须为列表")
			return
		}
	}
	var fields []httpx.FieldError
	if edit.Parameters != nil {
		req.Parameters, fields = ValidateAndNormalizeTemplateParams(edit.Parameters)
	} else {
		raw, _ := json.Marshal(base.doc)
		req.Parameters, fields = validateRawTemplateParams(raw)
	}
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
	h, err := scope.history(r.Context(), tx, id, true)
	if err != nil {
		versionFailure(w, err)
		return
	}
	locked, source := h.versions[h.current], h.versions[base.Version]
	if locked.ReadOnly || source.ReadOnly {
		versionFailure(w, errReadOnly)
		return
	}
	if locked.Revision != current.Revision || source.Revision != base.Revision {
		versionFailure(w, errRevision)
		return
	}
	if _, used := h.versions[req.Version]; used && (branch || req.Version != h.current) {
		versionFailure(w, errRevision)
		return
	}
	if !edit.checkLegacyRemoval(w, source, locked) {
		return
	}
	status, action := 200, "deploy.template.update"
	if branch {
		status, action = 201, "deploy.template.version.create"
	}
	s.writer(scope, db).persist(w, r, tx, actor, h, source, req, action, status)
}

// Create, import and independent save-as seed the same pair of documents.
// For a copy, check the selected source again inside the model lock.
func (s templateWriter) create(w http.ResponseWriter, r *http.Request, actor httpx.Actor, req TemplateRecord, action string, source *templateSnapshot) {
	if !validVersion(req.Version) {
		httpx.FailField(w, "version", "版本号须为 1 至 64 个有效字符")
		return
	}
	tx := s.begin(w, r, s.db, actor, perm.PermDeployTemplateWrite, nil)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	var base templateSnapshot
	if source != nil {
		if source.storedApp != s.app && includesAPI([]TemplateRecord{source.TemplateRecord}) {
			versionFailure(w, errScope)
			return
		}
		h, err := s.history(r.Context(), tx, source.ID, true)
		if err != nil {
			versionFailure(w, err)
			return
		}
		selected, err := s.requested(r, h)
		if err != nil || selected.Revision != source.Revision {
			versionFailure(w, errRevision)
			return
		}
		base = selected
	}
	h := &templateHistory{parent: templateDoc{}, versions: map[string]templateSnapshot{}, archived: map[string]any{}}
	s.persist(w, r, tx, actor, h, base, req, action, 201)
}

func (s templateWriter) persist(w http.ResponseWriter, r *http.Request, tx *sql.Tx, actor httpx.Actor, h *templateHistory, base templateSnapshot, req TemplateRecord, action string, status int) {
	if !s.checkSQLFiles(w, r, tx, actor, base, req) || !s.checkRepositoryWrites(w, r, tx, actor, base, req) {
		return
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	req.UpdatedAt = now
	if !s.sealHostCredentials(w, base, req) {
		return
	}
	doc, err := parseDoc(encodeTemplatePayload(s.app, req))
	if err != nil {
		versionFailure(w, err)
		return
	}
	doc["amId"], doc["updatedBy"], doc["lastUpdateBy"], doc["lasteUpadteDate"] = req.ID, actor.ID, actor.ID, now
	doc["createBy"], doc["createDate"], doc["deployNum"] = actor.ID, now, 0
	if base.ID == req.ID {
		// Preserve metadata the V1 editor doesn't own. Never copy another
		// version's count or a stale alias over a newly encoded field.
		inherited := maps.Clone(base.doc)
		if req.Version == base.Version {
			if n, ok := inherited["deployNum"]; ok {
				doc["deployNum"] = n
			}
			for _, key := range []string{"createBy", "createDate"} {
				if v, ok := inherited[key]; ok {
					doc[key] = v
				}
			}
		}
		maps.Copy(inherited, doc)
		doc = inherited
	}
	p := h.parent
	if len(p) == 0 {
		p["appId"], p["amId"], p["createBy"], p["createDate"], p["deployNum"] = s.app, req.ID, actor.ID, now, 0
		for _, key := range []string{"share", "amType", "appName"} {
			if v, ok := doc[key]; ok {
				p[key] = v
			}
		}
	}
	// Pin a name inherited from an old parent before renaming that parent.
	if p.text("amName", "name") != req.Name {
		for v, item := range h.versions {
			if item.doc.text("amName", "name") == "" {
				item.doc = maps.Clone(item.doc)
				item.doc["amName"] = item.Name
				h.versions[v] = item
				delete(h.original, v)
			}
		}
		for _, val := range h.archived {
			if item, ok := val.(map[string]any); ok && templateDoc(item).text("amName", "name") == "" {
				item["amName"] = p.text("amName", "name")
			}
		}
	}
	p["amName"], p["latestVersion"], p["lastUpdateBy"], p["lasteUpadteDate"] = req.Name, req.Version, actor.ID, now
	p["v1Managed"] = true
	snap, err := s.snapshot(req.ID, doc, p)
	if err != nil {
		versionFailure(w, err)
		return
	}
	if old, ok := h.versions[req.Version]; ok {
		if old.Revision != snap.Revision {
			h.archived[old.Revision] = old.doc
		}
	} else {
		h.order = append(h.order, req.Version)
	}
	h.versions[req.Version] = snap
	versions := make([]templateDoc, 0, len(h.order))
	for _, v := range h.order {
		if existing, ok := h.original[v]; ok && v != req.Version {
			versions = append(versions, existing)
			continue
		}
		entry := h.versions[v].doc
		if entry.text("amVersion") == "" {
			entry = maps.Clone(entry)
			entry["amVersion"] = v
		}
		versions = append(versions, entry)
	}
	p["versions"] = versions
	if len(h.archived) > 0 {
		p["v1Revisions"] = h.archived
	}
	rawParent, err := json.Marshal(p)
	if err != nil {
		versionFailure(w, err)
		return
	}
	rawDoc, err := json.Marshal(doc)
	if err != nil {
		versionFailure(w, err)
		return
	}
	parentSQL := `INSERT INTO deploy_template_versions(id,payload) VALUES($1,$2)`
	bridgeSQL := `INSERT INTO deploy_templates(family,id,payload) VALUES('dp_appmodel_t',$1,$2)`
	if h.original != nil {
		parentSQL = `UPDATE deploy_template_versions SET payload=$2 WHERE id=$1`
	}
	if h.hasBridge {
		bridgeSQL = `UPDATE deploy_templates SET payload=$2 WHERE family='dp_appmodel_t' AND id=$1`
	}
	writer := versionWriter{tx}
	if _, err = writer.ExecContext(r.Context(), parentSQL, req.ID, rawParent); err == nil {
		_, err = writer.ExecContext(r.Context(), bridgeSQL, req.ID, rawDoc)
	}
	if err != nil {
		versionFailure(w, err)
		return
	}
	// JSONB normalizes numeric spellings. Return the digest of what a
	// subsequent read actually sees, never a pre-normalization draft.
	saved, err := s.history(r.Context(), tx, req.ID, false)
	if err != nil {
		versionFailure(w, err)
		return
	}
	if saved.current != req.Version || saved.original[req.Version] == nil || saved.parent.text("latestVersion") != req.Version {
		versionFailure(w, errRevision)
		return
	}
	snap = saved.versions[req.Version]
	detail := map[string]any{"name": req.Name, "version": req.Version, "revision": snap.Revision}
	if base.ID != "" {
		detail["sourceId"], detail["baseVersion"] = base.ID, base.Version
	}
	if s.commit(w, r, tx, actor, action, req.ID, detail) {
		httpx.WriteJSON(w, status, snap.TemplateRecord)
	}
}

// StackOpsMemberSteps reads the exact creation revision, including a
// same-version edit archived by the template writer. Only a full, unique
// host parameter used by a registered script identifies a member group.
func StackOpsMemberSteps(ctx context.Context, tx *sql.Tx, env, app, id, version, revision string) (string, map[string][2]string, error) {
	scope := templateScope{env, app}
	h, err := scope.history(ctx, tx, id, false)
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, errScope) || errors.Is(err, errHistory) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	if revision == "" || version == "" {
		return "", nil, nil
	}
	x, ok := scope.pinned(h, id, version, revision)
	if !ok {
		return "", nil, nil
	}
	if x.storedApp != app || x.ReadOnly || x.SourceVersionID != "" {
		return "", nil, nil
	}
	host := ""
	for _, p := range x.Parameters {
		if p.Type != ParamTypeHost {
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
	h, err := scope.history(ctx, tx, id, false)
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, errScope) || errors.Is(err, errHistory) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if revision == "" || version == "" {
		return nil, nil
	}
	x, ok := scope.pinned(h, id, version, revision)
	if !ok {
		return nil, nil
	}
	if x.storedApp != app || x.ReadOnly || x.SourceVersionID != "" {
		return nil, nil
	}
	allowed := map[string]bool{}
	protected := stackparams.ProtectedKeys(x.doc)
	for _, p := range x.Parameters {
		if p.Key == "" || p.Sensitive || p.rawSensitiveInvalid || protected[p.Key] || p.Type == ParamTypeHost || p.Key == "hostName" || p.Key == "hostIp" || p.Key == "stackId" {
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
