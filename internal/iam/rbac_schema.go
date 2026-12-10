package iam

import (
	"context"
	"database/sql"
	"fmt"
)

// AuthorizationSchema defines the unified IAM authorization tables (Migration v105, 方案 7.7).
const AuthorizationSchema = `
CREATE TABLE IF NOT EXISTS iam_roles(
 id text PRIMARY KEY,
 code text NOT NULL UNIQUE,
 name text NOT NULL,
 scope_type text NOT NULL CHECK (scope_type IN ('platform','environment')),
 builtin boolean NOT NULL DEFAULT false,
 description text NOT NULL DEFAULT '',
 created_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS iam_role_permissions(
 role_id text NOT NULL REFERENCES iam_roles(id) ON DELETE CASCADE,
 permission text NOT NULL,
 PRIMARY KEY(role_id, permission)
);
CREATE INDEX IF NOT EXISTS iam_role_permissions_perm ON iam_role_permissions(permission);

CREATE TABLE IF NOT EXISTS iam_groups(
 id text PRIMARY KEY,
 name text NOT NULL UNIQUE,
 description text NOT NULL DEFAULT '',
 external_source text NOT NULL DEFAULT '',
 external_id text NOT NULL DEFAULT '',
 created_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS iam_group_members(
 group_id text NOT NULL REFERENCES iam_groups(id) ON DELETE CASCADE,
 user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 created_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(group_id, user_id)
);
CREATE INDEX IF NOT EXISTS iam_group_members_user ON iam_group_members(user_id);

CREATE TABLE IF NOT EXISTS iam_bindings(
 id text PRIMARY KEY,
 subject_type text NOT NULL CHECK (subject_type IN ('user','group','service_account')),
 subject_id text NOT NULL,
 role_id text NOT NULL REFERENCES iam_roles(id) ON DELETE CASCADE,
 scope_type text NOT NULL CHECK (scope_type IN ('platform','environment','application','resource')),
 scope_env_id text NOT NULL DEFAULT '',
 scope_id text NOT NULL DEFAULT '',
 created_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE(subject_type, subject_id, role_id, scope_type, scope_env_id, scope_id)
);
CREATE INDEX IF NOT EXISTS iam_bindings_subject ON iam_bindings(subject_type, subject_id, scope_type, scope_env_id);
CREATE INDEX IF NOT EXISTS iam_bindings_env ON iam_bindings(scope_env_id, scope_type, scope_id);

CREATE TABLE IF NOT EXISTS iam_policies(
 id text PRIMARY KEY,
 name text NOT NULL,
 scope_env_id text NOT NULL,
 subject_type text NOT NULL DEFAULT 'all' CHECK (subject_type IN ('all','user','group','role','service_account')),
 subject_id text NOT NULL DEFAULT '',
 conditions jsonb NOT NULL DEFAULT '{}'::jsonb,
 deny_permissions jsonb NOT NULL DEFAULT '[]'::jsonb,
 enabled boolean NOT NULL DEFAULT true,
 description text NOT NULL DEFAULT '',
 created_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS iam_policies_env ON iam_policies(scope_env_id, enabled);

CREATE TABLE IF NOT EXISTS iam_menu_settings(
 menu_key text PRIMARY KEY,
 display_name text NOT NULL DEFAULT '',
 enabled boolean NOT NULL DEFAULT true,
 show_order integer NOT NULL DEFAULT 0,
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now()
);
`

// SeedBuiltinRolesTx idempotently upserts the 6 immutable built-in roles and their exact
// permission sets, and backfills initial platform/environment bindings from existing
// users.is_admin and memberships rows when not yet present.
func SeedBuiltinRolesTx(ctx context.Context, tx *sql.Tx) error {
	for _, r := range BuiltinRoles() {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO iam_roles(id,code,name,scope_type,builtin,description,created_by,updated_by)
VALUES($1,$2,$3,$4,true,$5,'system','system')
ON CONFLICT(code) DO UPDATE SET
 name=EXCLUDED.name,
 scope_type=EXCLUDED.scope_type,
 builtin=true,
 description=EXCLUDED.description,
 updated_by='system',
 updated_at=now()`, r.ID, r.Code, r.Name, r.ScopeType, r.Description); err != nil {
			return fmt.Errorf("seed builtin role %s: %w", r.Code, err)
		}
		var roleID string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM iam_roles WHERE code=$1`, r.Code).Scan(&roleID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM iam_role_permissions WHERE role_id=$1`, roleID); err != nil {
			return err
		}
		for _, perm := range r.Permissions {
			if _, err := tx.ExecContext(ctx, `INSERT INTO iam_role_permissions(role_id,permission) VALUES($1,$2) ON CONFLICT DO NOTHING`, roleID, perm); err != nil {
				return err
			}
		}
	}

	// Backfill platform_admin bindings for existing platform admins (iam_users.is_admin=true).
	if _, err := tx.ExecContext(ctx, `
INSERT INTO iam_bindings(id,subject_type,subject_id,role_id,scope_type,scope_env_id,scope_id,created_by)
SELECT 'bind-pa-'||u.id,'user',u.id,r.id,'platform','','','system'
FROM iam_users u CROSS JOIN iam_roles r
WHERE u.is_admin AND u.id<>'demo-user' AND r.code=$1
ON CONFLICT(subject_type,subject_id,role_id,scope_type,scope_env_id,scope_id) DO NOTHING`, RolePlatformAdmin); err != nil {
		return fmt.Errorf("backfill platform_admin bindings: %w", err)
	}

	// Backfill environment-scope bindings from existing memberships when the user has no explicit env binding yet.
	if _, err := tx.ExecContext(ctx, `
INSERT INTO iam_bindings(id,subject_type,subject_id,role_id,scope_type,scope_env_id,scope_id,created_by)
SELECT 'bind-env-'||m.project_id||'-'||m.user_id||'-'||r.code,'user',m.user_id,r.id,'environment',m.project_id,'','system'
FROM iam_memberships m
JOIN iam_roles r ON r.code = CASE m.role
 WHEN 'admin' THEN $1
 WHEN 'operator' THEN $2
 WHEN 'auditor' THEN $3
 ELSE $4
END
WHERE m.user_id<>'demo-user'
  AND NOT EXISTS(
   SELECT 1 FROM iam_bindings b
   WHERE b.subject_type='user' AND b.subject_id=m.user_id AND b.scope_type='environment' AND b.scope_env_id=m.project_id
  )
ON CONFLICT(subject_type,subject_id,role_id,scope_type,scope_env_id,scope_id) DO NOTHING`,
		RoleEnvAdmin, RoleEnvOperator, RoleEnvAuditor, RoleEnvViewer); err != nil {
		return fmt.Errorf("backfill membership bindings: %w", err)
	}

	return nil
}

// SyncLegacyMembershipBindingTx keeps iam_bindings in sync when legacy environment
// member write endpoints update or delete a user's membership in an environment.
func SyncLegacyMembershipBindingTx(ctx context.Context, tx *sql.Tx, envID, userID, legacyRole, actor string) error {
	var hasTables bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('iam_bindings') IS NOT NULL AND to_regclass('iam_roles') IS NOT NULL`).Scan(&hasTables); err != nil || !hasTables {
		return err
	}
	// Remove previous built-in environment bindings for this user in this environment.
	if _, err := tx.ExecContext(ctx, `
DELETE FROM iam_bindings b USING iam_roles r
WHERE b.role_id=r.id AND b.subject_type='user' AND b.subject_id=$1
  AND b.scope_type='environment' AND b.scope_env_id=$2 AND r.builtin=true`, userID, envID); err != nil {
		return err
	}
	code := LegacyMemberRoleToBuiltin(legacyRole)
	if code == "" {
		_, err := tx.ExecContext(ctx, `DELETE FROM iam_bindings WHERE subject_type='user' AND subject_id=$1 AND scope_type='application' AND scope_env_id=$2`, userID, envID)
		return err
	}
	var roleID string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM iam_roles WHERE code=$1`, code).Scan(&roleID); err != nil {
		if err == sql.ErrNoRows {
			return nil
		}
		return err
	}
	_, err := tx.ExecContext(ctx, `
INSERT INTO iam_bindings(id,subject_type,subject_id,role_id,scope_type,scope_env_id,scope_id,created_by)
VALUES($1,'user',$2,$3,'environment',$4,'',$5)
ON CONFLICT(subject_type,subject_id,role_id,scope_type,scope_env_id,scope_id) DO NOTHING`,
		"bind-"+uid(), userID, roleID, envID, actor)
	return err
}

// SyncLegacyPlatformAdminBindingTx keeps platform_admin binding synced with users.is_admin.
func SyncLegacyPlatformAdminBindingTx(ctx context.Context, tx *sql.Tx, userID string, isAdmin bool, actor string) error {
	var hasTables bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('iam_bindings') IS NOT NULL AND to_regclass('iam_roles') IS NOT NULL`).Scan(&hasTables); err != nil || !hasTables {
		return err
	}
	var roleID string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM iam_roles WHERE code=$1`, RolePlatformAdmin).Scan(&roleID); err != nil {
		if err == sql.ErrNoRows {
			return nil
		}
		return err
	}
	if !isAdmin {
		_, err := tx.ExecContext(ctx, `DELETE FROM iam_bindings WHERE subject_type='user' AND subject_id=$1 AND role_id=$2 AND scope_type='platform'`, userID, roleID)
		return err
	}
	_, err := tx.ExecContext(ctx, `
INSERT INTO iam_bindings(id,subject_type,subject_id,role_id,scope_type,scope_env_id,scope_id,created_by)
VALUES($1,'user',$2,$3,'platform','','',$4)
ON CONFLICT(subject_type,subject_id,role_id,scope_type,scope_env_id,scope_id) DO NOTHING`,
		"bind-"+uid(), userID, roleID, actor)
	return err
}
