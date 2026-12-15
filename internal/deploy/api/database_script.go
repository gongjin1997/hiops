package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"hiops/internal/deploy/api/sqlfiles"
	"hiops/internal/deploy/step"
	"hiops/internal/environment/dbconn"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
)

// Read only names. Both the deployment group and stack use one environment
// snapshot, not one DB query per step. Runtime does a fresh exact lookup.
func databaseNames(ctx context.Context, db *sql.DB, env string) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, "SELECT name FROM env_database_connections WHERE env_id=$1", env)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names[name] = true
	}
	return names, rows.Err()
}

func checkDatabaseStep(fields *httpx.FieldErrors, path, label string, raw json.RawMessage, names map[string]bool) {
	script := step.ParseDatabaseScript(raw, path, label, fields)
	if dbconn.ValidName(script.ConnectionRef) && !names[script.ConnectionRef] {
		fields.Add(path+".connectionRef", fmt.Sprintf("%s 的数据库连接「%s」未在本环境登记，请前往环境管理登记或重新选择", label, script.ConnectionRef))
	}
}

// Already stored, pre-D26 configurations retain their existing execution
// path. A key explicitly supplied as connectionRef never falls back to it.
func legacyDatabaseStep(raw json.RawMessage) bool {
	var keys map[string]any
	if json.Unmarshal(raw, &keys) != nil {
		return false
	}
	for k := range keys {
		if strings.EqualFold(k, "connectionRef") {
			return false
		}
	}
	for _, key := range []string{"connectionUrl", "paramSnapshotId"} {
		if x, ok := keys[key].(string); ok && strings.TrimSpace(x) != "" {
			return true
		}
	}
	return false
}

func sqlFileOperation() openapi.OperationOverride {
	op := fileCandidateOperation("需要本环境实际成员身份、deploy.template:write 与 delivery.project:read。只列原生交付库的 SQL 文件。原样保存 sqlFile 和用户填写的 sqlVersion，摘要只表示选择时的内容。")
	op.QueryParameters[0]["description"] = "按相对路径搜索，字面匹配"
	return op
}

func (s *Service) handleSQLFileCandidates(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.componentScope(w, r, "operator")
	if !ok {
		return
	}
	source := sqlfiles.Source{Env: scope.env, App: scope.app, DB: scope.db, Actor: scope.actor.ID, Native: s.NativeSQLFiles}
	source.List(w, r, scope.actor.SubjectType)
}

type templateWriter struct {
	templateScope
	db     *sql.DB
	native sqlfiles.Native
}

func (s *Service) writer(scope templateScope, db *sql.DB) templateWriter {
	return templateWriter{templateScope: scope, db: db, native: s.NativeSQLFiles}
}

// The baseline is the locked version, not a client declaration. Only an
// unchanged reference on the same step of this exact version is grandfathered.
// Copy, import and branch all introduce new references.
func (s templateWriter) checkSQLFiles(w http.ResponseWriter, r *http.Request, tx *sql.Tx, actor httpx.Actor, base templateSnapshot, req TemplateRecord) bool {
	old := map[string]string{}
	if base.ID == req.ID && base.Version == req.Version {
		for i, st := range base.Steps {
			if st.Type == "sqlTool" {
				old[stepKey(st, i)], _ = st.Config["sqlFile"].(string)
			}
		}
	}
	var keys, fields []string
	for i, st := range req.Steps {
		if st.Type != "sqlTool" {
			continue
		}
		ref, _ := st.Config["sqlFile"].(string)
		if !sqlfiles.ObjectReference(ref) || ref == old[stepKey(st, i)] {
			continue
		}
		field := fmt.Sprintf("steps[%d].%s", i, st.property("sqlFile"))
		key, ok := sqlfiles.Key(ref)
		if !ok || req.ReadOnly || req.SourceVersionID != "" {
			httpx.FailField(w, field, "请选择本环境原生交付库中可用的 SQL 文件")
			return false
		}
		if base.ID != "" && base.storedApp != s.app {
			versionFailure(w, errScope)
			return false
		}
		keys = append(keys, key)
		fields = append(fields, field)
	}
	if len(keys) == 0 {
		return true
	}
	source := sqlfiles.Source{Env: s.env, App: s.app, DB: s.db, Actor: actor.ID, Native: s.native}
	index, err := source.CheckWrites(r.Context(), tx, keys)
	if err != nil {
		sqlfiles.Fail(w, err, fields[index])
		return false
	}
	return true
}
