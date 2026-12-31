package api

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"

	"hiops/internal/deploy/api/sqlfiles"
	"hiops/internal/deploy/step"
	"hiops/internal/environment/dbconn"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
)

func checkDatabaseStep(fields *httpx.FieldErrors, path, label string, raw json.RawMessage, names dbconn.Revisions) string {
	script := step.ParseDatabaseScript(raw, path, label, fields)
	if dbconn.ValidName(script.ConnectionRef) && names[script.ConnectionRef].ID == "" {
		fields.Add(path+".connectionRef", fmt.Sprintf("%s 的数据库连接「%s」未在本环境登记，请前往环境管理登记或重新选择", label, script.ConnectionRef))
	}
	return script.ConnectionRef
}

func (s *Service) handleSQLFileCandidates(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	source := sqlfiles.Source{Env: scope.env, DB: scope.db, Actor: scope.actor.ID}
	source.List(w, r)
}

// The locked version lets unchanged, valid references survive an unrelated
// edit even if the selected file has been removed in the meantime.
func (s *Service) checkSQLFiles(w http.ResponseWriter, r *http.Request, tx *sql.Tx, scope envScope, base, req TemplateRecord) bool {
	old := map[string]string{}
	if base.ID == req.ID && base.Version == req.Version {
		for _, st := range base.Steps {
			if st.Type == "sqlTool" {
				old[st.Key], _ = st.Config["sqlFile"].(string)
			}
		}
	}
	var keys, fields []string
	for i, st := range req.Steps {
		if st.Type != "sqlTool" {
			continue
		}
		ref, _ := st.Config["sqlFile"].(string)
		if ref == "" {
			continue
		}
		field := fmt.Sprintf("steps[%d].config.sqlFile", i)
		key, ok := sqlfiles.Key(ref)
		if !ok {
			httpx.FailField(w, field, "请选择本环境原生交付库中可用的 SQL 文件")
			return false
		}
		if ref == old[st.Key] {
			continue
		}
		keys = append(keys, key)
		fields = append(fields, field)
	}
	if len(keys) == 0 {
		return true
	}
	source := sqlfiles.Source{Env: scope.env, DB: scope.db, Actor: scope.actor.ID}
	index, err := source.CheckWrites(r.Context(), tx, keys)
	if err != nil {
		sqlfiles.Fail(w, err, fields[index])
		return false
	}
	return true
}
