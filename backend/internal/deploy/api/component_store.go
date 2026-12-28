package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/audit"
	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

// 组件文件和写入接口共用步骤结构。编号、修订历史和操作人不接受文件覆盖。
func componentBody(w http.ResponseWriter, r *http.Request, op string) (ComponentUpdate, bool) {
	var in ComponentUpdate
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8<<20))
	if err != nil || !json.Valid(raw) {
		httpx.Fail(w, 400, "组件文件格式无效")
		return in, false
	}
	fields, dup, ok := httpx.JSONMembers(raw)
	if op == "import" {
		if !ok || len(dup) > 0 || len(fields) != 2 || string(fields["formatVersion"]) != "1" || fields["component"] == nil {
			httpx.FailField(w, "component", "请选择第 1 版组件导出文件")
			return in, false
		}
		raw = fields["component"]
		fields, dup, ok = httpx.JSONMembers(raw)
	}
	if !ok || len(dup) > 0 {
		httpx.FailField(w, "component", "组件须为对象，字段不能重复")
		return in, false
	}
	for key := range fields {
		switch key {
		case "name", "code", "category", "description", "steps", "disabled":
			continue
		case "revision":
			if op == "update" {
				continue
			}
		}
		httpx.FailField(w, "component", "组件中有不支持的字段")
		return in, false
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		var typeErr *json.UnmarshalTypeError
		field := "component"
		if errors.As(err, &typeErr) {
			if path := httpx.JSONTypeField(&in, typeErr); path != "" {
				field = strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(path, "ComponentInput."), "ComponentFields."), "ComponentVersion.")
			}
		}
		httpx.FailField(w, field, "请检查组件字段的类型")
		return in, false
	}
	if value, set := fields["disabled"]; set {
		if httpx.JSONNull(value) {
			httpx.FailField(w, "disabled", "停用状态须为布尔值")
			return in, false
		}
		in.disabledSet = true
	}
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

// lockVersion 在事务里复核修订，编辑和删除都不能越过当前版本。
func (c componentScope) lockVersion(w http.ResponseWriter, r *http.Request, tx *sql.Tx, revision int64) (bool, bool) {
	var disabled bool
	var current int64
	err := tx.QueryRowContext(r.Context(), `SELECT revision,disabled FROM deploy_components WHERE `+liveComponent+` AND id=$3 FOR UPDATE`, c.env, c.app, r.PathValue("id")).Scan(&current, &disabled)
	return disabled, componentFound(w, err) && componentRevision(w, revision, current)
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
	id, status := store.UID(), http.StatusCreated
	statement := `INSERT INTO deploy_components(environment_id,app_id,id,name,code,category,description,disabled,steps,updated_by)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING revision,updated_at`
	if op == "update" {
		disabled, ok := scope.lockVersion(w, r, tx, in.Revision)
		if !ok {
			return
		}
		if !in.disabledSet {
			in.Disabled = disabled
		}
		id, status = r.PathValue("id"), http.StatusOK
		statement = `UPDATE deploy_components SET name=$4,code=$5,category=$6,description=$7,disabled=$8,steps=$9,
 updated_by=$10,updated_at=now(),revision=revision+1 WHERE ` + liveComponent + ` AND id=$3 RETURNING revision,updated_at`
	}
	if len(issues) > 0 {
		httpx.FailFields(w, issues)
		return
	}
	if !(templateScope{scope.env, scope.app}).checkRepositoryFiles(w, r, tx, scope.actor, in.Steps) {
		return
	}
	steps, err := json.Marshal(in.Steps)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	rec := ComponentRecord{ComponentInput: in.ComponentInput, ComponentMetadata: ComponentMetadata{ID: id, UpdatedBy: scope.actor.ID}}
	err = tx.QueryRowContext(r.Context(), statement, scope.env, scope.app, id, in.Name, in.Code, in.Category, in.Description, in.Disabled, string(steps), scope.actor.ID).Scan(&rec.Revision, &rec.UpdatedAt)
	if err != nil {
		var duplicate *pq.Error
		if errors.As(err, &duplicate) && duplicate.Code == "23505" {
			switch duplicate.Constraint {
			case "deploy_components_code":
				componentConflict(w, "code", "当前环境已存在相同组件编码")
				return
			case "deploy_components_name":
				componentConflict(w, "name", "当前环境已存在同名组件")
				return
			}
		}
		httpx.InternalError(w, err)
		return
	}
	if scope.finish(w, r, tx, op, id, rec.Revision) {
		httpx.WriteJSON(w, status, rec)
	}
}

func (s *Service) handleDeleteComponent(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.componentScope(w, r, "operator")
	if !ok {
		return
	}
	raw := r.URL.Query()["revision"]
	if len(raw) != 1 {
		httpx.FailField(w, "revision", "请提供当前组件修订")
		return
	}
	revision, err := strconv.ParseInt(raw[0], 10, 64)
	if err != nil || revision < 1 {
		httpx.FailField(w, "revision", "组件修订须为正整数")
		return
	}
	tx, ok := scope.begin(w, r)
	if !ok {
		return
	}
	defer tx.Rollback()
	if _, ok := scope.lockVersion(w, r, tx, revision); !ok {
		return
	}
	id := r.PathValue("id")
	if _, err = tx.ExecContext(r.Context(), `UPDATE deploy_components SET deleted_at=now(),deleted_by=$4 WHERE `+liveComponent+` AND id=$3`, scope.env, scope.app, id, scope.actor.ID); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if scope.finish(w, r, tx, "delete", id, revision) {
		httpx.WriteJSON(w, 200, map[string]bool{"deleted": true})
	}
}
