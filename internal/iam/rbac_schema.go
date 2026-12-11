package iam

import (
	"context"
	"database/sql"
	"fmt"
	iamperm "hiops/internal/iam/perm"

	// AuthorizationSchema defines the unified IAM authorization tables (Migration v105, 方案 7.7).
	"hiops/internal/store"
)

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

// SingleSourceAuthzSchema enforces 方案 7.3 / 问题 17 ("授权只有一个来源"):
//  1. Creates upgrade_leftovers (shared with P4-14) to record any role conflicts
//     between legacy iam_memberships and iam_bindings (iam_bindings wins).
//  2. Backfills any legacy iam_memberships rows missing from iam_bindings.
//  3. Drops the legacy iam_memberships table and replaces it with a read-only SQL
//     VIEW derived strictly from iam_bindings + iam_roles (highest built-in role).
//
// Fully idempotent across fresh install, replay, and step upgrade (Migration v143).
const SingleSourceAuthzSchema = `
CREATE TABLE IF NOT EXISTS upgrade_leftovers (
  id bigserial PRIMARY KEY,
  migration int NOT NULL,
  source text NOT NULL,
  item_key text NOT NULL,
  reason text NOT NULL,
  payload jsonb NOT NULL,
  recorded_at timestamptz NOT NULL DEFAULT now()
);

DO $$
DECLARE
  mem_kind char;
BEGIN
  SELECT c.relkind INTO mem_kind
  FROM pg_class c
  JOIN pg_namespace n ON n.oid = c.relnamespace
  WHERE n.nspname = current_schema() AND c.relname = 'iam_memberships';

  IF mem_kind = 'r' THEN
    INSERT INTO iam_roles(id, code, name, scope_type, builtin, description)
    VALUES
      ('role-platform-admin', 'platform_admin', '平台管理员', 'platform', true, '系统管理全部权限，不含具体环境业务权限'),
      ('role-env-admin', 'env_admin', '环境管理员', 'environment', true, '环境内全部权限'),
      ('role-env-operator', 'env_operator', '环境操作员', 'environment', true, '环境内业务写与执行权限'),
      ('role-env-auditor', 'env_auditor', '环境审计员', 'environment', true, '环境内只读及审计日志查看权限'),
      ('role-env-viewer', 'env_viewer', '只读成员', 'environment', true, '环境内只读权限')
    ON CONFLICT (code) DO NOTHING;

    INSERT INTO iam_bindings(id, subject_type, subject_id, role_id, scope_type, scope_env_id, scope_id, created_by)
    SELECT 'bind-pa-' || u.id, 'user', u.id, r.id, 'platform', '', '', 'system'
    FROM iam_users u
    CROSS JOIN iam_roles r
    WHERE u.is_admin AND u.id <> 'demo-user' AND r.code = 'platform_admin'
    ON CONFLICT (subject_type, subject_id, role_id, scope_type, scope_env_id, scope_id) DO NOTHING;

    WITH ranked_bindings AS (
      SELECT DISTINCT ON (b.scope_env_id, b.subject_id)
        b.scope_env_id AS project_id,
        b.subject_id AS user_id,
        CASE r.code
          WHEN 'env_admin' THEN 'admin'
          WHEN 'env_operator' THEN 'operator'
          WHEN 'env_auditor' THEN 'auditor'
          ELSE 'viewer'
        END AS binding_role,
        r.code AS binding_role_code
      FROM iam_bindings b
      JOIN iam_roles r ON r.id = b.role_id
      WHERE b.subject_type = 'user'
        AND b.scope_type = 'environment'
        AND b.scope_env_id <> ''
        AND r.builtin = true
        AND r.code IN ('env_admin', 'env_operator', 'env_auditor', 'env_viewer')
      ORDER BY b.scope_env_id, b.subject_id,
        CASE r.code WHEN 'env_admin' THEN 4 WHEN 'env_operator' THEN 3 WHEN 'env_auditor' THEN 2 ELSE 1 END DESC
    )
    INSERT INTO upgrade_leftovers(migration, source, item_key, reason, payload)
    SELECT 143, 'iam_memberships', m.project_id || ':' || m.user_id,
      '环境成员表与角色绑定角色不一致，以角色绑定为准',
      jsonb_build_object(
        'projectId', m.project_id,
        'userId', m.user_id,
        'membershipRole', m.role,
        'bindingRole', rb.binding_role,
        'bindingRoleCode', rb.binding_role_code
      )
    FROM iam_memberships m
    JOIN ranked_bindings rb ON rb.project_id = m.project_id AND rb.user_id = m.user_id
    WHERE m.user_id <> 'demo-user' AND m.role <> rb.binding_role;

    INSERT INTO iam_bindings(id, subject_type, subject_id, role_id, scope_type, scope_env_id, scope_id, created_by)
    SELECT 'bind-v143-' || md5(m.project_id || ':' || m.user_id || ':' || r.code),
      'user', m.user_id, r.id, 'environment', m.project_id, '', 'system'
    FROM iam_memberships m
    JOIN iam_roles r ON r.code = CASE m.role
      WHEN 'admin' THEN 'env_admin'
      WHEN 'operator' THEN 'env_operator'
      WHEN 'auditor' THEN 'env_auditor'
      ELSE 'env_viewer'
    END
    WHERE m.user_id <> 'demo-user'
      AND NOT EXISTS (
        SELECT 1 FROM iam_bindings b
        WHERE b.subject_type = 'user'
          AND b.subject_id = m.user_id
          AND b.scope_type = 'environment'
          AND b.scope_env_id = m.project_id
      )
    ON CONFLICT (subject_type, subject_id, role_id, scope_type, scope_env_id, scope_id) DO NOTHING;

    DROP TABLE iam_memberships CASCADE;
  END IF;
END $$;

CREATE OR REPLACE VIEW iam_memberships AS
WITH direct_and_group AS (
  SELECT b.scope_env_id AS project_id, b.subject_id AS user_id, r.code
  FROM iam_bindings b
  JOIN iam_roles r ON r.id = b.role_id
  WHERE b.subject_type = 'user'
    AND b.scope_type = 'environment'
    AND b.scope_env_id <> ''
    AND r.builtin = true
    AND r.code IN ('env_admin', 'env_operator', 'env_auditor', 'env_viewer')
  UNION ALL
  SELECT b.scope_env_id AS project_id, gm.user_id AS user_id, r.code
  FROM iam_bindings b
  JOIN iam_roles r ON r.id = b.role_id
  JOIN iam_group_members gm ON gm.group_id = b.subject_id
  WHERE b.subject_type = 'group'
    AND b.scope_type = 'environment'
    AND b.scope_env_id <> ''
    AND r.builtin = true
    AND r.code IN ('env_admin', 'env_operator', 'env_auditor', 'env_viewer')
)
SELECT DISTINCT ON (project_id, user_id)
  project_id,
  user_id,
  CASE code
    WHEN 'env_admin' THEN 'admin'
    WHEN 'env_operator' THEN 'operator'
    WHEN 'env_auditor' THEN 'auditor'
    ELSE 'viewer'
  END AS role
FROM direct_and_group
ORDER BY project_id, user_id,
  CASE code
    WHEN 'env_admin' THEN 4
    WHEN 'env_operator' THEN 3
    WHEN 'env_auditor' THEN 2
    ELSE 1
  END DESC;
`

// RemovedBinding summarizes one iam_bindings row deleted when removing an
// environment member through the member-management facade (方案 7.3, 问题 17).
type RemovedBinding struct {
	ID        string `json:"id"`
	RoleID    string `json:"roleId"`
	RoleCode  string `json:"roleCode"`
	RoleName  string `json:"roleName"`
	Builtin   bool   `json:"builtin"`
	ScopeType string `json:"scopeType"`
	ScopeID   string `json:"scopeId,omitempty"`
}

// SeedBuiltinRolesTx idempotently upserts the 6 immutable built-in roles and their exact
// permission sets, and backfills initial platform/environment bindings from existing
// users.is_admin and memberships rows when not yet present.
func SeedBuiltinRolesTx(ctx context.Context, tx *sql.Tx) error {
	for _, r := range iamperm.BuiltinRoles() {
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

	// Backfill legacy platform/environment bindings ONLY when running on a pre-v143 database
	// where iam_memberships is still a base table (relkind='r'). After v143 iam_bindings is
	// the sole source of truth and revoking bindings must not be undone on restart.
	var isLegacyTable bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
 WHERE n.nspname=current_schema() AND c.relname='iam_memberships' AND c.relkind='r'
)`).Scan(&isLegacyTable); err != nil {
		return fmt.Errorf("check iam_memberships relkind: %w", err)
	}
	if isLegacyTable {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO iam_bindings(id,subject_type,subject_id,role_id,scope_type,scope_env_id,scope_id,created_by)
SELECT 'bind-pa-'||u.id,'user',u.id,r.id,'platform','','','system'
FROM iam_users u CROSS JOIN iam_roles r
WHERE u.is_admin AND u.id<>'demo-user' AND r.code=$1
ON CONFLICT(subject_type,subject_id,role_id,scope_type,scope_env_id,scope_id) DO NOTHING`, iamperm.RolePlatformAdmin); err != nil {
			return fmt.Errorf("backfill platform_admin bindings: %w", err)
		}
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
			iamperm.RoleEnvAdmin, iamperm.RoleEnvOperator, iamperm.RoleEnvAuditor, iamperm.RoleEnvViewer); err != nil {
			return fmt.Errorf("backfill membership bindings: %w", err)
		}
	}

	return nil
}

func syncUserIsAdminFromBindingsTx(ctx context.Context, tx *sql.Tx, userID string) error {
	if userID == "" {
		return nil
	}
	_, err := tx.ExecContext(ctx, `
UPDATE iam_users SET is_admin = EXISTS(
  SELECT 1 FROM iam_bindings b
  JOIN iam_roles r ON r.id=b.role_id
  WHERE b.subject_type='user' AND b.subject_id=$1
    AND b.scope_type='platform' AND r.code=$2
) WHERE id=$1`, userID, iamperm.RolePlatformAdmin)
	return err
}

// RemoveAllUserEnvBindingsTx removes EVERY direct iam_bindings row (both built-in
// and custom roles across environment, application, and resource scopes) for userID
// in envID, cleans up dependent session/policy-member pointers, and returns the
// deleted bindings for API response and audit (方案 7.3, 问题 17).
func RemoveAllUserEnvBindingsTx(ctx context.Context, tx *sql.Tx, envID, userID string) ([]RemovedBinding, error) {
	rows, err := tx.QueryContext(ctx, `
WITH deleted AS (
  DELETE FROM iam_bindings
  WHERE subject_type='user' AND subject_id=$1 AND scope_env_id=$2
  RETURNING id, role_id, scope_type, scope_id
)
SELECT d.id, d.role_id, coalesce(r.code,''), coalesce(r.name,''), coalesce(r.builtin,false), d.scope_type, d.scope_id
FROM deleted d
LEFT JOIN iam_roles r ON r.id=d.role_id
ORDER BY d.scope_type, d.id`, userID, envID)
	if err != nil {
		return nil, err
	}
	var removed []RemovedBinding
	for rows.Next() {
		var item RemovedBinding
		if err := rows.Scan(&item.ID, &item.RoleID, &item.RoleCode, &item.RoleName, &item.Builtin, &item.ScopeType, &item.ScopeID); err != nil {
			rows.Close()
			return nil, err
		}
		removed = append(removed, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if err := cleanupRevokedUserEnvPointersTx(ctx, tx, envID, userID); err != nil {
		return nil, err
	}
	return removed, nil
}

func cleanupRevokedUserEnvPointersTx(ctx context.Context, tx *sql.Tx, envID, userID string) error {
	if envID == "" || userID == "" {
		return nil
	}
	hasRemainingBindingSQL := `
  NOT EXISTS(
    SELECT 1 FROM iam_bindings b
    WHERE b.scope_env_id=$1
      AND (
        (b.subject_type='user' AND b.subject_id=$2)
        OR (b.subject_type='group' AND EXISTS(
          SELECT 1 FROM iam_group_members gm WHERE gm.group_id=b.subject_id AND gm.user_id=$2
        ))
      )
  )`
	if _, err := tx.ExecContext(ctx, `
UPDATE iam_sessions SET environment_id=NULL
WHERE environment_id=$1 AND user_id=$2 AND `+hasRemainingBindingSQL, envID, userID); err != nil {
		return err
	}
	var hasPolicyMembers bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('iam_policy_members') IS NOT NULL`).Scan(&hasPolicyMembers); err != nil {
		return err
	}
	if hasPolicyMembers {
		if _, err := tx.ExecContext(ctx, `
DELETE FROM iam_policy_members
WHERE env=$1 AND user_id=$2 AND `+hasRemainingBindingSQL, envID, userID); err != nil {
			return err
		}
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
	code := iamperm.LegacyMemberRoleToBuiltin(legacyRole)
	if code == "" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM iam_bindings WHERE subject_type='user' AND subject_id=$1 AND scope_type='application' AND scope_env_id=$2`, userID, envID); err != nil {
			return err
		}
		return cleanupRevokedUserEnvPointersTx(ctx, tx, envID, userID)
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
		"bind-"+store.UID(), userID, roleID, envID, actor)
	return err
}

// SyncLegacyPlatformAdminBindingTx keeps platform_admin binding synced with users.is_admin.
func SyncLegacyPlatformAdminBindingTx(ctx context.Context, tx *sql.Tx, userID string, isAdmin bool, actor string) error {
	var hasTables bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('iam_bindings') IS NOT NULL AND to_regclass('iam_roles') IS NOT NULL`).Scan(&hasTables); err != nil || !hasTables {
		return err
	}
	var roleID string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM iam_roles WHERE code=$1`, iamperm.RolePlatformAdmin).Scan(&roleID); err != nil {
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
		"bind-"+store.UID(), userID, roleID, actor)
	return err
}
