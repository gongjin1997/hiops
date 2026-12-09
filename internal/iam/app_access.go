package iam

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"sort"

	"github.com/lib/pq"
)

const appAccessSchema = `
ALTER TABLE project_apps ADD COLUMN restricted boolean NOT NULL DEFAULT false;
CREATE TABLE app_deploy_grants(project_id text NOT NULL,application text NOT NULL,user_id text NOT NULL,
 PRIMARY KEY(project_id,application,user_id),FOREIGN KEY(project_id,application) REFERENCES project_apps(project_id,slug),
 FOREIGN KEY(project_id,user_id) REFERENCES memberships(project_id,user_id) ON DELETE CASCADE);
`

func allowDeploy(ctx context.Context, tx *sql.Tx, project, application, actor string) error {
	// Check unified IAM application/environment bindings first when IAM tables are initialized.
	var hasIAM bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('iam_bindings') IS NOT NULL`).Scan(&hasIAM); err == nil && hasIAM {
		var restricted bool
		_ = tx.QueryRowContext(ctx, `SELECT restricted FROM project_apps WHERE project_id=$1 AND slug=$2`, project, application).Scan(&restricted)
		dec, err := Evaluate(ctx, tx, AuthzRequest{
			SubjectType: SubjectUser,
			SubjectID:   actor,
			AnyOf:       []string{PermReleaseExecute, PermDeployStackExecute, PermDeliveryProjectExecute},
			ScopeType:   ScopeApplication,
			EnvID:       project,
			AppID:       application,
		})
		if err != nil {
			return err
		}
		if dec.DeniedByPolicy != "" {
			return &releaseError{Status: 403, Message: dec.Reason}
		}
		if !dec.Allowed {
			return &releaseError{Status: 403, Message: "当前环境成员没有此应用的发布权限"}
		}
		if dec.IsEnvAdmin || !restricted {
			return nil
		}
		// Restricted application: require explicit application-scope binding OR legacy app_deploy_grants.
		groups, gErr := subjectGroups(ctx, tx, SubjectUser, actor)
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
) OR EXISTS(SELECT 1 FROM app_deploy_grants g WHERE (g.project_id,g.application,g.user_id)=($1,$2,$6))`,
				project, application, PermReleaseExecute, PermDeployStackExecute, PermDeliveryProjectExecute, actor, pq.Array(groups)).Scan(&explicit)
		} else {
			err = tx.QueryRowContext(ctx, `
SELECT EXISTS(
 SELECT 1 FROM iam_bindings b JOIN iam_role_permissions rp ON rp.role_id=b.role_id
 WHERE b.scope_env_id=$1 AND b.scope_type='application' AND b.scope_id=$2
   AND rp.permission IN ($3,$4,$5)
   AND b.subject_type='user' AND b.subject_id=$6
) OR EXISTS(SELECT 1 FROM app_deploy_grants g WHERE (g.project_id,g.application,g.user_id)=($1,$2,$6))`,
				project, application, PermReleaseExecute, PermDeployStackExecute, PermDeliveryProjectExecute, actor).Scan(&explicit)
		}
		if err != nil {
			return err
		}
		if !explicit {
			return &releaseError{Status: 403, Message: "当前环境成员没有此应用的发布权限"}
		}
		return nil
	}

	var permitted bool
	err := tx.QueryRowContext(ctx, `
 SELECT EXISTS(SELECT 1 FROM memberships m WHERE (m.project_id,m.user_id)=($1,$3) AND m.role IN('operator','admin') AND (m.role='admin'
 OR NOT EXISTS(SELECT 1 FROM project_apps a WHERE (a.project_id,a.slug)=($1,$2) AND a.restricted)
 OR EXISTS(SELECT 1 FROM app_deploy_grants g WHERE(g.project_id,g.application,g.user_id)=($1,$2,$3))))`, project, application, actor).Scan(&permitted)
	if err == nil && !permitted {
		return &releaseError{Status: 403, Message: "当前环境成员没有此应用的发布权限"}
	}
	return err
}
func (s *Service) appPolicy(w http.ResponseWriter, r *http.Request) {
	a, ok := s.project(w, r, "admin")
	if !ok {
		return
	}
	p, app, ctx := r.PathValue("project"), r.PathValue("app"), r.Context()
	if r.Method == "GET" {
		tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		if err != nil {
			internalError(w, err)
			return
		}
		defer tx.Rollback()
		var restricted bool
		var rev int
		err = tx.QueryRowContext(ctx, "SELECT restricted,revision FROM project_apps WHERE project_id=$1 AND slug=$2", p, app).Scan(&restricted, &rev)
		if err != nil {
			changeHTTP(w, err)
			return
		}
		members, err := projectRows(ctx, tx, `SELECT u.id,u.username,u.name,m.role,EXISTS(SELECT 1 FROM app_deploy_grants g WHERE(g.project_id,g.application,g.user_id)=($1,$2,u.id)) AS granted FROM memberships m JOIN users u ON u.id=m.user_id WHERE m.project_id=$1 AND m.role IN('operator','admin') ORDER BY u.name,u.id`, p, app)
		if err != nil {
			internalError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"revision": rev, "restricted": restricted, "members": members})
		return
	}
	var in struct {
		Revision   int
		Restricted bool
		Users      []string
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Revision < 1 || len(in.Users) > 5000 {
		fail(w, 422, "修订或成员数量无效")
		return
	}
	sort.Strings(in.Users)
	for i, k := range in.Users {
		if k == "" || i > 0 && in.Users[i-1] == k {
			fail(w, 422, "成员无效或重复")
			return
		}
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		internalError(w, err)
		return
	}
	defer tx.Rollback()
	if err = lockReleaseProject(ctx, tx, p); err == nil {
		err = authorizeChange(ctx, tx, p, a.ID, "admin")
	}
	if err != nil {
		changeHTTP(w, err)
		return
	}
	var rev int
	err = tx.QueryRowContext(ctx, "UPDATE project_apps SET restricted=$3,revision=revision+1 WHERE project_id=$1 AND slug=$2 AND revision=$4 RETURNING revision", p, app, in.Restricted, in.Revision).Scan(&rev)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, 409, "应用不存在或修订已更新")
		return
	}
	if err == nil {
		_, err = tx.ExecContext(ctx, "DELETE FROM app_deploy_grants WHERE project_id=$1 AND application=$2", p, app)
	}
	if err == nil && in.Restricted && len(in.Users) > 0 {
		res, e := tx.ExecContext(ctx, `INSERT INTO app_deploy_grants SELECT project_id,$2,user_id FROM memberships WHERE project_id=$1 AND role='operator' AND user_id=ANY($3)`, p, app, pq.Array(in.Users))
		if e != nil {
			err = e
		} else if n, e := res.RowsAffected(); e != nil {
			err = e
		} else if n != int64(len(in.Users)) {
			fail(w, 422, "部分账号不是本环境操作员")
			return
		}
	}
	if err == nil {
		err = audit(ctx, tx, p, a.ID, "app.grants", app)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		inventoryError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"revision": rev})
}

// Stable checks share the same fence as application and policy writers until a handoff commits.
func (s *Service) authorizeDeploymentAction(ctx context.Context, tx *sql.Tx, actor, action string, stable bool) (bool, error) {
	environment, app := s.LegacyProject(), s.LegacyAppID()
	query := `SELECT m.role FROM memberships m JOIN users u ON u.id=m.user_id
 WHERE m.project_id=$1 AND m.user_id=$2 AND m.role IN ('admin','operator') AND ` + activeLocalAccount
	if stable {
		// Environment policy, membership and app-grant writers use this same
		// transaction lock. The account row covers disable/reset independently.
		if err := lockReleaseProject(ctx, tx, environment); err != nil {
			return false, err
		}
		query += " FOR SHARE OF m,u"
	}
	var role string
	err := tx.QueryRowContext(ctx, query, environment, actor).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err = allowDeploy(ctx, tx, environment, app, actor); err != nil {
		var denied *releaseError
		if errors.As(err, &denied) && denied.Status == http.StatusForbidden {
			return false, nil
		}
		return false, err
	}
	routes := []businessRoute{{Method: http.MethodPost, Path: action}}
	return evaluateBusinessPolicy(ctx, tx, environment, role, actor, routes, true)
}
