package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"hiops/internal/deploy/step"
	"hiops/internal/environment/dbconn"
	"hiops/internal/httpx"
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
	script := step.ParseDatabaseScript(raw, path+".config", label, fields)
	if dbconn.ValidName(script.ConnectionRef) && !names[script.ConnectionRef] {
		fields.Add(path+".config.connectionRef", fmt.Sprintf("%s 的数据库连接「%s」未在本环境登记，请前往环境管理登记或重新选择", label, script.ConnectionRef))
	}
}

// Called at all five template/component write entry points, including save-as.
func (s *Service) checkDatabaseScripts(w http.ResponseWriter, r *http.Request, steps []TemplateStep) bool {
	var fields httpx.FieldErrors
	var names map[string]bool
	for i, st := range steps {
		if strings.TrimSpace(st.Type) != "sqlTool" {
			continue
		}
		if names == nil {
			var err error
			names, err = databaseNames(r.Context(), s.ControlDB, r.PathValue("project"))
			if err != nil {
				httpx.InternalError(w, err)
				return false
			}
		}
		raw, _ := json.Marshal(st.Config)
		checkDatabaseStep(&fields, fmt.Sprintf("steps[%d]", i), fmt.Sprintf("第 %d 步", i+1), raw, names)
	}
	if fields.Any() {
		httpx.FailFields(w, fields.List())
		return false
	}
	return true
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
