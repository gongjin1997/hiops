package parameter

import (
	"database/sql"
	"errors"
	"fmt"
	"hiops/internal/iam/perm"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"hiops/internal/httpx"
	"hiops/internal/recordformat"
)

var (
	globalKey   = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	serviceName = regexp.MustCompile(`^[一-龥A-Za-z0-9._-]{1,64}$`)
)

// Decode each route against its own schema. Only service parameters accept a mapping.
func readParameterEdits(w http.ResponseWriter, r *http.Request, kind string, batch bool) ([]ServiceParamInput, bool) {
	if !batch {
		edits := make([]ServiceParamInput, 1)
		if kind == scopeGlobal {
			return edits, httpx.DecodeLimit(w, r, &edits[0].GlobalParamInput, 256<<10)
		}
		return edits, httpx.DecodeLimit(w, r, &edits[0], 256<<10)
	}
	if kind == scopeService {
		var req ServiceParamImportRequest
		ok := httpx.DecodeLimit(w, r, &req, 4<<20)
		return req.Items, ok
	}
	var req GlobalParamImportRequest
	if !httpx.DecodeLimit(w, r, &req, 4<<20) {
		return nil, false
	}
	edits := make([]ServiceParamInput, len(req.Items))
	for i, item := range req.Items {
		edits[i].GlobalParamInput = item
	}
	return edits, true
}

func editField(batch bool, i int, field string) string {
	if batch {
		return fmt.Sprintf("items[%d].%s", i, field)
	}
	return field
}

// Validation and duplicate checks run before opening the environment database.
func validateParameterEdits(project, kind string, batch bool, edits []ServiceParamInput) *httpx.FieldErrors {
	var fe httpx.FieldErrors
	if len(edits) == 0 {
		fe.Add("items", "导入参数列表不能为空")
	}
	seen := make(map[string]int, len(edits))
	for i := range edits {
		p := &edits[i]
		p.Key = strings.TrimSpace(p.Key)
		p.Mapping = strings.TrimSpace(p.Mapping)
		p.Description = strings.TrimSpace(p.Description)
		if strings.TrimSpace(p.AppID) == "" {
			p.AppID = project
		}
		scope, valid := ValidateAppScope(project, p.AppID)
		add := func(field, message string) { fe.Add(editField(batch, i, field), message) }
		if !valid {
			add("appid", "应用不属于本环境")
		} else {
			p.AppID = scope
		}
		if kind == scopeService {
			if p.Mapping == "" {
				add("mapping", "所属服务或资源栈不能为空")
			} else if !serviceName.MatchString(p.Mapping) {
				add("mapping", "所属服务格式不正确")
			}
		}
		switch {
		case p.Key == "":
			add("key", "参数名不能为空")
		case kind == scopeGlobal && !globalKey.MatchString(p.Key):
			add("key", "参数名须为 1 到 64 位英文、数字、点、下划线或短横线")
		case kind == scopeService && !serviceName.MatchString(p.Key):
			add("key", "参数名格式不正确")
		case batch:
			owner := parameterOwner(p.AppID, p.Mapping, p.Key)
			if prior, ok := seen[owner]; ok {
				add("key", fmt.Sprintf("与第 %d 项参数重复", prior+1))
			} else {
				seen[owner] = i
			}
		}
		if strings.ContainsRune(p.Description, 0) || utf8.RuneCountInString(p.Description) > 255 {
			add("description", "说明应为不超过 255 个字符的文本")
		}
		switch {
		case recordformat.Protected(p.Value):
			add("value", "参数值不能以系统保留的加密前缀开头，请填写原始值")
		case strings.ContainsRune(p.Value, 0) || utf8.RuneCountInString(p.Value) > 8192:
			add("value", "参数值应为不超过 8192 个字符的文本")
		}
	}
	return &fe
}

func (a API) parameterWrite(kind string, batch bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := a.ProjectAuth(w, r, perm.LevelOperate)
		if !ok {
			return
		}
		project := r.PathValue("environment")
		edits, ok := readParameterEdits(w, r, kind, batch)
		if !ok {
			return
		}
		if fe := validateParameterEdits(project, kind, batch, edits); fe.Any() {
			httpx.FailFields(w, fe.List())
			return
		}
		target := strings.TrimSpace(r.PathValue("id"))
		if r.Method == http.MethodPut && target == "" {
			httpx.Fail(w, http.StatusNotFound, "参数不存在")
			return
		}
		db, ok := a.openEnv(w, r, project)
		if !ok {
			return
		}
		tx, err := db.BeginTx(r.Context(), nil)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		defer tx.Rollback()

		changes, err := a.writeParametersTx(r.Context(), tx, kind, target, edits, batch, actor.ID)
		if errors.Is(err, sql.ErrNoRows) {
			httpx.Fail(w, http.StatusNotFound, "参数不存在")
			return
		}
		if fe, ok := httpx.AsFieldErrors(err); ok {
			httpx.FailFields(w, fe.List())
			return
		}
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		if err := tx.Commit(); err != nil {
			httpx.InternalError(w, err)
			return
		}

		history := make([]ParamHistoryItem, len(changes))
		for i, row := range changes {
			action := row.Action
			if batch {
				action = "import"
			}
			history[i] = ParamHistoryItem{
				Category: kind, Scope: row.AppID, ServiceName: row.Mapping, ParamKey: row.Key, Action: action,
				OldValue: row.oldDisplay, NewValue: row.Value, Sensitive: row.Sensitive,
				Description: row.Description,
			}
		}
		if batch {
			a.recordEvent(r.Context(), project, actor, "delivery.param."+kind+".import", project, map[string]any{"count": len(changes)}, history...)
			httpx.WriteJSON(w, http.StatusOK, map[string]any{"imported": len(changes)})
			return
		}
		row := changes[0]
		status := http.StatusCreated
		detail := map[string]any{"sensitive": row.Sensitive}
		if target != "" {
			status = http.StatusOK
			detail["id"] = row.ID
		}
		a.recordEvent(r.Context(), project, actor, "delivery.param."+kind+"."+row.Action, parameterOwner(row.AppID, row.Mapping, row.Key), detail, history...)
		httpx.WriteJSON(w, status, DeliveryParamView{
			ID: row.ID, AppID: row.AppID, Mapping: row.Mapping, Key: row.Key, Value: row.Value,
			Sensitive: row.Sensitive, Description: row.Description, UpdatedBy: actor.ID, UpdatedAt: row.updatedAt,
		}.redacted())
	}
}
