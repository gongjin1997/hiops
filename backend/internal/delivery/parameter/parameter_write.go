package parameter

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/recordformat"
)

type parameterEdit struct {
	appID, mapping, key, value, description string
	sensitive                               *bool
}

// Keep the two wire schemas distinct. A global request must not accept a mapping.
func readParameterEdits(w http.ResponseWriter, r *http.Request, kind string, batch bool) ([]parameterEdit, bool) {
	if kind == scopeGlobal {
		var req GlobalParamImportRequest
		if batch {
			if !httpx.DecodeLimit(w, r, &req, 4<<20) {
				return nil, false
			}
		} else {
			var item GlobalParamInput
			if !httpx.DecodeLimit(w, r, &item, 256<<10) {
				return nil, false
			}
			req.Items = []GlobalParamInput{item}
		}
		edits := make([]parameterEdit, len(req.Items))
		for i, item := range req.Items {
			edits[i] = parameterEdit{appID: item.AppID, key: item.Key, value: item.Value, description: item.Description, sensitive: item.Sensitive}
		}
		return edits, true
	}
	var req ServiceParamImportRequest
	if batch {
		if !httpx.DecodeLimit(w, r, &req, 4<<20) {
			return nil, false
		}
	} else {
		var item ServiceParamInput
		if !httpx.DecodeLimit(w, r, &item, 256<<10) {
			return nil, false
		}
		req.Items = []ServiceParamInput{item}
	}
	edits := make([]parameterEdit, len(req.Items))
	for i, item := range req.Items {
		edits[i] = parameterEdit{appID: item.AppID, mapping: item.Mapping, key: item.Key, value: item.Value, description: item.Description, sensitive: item.Sensitive}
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
func validateParameterEdits(project, kind string, batch bool, edits []parameterEdit) *httpx.FieldErrors {
	var fe httpx.FieldErrors
	if len(edits) == 0 {
		fe.Add("items", "导入参数列表不能为空")
	}
	seen := make(map[string]int, len(edits))
	for i := range edits {
		p := &edits[i]
		p.key = strings.TrimSpace(p.key)
		p.mapping = strings.TrimSpace(p.mapping)
		p.description = strings.TrimSpace(p.description)
		if strings.TrimSpace(p.appID) == "" {
			p.appID = project
		}
		scope, valid := ValidateAppScope(project, p.appID)
		add := func(field, message string) { fe.Add(editField(batch, i, field), message) }
		if !valid {
			add("appid", "应用不属于本环境")
		} else {
			p.appID = scope
		}
		if kind == scopeService {
			if p.mapping == "" {
				add("mapping", "所属服务或资源栈不能为空")
			} else if utf8.RuneCountInString(p.mapping) > 64 || !wire.CJKIdentifier.MatchString(p.mapping) {
				add("mapping", "所属服务格式不正确")
			}
		}
		switch {
		case p.key == "":
			add("key", "参数名不能为空")
		case kind == scopeGlobal && !wire.RuleVariable.MatchString(p.key):
			add("key", "参数名须为 1 到 64 位英文、数字、点、下划线或短横线")
		case kind == scopeService && (utf8.RuneCountInString(p.key) > 64 || !wire.CJKIdentifier.MatchString(p.key)):
			add("key", "参数名格式不正确")
		case batch:
			owner := p.owner()
			if prior, ok := seen[owner]; ok {
				add("key", fmt.Sprintf("与第 %d 项参数重复", prior+1))
			} else {
				seen[owner] = i
			}
		}
		if strings.ContainsRune(p.description, 0) || utf8.RuneCountInString(p.description) > 255 {
			add("description", "说明应为不超过 255 个字符的文本")
		}
		switch {
		case recordformat.Protected(p.value):
			add("value", "参数值不能以系统保留的加密前缀开头，请填写原始值")
		case strings.ContainsRune(p.value, 0) || utf8.RuneCountInString(p.value) > 8192:
			add("value", "参数值应为不超过 8192 个字符的文本")
		}
	}
	return &fe
}

func (a API) parameterWrite(kind string, batch bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := a.ProjectAuth(w, r, "operator")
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
		db, cleanup, ok := a.openEnv(w, r, project)
		if !ok {
			return
		}
		defer cleanup()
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
			action := row.action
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
		a.recordEvent(r.Context(), project, actor, "delivery.param."+kind+"."+row.action, edits[0].owner(), detail, history...)
		value := row.Value
		if row.Sensitive {
			value = ""
		}
		if kind == scopeGlobal {
			httpx.WriteJSON(w, status, GlobalParamView{ID: row.ID, AppID: row.AppID, Key: row.Key, Value: value, Sensitive: row.Sensitive, HasValue: row.Value != "", Description: row.Description, UpdatedBy: actor.ID, UpdatedAt: row.updatedAt})
		} else {
			httpx.WriteJSON(w, status, ServiceParamView{ID: row.ID, AppID: row.AppID, Mapping: row.Mapping, Key: row.Key, Value: value, Sensitive: row.Sensitive, HasValue: row.Value != "", Description: row.Description, UpdatedBy: actor.ID, UpdatedAt: row.updatedAt})
		}
	}
}
