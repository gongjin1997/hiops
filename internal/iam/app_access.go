package iam

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"sort"

	"github.com/lib/pq"
	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

const appAccessSchema = `
ALTER TABLE project_apps ADD COLUMN restricted boolean NOT NULL DEFAULT false;
CREATE TABLE app_deploy_grants(project_id text NOT NULL,application text NOT NULL,user_id text NOT NULL,
 PRIMARY KEY(project_id,application,user_id),FOREIGN KEY(project_id,application) REFERENCES project_apps(project_id,slug),
 FOREIGN KEY(project_id,user_id) REFERENCES memberships(project_id,user_id) ON DELETE CASCADE);
`

func AllowDeploy(ctx context.Context, tx *sql.Tx, project, application, actor string) error {
	var restricted bool
	_ = tx.QueryRowContext(ctx, `SELECT restricted FROM env_apps WHERE project_id=$1 AND slug=$2`, project, application).Scan(&restricted)
	dec, err := Evaluate(ctx, tx, AuthzRequest{
		SubjectType: perm.SubjectUser,
		SubjectID:   actor,
		AnyOf:       []string{perm.PermReleaseExecute, perm.PermDeployStackExecute, perm.PermDeliveryProjectExecute},
		ScopeType:   perm.ScopeApplication,
		EnvID:       project,
		AppID:       application,
	})
	if err != nil {
		return err
	}
	if dec.DeniedByPolicy != "" {
		return &httpx.ReleaseError{Status: 403, Message: dec.Reason}
	}
	if !dec.Allowed {
		return &httpx.ReleaseError{Status: 403, Message: "当前环境成员没有此应用的发布权限"}
	}
	if dec.IsEnvAdmin || !restricted {
		return nil
	}
	// Restricted application: require explicit application-scope binding.
	groups, gErr := subjectGroups(ctx, tx, perm.SubjectUser, actor)
	if gErr != nil {
		return gErr
	}
	var explicit bool
	if len(groups) > 0 {
		err = tx.QueryRowContext(ctx, `
SELECT EXISTS(
 SELECT 1 FROM iam_bindings b JOIN iam_role_permissions rp ON rp.role_id=b.role_id
 WHERE b.scope_env_id=$1 AND b.scope_type='application' AND b.scope_id=$2
   AND rp.permission IN ($3,$4,$5)
   AND ((b.subject_type='user' AND b.subject_id=$6) OR (b.subject_type='group' AND b.subject_id=ANY($7)))
)`,
			project, application, perm.PermReleaseExecute, perm.PermDeployStackExecute, perm.PermDeliveryProjectExecute, actor, pq.Array(groups)).Scan(&explicit)
	} else {
		err = tx.QueryRowContext(ctx, `
SELECT EXISTS(
 SELECT 1 FROM iam_bindings b JOIN iam_role_permissions rp ON rp.role_id=b.role_id
 WHERE b.scope_env_id=$1 AND b.scope_type='application' AND b.scope_id=$2
   AND rp.permission IN ($3,$4,$5)
   AND b.subject_type='user' AND b.subject_id=$6
)`,
			project, application, perm.PermReleaseExecute, perm.PermDeployStackExecute, perm.PermDeliveryProjectExecute, actor).Scan(&explicit)
	}
	if err != nil {
		return err
	}
	if !explicit {
		return &httpx.ReleaseError{Status: 403, Message: "当前环境成员没有此应用的发布权限"}
	}
	return nil
}
func (s *Service) AppPolicy(w http.ResponseWriter, r *http.Request) {
	a, ok := s.Project(w, r, "admin")
	if !ok {
		return
	}
	p, app, ctx := r.PathValue("project"), r.PathValue("app"), r.Context()
	if r.Method == "GET" {
		tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		defer tx.Rollback()
		var restricted bool
		var rev int
		err = tx.QueryRowContext(ctx, "SELECT restricted,revision FROM env_apps WHERE project_id=$1 AND slug=$2", p, app).Scan(&restricted, &rev)
		if err != nil {
			httpx.ChangeHTTP(w, err)
			return
		}
		members, err := store.ProjectRows(ctx, tx, `
SELECT u.id,u.username,u.name,m.role,
 EXISTS(
  SELECT 1 FROM iam_bindings b JOIN iam_role_permissions rp ON rp.role_id=b.role_id
  WHERE b.scope_env_id=$1 AND b.scope_type='application' AND b.scope_id=$2
    AND b.subject_type='user' AND b.subject_id=u.id
    AND rp.permission IN ($3,$4,$5)
 ) AS granted
FROM iam_memberships m JOIN iam_users u ON u.id=m.user_id
WHERE m.project_id=$1 AND m.role IN('operator','admin') ORDER BY u.name,u.id`,
			p, app, perm.PermReleaseExecute, perm.PermDeployStackExecute, perm.PermDeliveryProjectExecute)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		httpx.WriteJSON(w, 200, map[string]any{"revision": rev, "restricted": restricted, "members": members})
		return
	}
	var in struct {
		Revision   int
		Restricted bool
		Users      []string
	}
	if !httpx.Decode(w, r, &in) {
		return
	}
	if in.Revision < 1 || len(in.Users) > 5000 {
		httpx.Fail(w, 422, "修订或成员数量无效")
		return
	}
	sort.Strings(in.Users)
	for i, k := range in.Users {
		if k == "" || i > 0 && in.Users[i-1] == k {
			httpx.Fail(w, 422, "成员无效或重复")
			return
		}
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if err = store.LockReleaseProject(ctx, tx, p); err == nil {
		err = authorizeChange(ctx, tx, p, a.ID, "admin")
	}
	if err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	var rev int
	err = tx.QueryRowContext(ctx, "UPDATE env_apps SET restricted=$3,revision=revision+1 WHERE project_id=$1 AND slug=$2 AND revision=$4 RETURNING revision", p, app, in.Restricted, in.Revision).Scan(&rev)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 409, "应用不存在或修订已更新")
		return
	}
	if err == nil {
		_, err = tx.ExecContext(ctx, "DELETE FROM iam_bindings WHERE scope_env_id=$1 AND scope_type='application' AND scope_id=$2 AND subject_type='user'", p, app)
	}
	if err == nil && in.Restricted && len(in.Users) > 0 {
		var opRoleID string
		if e := tx.QueryRowContext(ctx, `SELECT id FROM iam_roles WHERE code=$1`, perm.RoleEnvOperator).Scan(&opRoleID); e != nil {
			err = e
		} else {
			res, e := tx.ExecContext(ctx, `
INSERT INTO iam_bindings(id,subject_type,subject_id,role_id,scope_type,scope_env_id,scope_id,created_by)
SELECT 'bind-app-'||m.project_id||'-'||$2||'-'||m.user_id,'user',m.user_id,$4,'application',m.project_id,$2,$5
FROM iam_memberships m
WHERE m.project_id=$1 AND m.role='operator' AND m.user_id=ANY($3)
ON CONFLICT(subject_type,subject_id,role_id,scope_type,scope_env_id,scope_id) DO NOTHING`,
				p, app, pq.Array(in.Users), opRoleID, a.ID)
			if e != nil {
				err = e
			} else if n, e := res.RowsAffected(); e != nil {
				err = e
			} else if n != int64(len(in.Users)) {
				httpx.Fail(w, 422, "部分账号不是本环境操作员")
				return
			}
		}
	}
	if err == nil {
		err = auditpkg.Record(ctx, tx, p, a.ID, "app.grants", app)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.InventoryError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"revision": rev})
}

// Stable checks share the same fence as application and policy writers until a handoff commits.
func (s *Service) AuthorizeDeploymentAction(ctx context.Context, tx *sql.Tx, actor, action string, stable bool) (bool, error) {
	environment, app := s.LegacyProject(), s.LegacyAppID()
	query := `SELECT m.role FROM iam_memberships m JOIN iam_users u ON u.id=m.user_id
 WHERE m.project_id=$1 AND m.user_id=$2 AND m.role IN ('admin','operator') AND ` + activeLocalAccount
	if stable {
		// Environment policy, membership and app-grant writers use this same
		// transaction lock. The account row covers disable/reset independently.
		if err := store.LockReleaseProject(ctx, tx, environment); err != nil {
			return false, err
		}
		query += " FOR SHARE OF u"
	}
	var role string
	err := tx.QueryRowContext(ctx, query, environment, actor).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err = AllowDeploy(ctx, tx, environment, app, actor); err != nil {
		var denied *httpx.ReleaseError
		if errors.As(err, &denied) && denied.Status == http.StatusForbidden {
			return false, nil
		}
		return false, err
	}
	routes := []businessRoute{{Method: http.MethodPost, Path: action}}
	return EvaluateBusinessPolicy(ctx, tx, environment, role, actor, routes, true)
}
