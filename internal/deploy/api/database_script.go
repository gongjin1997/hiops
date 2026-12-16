package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"hiops/internal/deploy/api/sqlfiles"
	"hiops/internal/deploy/step"
	"hiops/internal/environment/dbconn"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/store"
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
	key    string
	native sqlfiles.Native
}

func (s *Service) writer(scope templateScope, db *sql.DB) templateWriter {
	return templateWriter{templateScope: scope, db: db, key: s.ConfigCredentialKey, native: s.NativeSQLFiles}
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

// Match the encoded separators and traversal forms excluded by the
// product-version picker without treating a literal percent as a wildcard.
var ambiguousKitPath = regexp.MustCompile(`(?i)%(00|25|2e|2f|5c)`)

func validKittingSQLPath(rel string) bool {
	if !utf8.ValidString(rel) || !validKitPath(rel) || sqlfiles.ObjectReference(rel) || ambiguousKitPath.MatchString(rel) || strings.Contains(rel, "${") ||
		len(path.Base(rel)) <= 4 || !strings.EqualFold(path.Ext(rel), ".sql") {
		return false
	}
	for part := range strings.SplitSeq(rel, "/") {
		if strings.TrimSpace(part) != part || strings.IndexFunc(part, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) >= 0 {
			return false
		}
	}
	return true
}

func (s *Service) handleKittingSQL(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.componentScope(w, r, "operator")
	if !ok {
		return
	}
	if scope.actor.SubjectType == store.SubjectTypeServiceAccount {
		sqlfiles.Fail(w, sqlfiles.ErrDenied, "")
		return
	}
	invalid := func(field string) {
		httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, "请选择有效的齐套 SQL 文件", map[string]any{"field": field})
	}
	v, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		invalid("relPath")
		return
	}
	item := sqlfiles.KittingSQLFile{VersionID: v.Get("versionId"), RelPath: v.Get("relPath"), SHA256: v.Get("sha256")}
	id := item.VersionID
	if len(v["versionId"]) != 1 || id == "" || !utf8.ValidString(id) || strings.TrimSpace(id) != id || strings.IndexFunc(id, unicode.IsControl) >= 0 {
		invalid("versionId")
		return
	}
	if len(v["relPath"]) != 1 || !validKittingSQLPath(item.RelPath) {
		invalid("relPath")
		return
	}
	if len(v["sha256"]) != 1 || !validDigest(item.SHA256) || strings.ToLower(item.SHA256) != item.SHA256 {
		invalid("sha256")
		return
	}
	if len(v) != 3 {
		invalid("relPath")
		return
	}
	source := sqlfiles.Source{DB: scope.db, Env: scope.env, App: scope.app, Actor: scope.actor.ID}
	err = source.VerifyKitting(r.Context(), &item, s.CheckKittingSQL)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		httpx.Fail(w, 404, "当前环境没有该可用版本或已登记的 SQL 文件")
	case errors.Is(err, sqlfiles.ErrUnavailable):
		httpx.Fail(w, 409, "齐套 SQL 文件不可用或已变化，请重新选择")
	case err != nil:
		sqlfiles.Fail(w, err, "")
	default:
		httpx.WriteJSON(w, http.StatusOK, item)
	}
}

// ReadKittingSQL is called only for an authorized registration, with the
// current instance's mount. A matching attachment shadows the mount. If its
// identity or path cannot be proven, never retry the same name on disk.
func ReadKittingSQL(ctx context.Context, tx *sql.Tx, app, root, rel string) (int64, string, error) {
	if app == "" || !validKittingSQLPath(rel) {
		return 0, "", sqlfiles.ErrUnavailable
	}
	return sqlfiles.ReadKitting(ctx, tx, app, root, rel)
}
