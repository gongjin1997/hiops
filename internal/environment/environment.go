package environment

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hiops/internal/configcenter"
	"hiops/internal/httpx"

	auditpkg "hiops/internal/audit"
	"hiops/internal/iam/perm"
	"hiops/internal/release"
	"hiops/internal/store"
	"net/http"
	"strconv"
	"strings"
)

const environmentSchema = `
CREATE TABLE IF NOT EXISTS project_environments(project_id text NOT NULL REFERENCES projects(id),slug text NOT NULL,name text NOT NULL,
 protected boolean NOT NULL,revision int NOT NULL DEFAULT 1,PRIMARY KEY(project_id,slug));
CREATE OR REPLACE FUNCTION initialize_project_environments() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN INSERT INTO project_environments(project_id,slug,name,protected) VALUES(NEW.id,'production','生产环境',true),(NEW.id,'staging','预发布',false),(NEW.id,'development','开发环境',false) ON CONFLICT DO NOTHING;RETURN NEW;END $$;
DROP TRIGGER IF EXISTS initialize_relay_environments ON projects;
CREATE TRIGGER initialize_relay_environments AFTER INSERT ON projects FOR EACH ROW EXECUTE FUNCTION initialize_project_environments();
INSERT INTO project_environments(project_id,slug,name,protected) SELECT p.id,v.slug,v.name,v.protected FROM projects p CROSS JOIN (VALUES('production','生产环境',true),('staging','预发布',false),('development','开发环境',false))v(slug,name,protected) ON CONFLICT DO NOTHING;
INSERT INTO project_environments(project_id,slug,name,protected) SELECT DISTINCT project_id,environment,environment,lower(environment)='production' FROM (SELECT project_id,environment FROM nodes UNION SELECT project_id,environment FROM config_versions) v ON CONFLICT DO NOTHING;
CREATE TABLE IF NOT EXISTS project_apps(project_id text NOT NULL REFERENCES projects(id),slug text NOT NULL,name text NOT NULL,description text NOT NULL DEFAULT '',
 archived boolean NOT NULL DEFAULT false,revision int NOT NULL DEFAULT 1,PRIMARY KEY(project_id,slug));
INSERT INTO project_apps(project_id,slug,name) SELECT DISTINCT project_id,application,application FROM relay_releases ON CONFLICT DO NOTHING;
CREATE TABLE IF NOT EXISTS parameter_sets(project_id text NOT NULL,environment text NOT NULL,tag text NOT NULL,revision int NOT NULL,body jsonb NOT NULL,
 PRIMARY KEY(project_id,environment,tag),FOREIGN KEY(project_id,environment) REFERENCES project_environments(project_id,slug));
CREATE TABLE IF NOT EXISTS parameter_history(project_id text NOT NULL,environment text NOT NULL,tag text NOT NULL,revision int NOT NULL,body jsonb NOT NULL,
 actor text NOT NULL,at timestamptz NOT NULL DEFAULT now(), PRIMARY KEY(project_id,environment,tag,revision),FOREIGN KEY(project_id,environment,tag) REFERENCES parameter_sets(project_id,environment,tag));
CREATE TABLE IF NOT EXISTS config_origins(version_id text PRIMARY KEY REFERENCES config_versions(id),project_id text NOT NULL,source_kind text NOT NULL,source_ref text NOT NULL);
`

func requireEnvironment(ctx context.Context, tx *sql.Tx, p, env string) (bool, error) {
	var protected bool
	e := tx.QueryRowContext(ctx, "SELECT protected FROM env_targets WHERE project_id=$1 AND slug=$2", p, env).Scan(&protected)
	if errors.Is(e, sql.ErrNoRows) {
		return false, httpx.ChangeBad("请先在本环境登记目标环境")
	}
	return protected, e
}
func bindApplication(ctx context.Context, tx *sql.Tx, p, app string) error {
	_, e := tx.ExecContext(ctx, "INSERT INTO env_apps(project_id,slug,name) VALUES($1,$2,$2) ON CONFLICT DO NOTHING", p, app)
	if e != nil {
		return e
	}
	var archived bool
	e = tx.QueryRowContext(ctx, "SELECT archived FROM env_apps WHERE project_id=$1 AND slug=$2 FOR SHARE", p, app).Scan(&archived)
	if e == nil && archived {
		return httpx.ReleaseConflict("该应用已归档")
	}
	return e
}
func (s *Service) RegisterEnvironment(m *http.ServeMux) {
	p := "/environments/{project}/settings"
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: p, Permission: perm.PermEnvSettingsRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.settingsRead)
	s.registerDeclared(m, httpx.RouteSpec{Method: "POST", Pattern: p + "/commands", Permission: perm.PermEnvSettingsWrite, AnyOf: []string{perm.PermConfigItemWrite}, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.settingsCommand)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: p + "/parameters/{environment}/{tag}", Permission: perm.PermConfigItemRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.settingsHistory)
}
func (s *Service) settingsRead(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Project(w, r, "viewer"); !ok {
		return
	}
	ctx, p := r.Context(), r.PathValue("project")
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	out := map[string]any{}
	for _, item := range []struct{ k, q string }{
		{"environments", "SELECT slug,name,protected,revision FROM env_targets WHERE project_id=$1 ORDER BY slug"},
		{"applications", "SELECT slug,name,description,archived,restricted,revision FROM env_apps WHERE project_id=$1 ORDER BY slug"},
	} {
		out[item.k], e = store.ProjectRows(ctx, tx, item.q, p)
		if e != nil {
			httpx.InternalError(w, e)
			return
		}
	}
	var params []configcenter.ParameterSetEntry
	e = s.withEnvTables(ctx, tx, p, false, func() error {
		var err error
		params, err = configcenter.ListParameterLabelsTx(ctx, tx, p)
		return err
	})
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	out["parameters"] = params
	if e = tx.Commit(); e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, out)
}
func (s *Service) settingsHistory(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Project(w, r, "viewer"); !ok {
		return
	}
	ctx, p := r.Context(), r.PathValue("project")
	envSlug, tag := r.PathValue("environment"), r.PathValue("tag")
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	var rows []configcenter.ParameterHistoryEntry
	e = s.withEnvTables(ctx, tx, p, false, func() error {
		var err error
		rows, err = configcenter.ListParameterHistoryTx(ctx, tx, p, envSlug, tag)
		return err
	})
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	if len(rows) == 0 {
		httpx.Fail(w, 404, "参数组不存在")
		return
	}
	// Resolve actor display names from control users table after search_path is restored.
	for i := range rows {
		if rows[i].ActorID != "" {
			var name string
			if err := tx.QueryRowContext(ctx, `SELECT name FROM iam_users WHERE id=$1`, rows[i].ActorID).Scan(&name); err == nil && name != "" {
				rows[i].ActorName = name
			}
		}
	}
	httpx.WriteJSON(w, 200, rows)
}

type settingsInput struct {
	Action, Slug, Name, Description, Environment, Tag, SourceVersion string
	Revision, SourceRevision                                         int
	Protected, Archived                                              bool
	Body                                                             map[string]any
}

func validParameters(v map[string]any) error {
	if v == nil || len(v) > 1000 {
		return httpx.ChangeBad("需要至多 1000 个有名称的参数")
	}
	for k, x := range v {
		if !release.ApplicationSlug.MatchString(k) {
			return httpx.ChangeBad("参数标识无效")
		}
		switch t := x.(type) {
		case string:
			if len(t) > 16384 {
				return httpx.ChangeBad("参数文本过长")
			}
		case bool, float64:
		default:
			return httpx.ChangeBad("参数值须为文本、数字或布尔值")
		}
	}
	return nil
}
func (s *Service) settingsCommand(w http.ResponseWriter, r *http.Request) {
	var in settingsInput
	if !httpx.Decode(w, r, &in) {
		return
	}
	role := "admin"
	switch in.Action {
	case "app", "environment":
	case "parameters", "materialize", "promote":
		role = "operator"
	default:
		httpx.Fail(w, 422, "未知配置操作")
		return
	}
	a, ok := s.IAM.Project(w, r, role)
	if !ok {
		return
	}
	key, e := release.ChangeKey(r)
	if e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	ctx, p := r.Context(), r.PathValue("project")
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	if e = store.LockReleaseProject(ctx, tx, p); e == nil {
		e = release.AuthorizeChange(ctx, tx, p, a.ID, role)
	}
	if e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	raw, _ := json.Marshal(in)
	fp := release.ReleaseHash(raw)
	key = "settings:" + key
	var old, id string
	e = tx.QueryRowContext(ctx, "SELECT fingerprint,result FROM cmdb_command_keys WHERE project_id=$1 AND actor=$2 AND intent_key=$3", p, a.ID, key).Scan(&old, &id)
	if e == nil {
		if old != fp {
			httpx.Fail(w, 409, "同一请求键对应不同操作")
			return
		}
		httpx.WriteJSON(w, 200, map[string]string{"id": id})
		return
	}
	if !errors.Is(e, sql.ErrNoRows) {
		httpx.InternalError(w, e)
		return
	}
	e = nil
	in.Name = strings.TrimSpace(in.Name)
	switch in.Action {
	case "environment", "app":
		if !release.ApplicationSlug.MatchString(in.Slug) || !httpx.ValidLabel(in.Name) || len(in.Description) > 1500 {
			httpx.Fail(w, 422, "名称、说明或标识无效")
			return
		}
		id = in.Slug
		if in.Action == "environment" {
			if strings.EqualFold(id, "production") && !in.Protected {
				httpx.Fail(w, 409, "生产环境须保留审批")
				return
			}
			if in.Revision == 0 {
				_, e = tx.ExecContext(ctx, "INSERT INTO env_targets(project_id,slug,name,protected) VALUES($1,$2,$3,$4)", p, id, in.Name, in.Protected)
			} else {
				var r int
				e = tx.QueryRowContext(ctx, "UPDATE env_targets SET name=$3,protected=$4,revision=revision+1 WHERE project_id=$1 AND slug=$2 AND revision=$5 AND (NOT protected OR $4) RETURNING revision", p, id, in.Name, in.Protected, in.Revision).Scan(&r)
			}
		} else {
			if in.Archived {
				var active bool
				e = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM release_records WHERE project_id=$1 AND application=$2 AND status IN ('queued','running')) OR EXISTS(SELECT 1 FROM release_change_plans WHERE project_id=$1 AND spec->>'application'=$2 AND state IN('submitted','approved','running','paused','review'))", p, id).Scan(&active)
				if e != nil {
					break
				}
				if active {
					e = httpx.ReleaseConflict("应用仍有在途发布或变更")
					break
				}
			}
			if in.Revision == 0 {
				_, e = tx.ExecContext(ctx, "INSERT INTO env_apps(project_id,slug,name,description,archived) VALUES($1,$2,$3,$4,$5)", p, id, in.Name, in.Description, in.Archived)
			} else {
				var rev int
				e = tx.QueryRowContext(ctx, "UPDATE env_apps SET name=$3,description=$4,archived=$5,revision=revision+1 WHERE project_id=$1 AND slug=$2 AND revision=$6 RETURNING revision", p, id, in.Name, in.Description, in.Archived, in.Revision).Scan(&rev)
			}
		}
	case "parameters":
		if !release.ApplicationSlug.MatchString(in.Tag) {
			e = httpx.ChangeBad("参数组标签无效")
			break
		}
		if _, e = requireEnvironment(ctx, tx, p, in.Environment); e != nil {
			break
		}
		if e = validParameters(in.Body); e != nil {
			break
		}
		raw, _ := json.Marshal(in.Body)
		if len(raw) > release.MaxConfigurationBytes {
			e = httpx.ChangeBad("参数组超过 1 MiB")
			break
		}
		e = s.withEnvTables(ctx, tx, p, true, func() error {
			_, err := configcenter.UpsertParameterLabelTx(ctx, tx, p, in.Environment, in.Tag, a.ID, in.Revision, in.Body)
			return err
		})
		id = in.Environment + "/" + in.Tag
	case "materialize", "promote":
		if !httpx.ValidLabel(in.Name) {
			e = httpx.ChangeBad("需要目标配置名称")
			break
		}
		if _, e = requireEnvironment(ctx, tx, p, in.Environment); e != nil {
			break
		}
		cfg := release.CatalogConfig{ID: store.UID(), Name: in.Name, Environment: in.Environment, VersionID: store.UID(), Version: 1}
		e = s.withEnvTables(ctx, tx, p, true, func() error {
			content, src := "", ""
			if in.Action == "promote" {
				var fileID, enc string
				var rawContent []byte
				if err := tx.QueryRowContext(ctx, `SELECT f.id, r.contents, r.content_encoding
 FROM config_file_revisions r
 JOIN config_files f ON f.id=r.file_id
 WHERE r.version_id=$1 AND (f.project_id=$2 OR f.appid=$2)`, in.SourceVersion, p).Scan(&fileID, &rawContent, &enc); err != nil {
					return err
				}
				var err error
				content, err = configcenter.DecodeConfigRevisionContent(fileID, enc, rawContent, s.Delivery.CredentialKey)
				if err != nil {
					return err
				}
				src = in.SourceVersion
			} else {
				var err error
				content, err = configcenter.ReadParameterRevisionBodyTx(ctx, tx, p, in.Environment, in.Tag, in.SourceRevision)
				if err != nil {
					return err
				}
				src = in.Environment + "/" + in.Tag + "@" + strconv.Itoa(in.SourceRevision)
			}
			cfg.Content = content
			if in.Revision == 0 {
				if _, err := tx.ExecContext(ctx, `INSERT INTO config_files(
 id, appid, project_id, group_name, environment, file_name, file_kind, description, current_version, created_by, updated_by
) VALUES($1,$2,$2,$3,$3,$4,'release','',1,$5,$5)`, cfg.ID, p, cfg.Environment, cfg.Name, a.ID); err != nil {
					return err
				}
			} else {
				if err := tx.QueryRowContext(ctx, `UPDATE config_files
 SET current_version=current_version+1, updated_by=$5, updated_at=now()
 WHERE file_kind='release' AND project_id=$1 AND file_name=$2 AND environment=$3 AND current_version=$4
 RETURNING id, current_version`, p, cfg.Name, cfg.Environment, in.Revision, a.ID).Scan(&cfg.ID, &cfg.Version); err != nil {
					return err
				}
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO config_file_revisions(
 file_id, revision, version_id, contents, content_encoding, source_kind, source_ref, created_by
) VALUES($1,$2,$3,$4,'utf8',$5,$6,$7)`, cfg.ID, cfg.Version, cfg.VersionID, []byte(cfg.Content), in.Action, src, a.ID)
			return err
		})
		id = cfg.VersionID
	}
	if errors.Is(e, sql.ErrNoRows) {
		e = httpx.ReleaseConflict("引用不存在、修订已变化，或保护约束不允许该修改")
	}
	if e == nil {
		_, e = tx.ExecContext(ctx, "INSERT INTO cmdb_command_keys VALUES($1,$2,$3,$4,$5)", p, a.ID, key, fp, id)
	}
	if e == nil {
		e = auditpkg.Record(ctx, tx, p, a.ID, "settings."+in.Action, id)
	}
	if e == nil {
		e = tx.Commit()
	}
	if e != nil {
		httpx.InventoryError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, map[string]string{"id": id})
}
