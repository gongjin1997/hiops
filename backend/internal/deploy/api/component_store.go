package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"hiops/internal/audit"
	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

// Old rows belong to their environment schema and may lack app and project
// fields. Explicit bindings must agree with the authenticated scope.
const componentScopeSQL = `family IN ('dp_component_t','ops_component_template_t')
 AND coalesce(payload->>'appId','') IN ('',$1)
 AND coalesce(payload->>'appid','') IN ('',$1)
 AND coalesce(payload->>'envId','') IN ('',$2)`

func (c componentScope) list(r *http.Request, q string) (*sql.Rows, error) {
	return c.db.QueryContext(r.Context(), `SELECT family,id,payload FROM deploy_templates WHERE `+componentScopeSQL+`
 AND (strpos(lower(coalesce(payload->>'name','')),lower($3))>0
   OR strpos(lower(coalesce(payload->>'code','')),lower($3))>0)
 ORDER BY seq DESC,family,id`, c.app, c.env, q)
}

type componentReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (c componentScope) find(r *http.Request, db componentReader, lock bool) (componentRow, error) {
	row, ok := componentIdentity(r.PathValue("id"))
	if !ok || !utf8.ValidString(row.id) {
		return row, sql.ErrNoRows
	}
	query := "SELECT payload FROM deploy_templates WHERE " + componentScopeSQL + " AND family=$3 AND id=$4"
	if lock {
		query += " FOR UPDATE"
	}
	err := db.QueryRowContext(r.Context(), query, c.app, c.env, row.family, row.id).Scan(&row.raw)
	return row, err
}

func (s *Service) mutableComponent(w http.ResponseWriter, r *http.Request, scope componentScope, tx *sql.Tx, revision int64, required bool) (componentRow, bool) {
	row, err := scope.find(r, tx, true)
	if !componentFound(w, err) {
		return row, false
	}
	old, err := s.projectComponent(r, row)
	if err != nil {
		httpx.InternalError(w, err)
		return row, false
	}
	if old.ReadOnly {
		componentConflict(w, "steps", old.DisabledReason)
		return row, false
	}
	if required || revision != 0 {
		if !componentRevision(w, revision, old.Revision) {
			return row, false
		}
	}
	return row, true
}

// componentBody never copies caller-provided read-only flags, attribution,
// original content snapshots or IDs into persisted records.
func componentBody(w http.ResponseWriter, r *http.Request, op string) (ComponentUpdate, bool) {
	var in ComponentUpdate
	var raw json.RawMessage
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20))
	if err := dec.Decode(&raw); err != nil || dec.Decode(new(any)) != io.EOF {
		httpx.Fail(w, 400, "组件文件格式无效")
		return in, false
	}
	if op == "import" {
		var wrapper struct {
			FormatVersion int             `json:"formatVersion"`
			Component     json.RawMessage `json:"component"`
		}
		if json.Unmarshal(raw, &wrapper) != nil || wrapper.FormatVersion != 1 || len(wrapper.Component) == 0 {
			httpx.FailField(w, "component", "请选择第 1 版组件导出文件")
			return in, false
		}
		raw = wrapper.Component
	}
	var keys map[string]json.RawMessage
	if json.Unmarshal(raw, &keys) != nil || keys == nil {
		httpx.FailField(w, "component", "组件须为对象")
		return in, false
	}
	if string(keys["disabled"]) == "null" {
		httpx.FailField(w, "disabled", "停用状态须为布尔值")
		return in, false
	}
	if _, exists := keys["content"]; exists {
		httpx.FailField(w, "steps", "请通过步骤编排器提供完整步骤，不能直接覆盖旧内容")
		return in, false
	}
	if op == "import" && bytes.Equal(keys["readOnly"], []byte("true")) {
		componentConflict(w, "steps", "只读旧组件不能导入为可插入步骤")
		return in, false
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		var typeErr *json.UnmarshalTypeError
		field := "component"
		if errors.As(err, &typeErr) {
			if path := httpx.JSONTypeField(&in, typeErr); path != "" {
				field = strings.TrimPrefix(strings.TrimPrefix(path, "ComponentInput."), "ComponentVersion.")
			}
		}
		httpx.FailField(w, field, "请检查组件字段的类型")
		return in, false
	}
	_, in.disabledSet = keys["disabled"]
	return in, true
}

func (c componentScope) begin(w http.ResponseWriter, r *http.Request) (*sql.Tx, bool) {
	tx, err := (contract.Service{DB: c.db}).LockWrites(r.Context())
	if err != nil {
		httpx.InternalError(w, err)
		return nil, false
	}
	return tx, true
}

func (c componentScope) finish(w http.ResponseWriter, r *http.Request, tx *sql.Tx, op, id string, revision int64) bool {
	actorType := c.actor.SubjectType
	if actorType == "" || actorType == store.SubjectTypePersonalToken {
		actorType = "user"
	}
	err := audit.RecordEnv(r.Context(), tx, audit.Event{
		ProjectID: c.env, ActorID: c.actor.ID, ActorName: c.actor.Username, ActorType: actorType,
		Action: "deploy.component." + op, ResourceType: "deploy", ResourceID: id, Outcome: "success",
		Detail: map[string]any{"revision": revision},
	})
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	return true
}

func (s *Service) saveComponent(w http.ResponseWriter, r *http.Request, op string) {
	scope, ok := s.componentScope(w, r, "operator")
	if !ok {
		return
	}
	in, ok := componentBody(w, r, op)
	if !ok {
		return
	}
	issues, err := s.componentFields(r, scope.actor.ID, &in.ComponentInput)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	tx, ok := scope.begin(w, r)
	if !ok {
		return
	}
	defer tx.Rollback()
	row := componentRow{family: componentFamily, id: store.UID()}
	status := http.StatusCreated
	revision := int64(1)
	if op == "update" {
		row, ok = s.mutableComponent(w, r, scope, tx, in.Revision, true)
		if !ok {
			return
		}
		status = http.StatusOK
		revision = in.Revision + 1
	}
	if len(issues) > 0 {
		httpx.FailFields(w, issues)
		return
	}
	if !(templateScope{scope.env, scope.app}).checkRepositoryFiles(w, r, tx, scope.actor, in.Steps) {
		return
	}
	var duplicateCode, duplicateName bool
	err = tx.QueryRowContext(r.Context(), `SELECT coalesce(bool_or(btrim(payload->>'code')=$5),false),
 coalesce(bool_or(btrim(payload->>'name')=$6),false) FROM deploy_templates
 WHERE `+componentScopeSQL+` AND (family,id)<>($3,$4)`, scope.app, scope.env, row.family, row.id, in.Code, in.Name).Scan(&duplicateCode, &duplicateName)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if duplicateCode {
		componentConflict(w, "code", "当前环境已存在相同组件编码")
		return
	}
	if duplicateName {
		componentConflict(w, "name", "当前环境已存在同名组件")
		return
	}
	// Old contents are immutable evidence. Keep them server-side on the first
	// explicit edit and preserve the real (family,id) even with colliding IDs.
	payload := map[string]any{
		"id": row.id, "name": in.Name, "code": in.Code, "revision": revision,
		"category": in.Category, "description": in.Description, "disabled": in.Disabled,
		"steps": storedDeploymentSteps(in.Steps), "envId": scope.env, "appId": scope.app,
		"updatedAt": time.Now().UTC().Format(time.RFC3339Nano), "updatedBy": scope.actor.ID,
	}
	if row.raw != nil {
		var old componentHeader
		if err = json.Unmarshal(row.raw, &old); err != nil {
			httpx.InternalError(w, err)
			return
		}
		if !in.disabledSet {
			payload["disabled"] = old.Disabled || old.Status == contract.ComponentStatusDisabled
		}
		if old.Content != nil {
			payload["originalPayload"] = json.RawMessage(row.raw)
		} else if len(old.Original) > 0 {
			payload["originalPayload"] = old.Original
		}
	}
	row.raw, err = json.Marshal(payload)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	rec, err := s.projectComponent(r, row)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if rec.ReadOnly {
		httpx.FailField(w, "steps", "无法完整保存所选步骤")
		return
	}
	if op == "update" {
		_, err = tx.ExecContext(r.Context(), `UPDATE deploy_templates SET payload=$3 WHERE family=$1 AND id=$2`, row.family, row.id, row.raw)
	} else {
		_, err = tx.ExecContext(r.Context(), `INSERT INTO deploy_templates(family,id,payload) VALUES($1,$2,$3)`, row.family, row.id, row.raw)
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if scope.finish(w, r, tx, op, rec.ID, rec.Revision) {
		httpx.WriteJSON(w, status, rec)
	}
}

func (s *Service) handleDeleteComponent(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.componentScope(w, r, "operator")
	if !ok {
		return
	}
	var version int64
	if raw := strings.TrimSpace(r.URL.Query().Get("revision")); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 1 {
			httpx.FailField(w, "revision", "组件修订须为正整数")
			return
		}
		version = n
	}
	tx, ok := scope.begin(w, r)
	if !ok {
		return
	}
	defer tx.Rollback()
	row, ok := s.mutableComponent(w, r, scope, tx, version, false)
	if !ok {
		return
	}
	// D61: the row stays; a deleted family hides it from lists, pickers and the
	// code/name uniqueness check, and the payload says who removed it when.
	mark, err := contract.DeletedMark(scope.actor.ID, time.Now())
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	_, err = tx.ExecContext(r.Context(), `UPDATE deploy_templates SET family=$3, payload=payload||$4::jsonb WHERE family=$1 AND id=$2`,
		row.family, row.id, contract.DeletedComponentFamilyOf(row.family), string(mark))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if version == 0 {
		var old componentHeader
		if err = json.Unmarshal(row.raw, &old); err != nil {
			httpx.InternalError(w, err)
			return
		}
		version = max(old.Revision, 1)
	}
	if scope.finish(w, r, tx, "delete", row.publicID(), version) {
		httpx.WriteJSON(w, 200, map[string]bool{"deleted": true})
	}
}
