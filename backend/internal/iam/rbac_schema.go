package iam

import (
	"context"
	"database/sql"
	iamperm "hiops/internal/iam/perm"
	// AuthorizationSchema defines the unified IAM authorization tables (Migration v105, 方案 7.7).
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

// SimplifyMembershipsSchema (Migration v156, 任务书 Z2) converts environment memberships to
// the simplified 3-level model (manage / operate / read) stored directly on base table
// iam_memberships(project_id, user_id, role, level):
//  1. Expands built-in, custom-role (highest permission level), and user-group environment
//     bindings plus existing iam_memberships rows into one highest level per (env, user).
//  2. Leaves deny policies (iam_policies) and resource/application-scope bindings unmigrated,
//     listing their counts and summaries in platform audit action 'iam.simplify.migrate'.
//  3. Strictly idempotent across fresh install, upgrade from v143-v155, and repeated replays.
const SimplifyMembershipsSchema = `
DO $$
DECLARE
  mem_oid oid;
  mem_kind char;
  has_level boolean := false;
  already_audited boolean := false;
  migrated_cnt int := 0;
  conversions_json jsonb := '[]'::jsonb;
  dropped_deny jsonb := '[]'::jsonb;
  dropped_res jsonb := '[]'::jsonb;
  dropped_app jsonb := '[]'::jsonb;
  dropped_deny_cnt int := 0;
  dropped_res_cnt int := 0;
  dropped_app_cnt int := 0;
  dropped_items jsonb := '[]'::jsonb;
BEGIN
  SELECT c.oid, c.relkind INTO mem_oid, mem_kind
  FROM pg_class c
  JOIN pg_namespace n ON n.oid = c.relnamespace
  WHERE n.nspname = current_schema() AND c.relname = 'iam_memberships';

  IF mem_oid IS NOT NULL AND mem_kind = 'r' THEN
    SELECT EXISTS(
      SELECT 1 FROM pg_attribute a
      WHERE a.attrelid = mem_oid AND a.attname = 'level' AND NOT a.attisdropped
    ) INTO has_level;
    IF has_level THEN
      RETURN;
    END IF;
  END IF;

  IF to_regclass('audit_platform_logs') IS NOT NULL THEN
    SELECT EXISTS(
      SELECT 1 FROM audit_platform_logs
      WHERE action = 'iam.simplify.migrate'
        AND legacy_ref = 'migration:v156:iam.simplify.migrate'
    ) INTO already_audited;
  END IF;

  CREATE TEMP TABLE _v156_candidates (
    project_id text NOT NULL,
    user_id text NOT NULL,
    source text NOT NULL,
    lv_rank int NOT NULL
  ) ON COMMIT DROP;

  -- 1. Existing iam_memberships rows (from v143 view or legacy table)
  IF mem_oid IS NOT NULL THEN
    INSERT INTO _v156_candidates(project_id, user_id, source, lv_rank)
    SELECT m.project_id, m.user_id, 'membership:' || m.role,
      CASE lower(m.role)
        WHEN 'admin' THEN 3
        WHEN 'operator' THEN 2
        ELSE 1
      END
    FROM iam_memberships m
    WHERE m.user_id <> 'demo-user';
  END IF;

  -- 2. Direct user environment bindings (built-in + custom roles)
  IF to_regclass('iam_bindings') IS NOT NULL AND to_regclass('iam_roles') IS NOT NULL THEN
    INSERT INTO _v156_candidates(project_id, user_id, source, lv_rank)
    SELECT b.scope_env_id, b.subject_id, 'binding:role:' || r.code,
      CASE
        WHEN r.builtin THEN
          CASE r.code
            WHEN 'env_admin' THEN 3
            WHEN 'env_operator' THEN 2
            ELSE 1
          END
        ELSE COALESCE((
          SELECT MAX(
            CASE
              WHEN rp.permission IN (
                'env.settings:write','env.member:write','env.policy:write',
                'delivery.param:reveal','config.item:reveal','ops.account:write',
                'node.agent:write','node.salt:write','gateway.upstream:write',
                'cmdb.model:write','cmdb.region:write','audit.log:read',
                'approval.request:decide','ops.script:approve','release.change:accept'
              ) THEN 3
              WHEN rp.permission NOT LIKE 'system.%' AND rp.permission NOT LIKE '%:read' THEN 2
              WHEN rp.permission NOT LIKE 'system.%' THEN 1
              ELSE 0
            END
          )
          FROM iam_role_permissions rp
          WHERE rp.role_id = r.id
        ), 0)
      END
    FROM iam_bindings b
    JOIN iam_roles r ON r.id = b.role_id
    WHERE b.subject_type = 'user'
      AND b.scope_type = 'environment'
      AND b.scope_env_id <> ''
      AND b.subject_id <> 'demo-user';

    -- 3. Group environment bindings expanded to each user in the group
    IF to_regclass('iam_group_members') IS NOT NULL THEN
      INSERT INTO _v156_candidates(project_id, user_id, source, lv_rank)
      SELECT b.scope_env_id, gm.user_id, 'group:' || COALESCE(g.name, b.subject_id) || ':role:' || r.code,
        CASE
          WHEN r.builtin THEN
            CASE r.code
              WHEN 'env_admin' THEN 3
              WHEN 'env_operator' THEN 2
              ELSE 1
            END
          ELSE COALESCE((
            SELECT MAX(
              CASE
                WHEN rp.permission IN (
                  'env.settings:write','env.member:write','env.policy:write',
                  'delivery.param:reveal','config.item:reveal','ops.account:write',
                  'node.agent:write','node.salt:write','gateway.upstream:write',
                  'cmdb.model:write','cmdb.region:write','audit.log:read',
                  'approval.request:decide','ops.script:approve','release.change:accept'
                ) THEN 3
                WHEN rp.permission NOT LIKE 'system.%' AND rp.permission NOT LIKE '%:read' THEN 2
                WHEN rp.permission NOT LIKE 'system.%' THEN 1
                ELSE 0
              END
            )
            FROM iam_role_permissions rp
            WHERE rp.role_id = r.id
          ), 0)
        END
      FROM iam_bindings b
      JOIN iam_roles r ON r.id = b.role_id
      JOIN iam_group_members gm ON gm.group_id = b.subject_id
      LEFT JOIN iam_groups g ON g.id = b.subject_id
      WHERE b.subject_type = 'group'
        AND b.scope_type = 'environment'
        AND b.scope_env_id <> ''
        AND gm.user_id <> 'demo-user';
    END IF;

    -- Sync platform_admin bindings into iam_users.is_admin so Z3 can rely on is_admin directly.
    UPDATE iam_users SET is_admin = true
    WHERE id IN (
      SELECT b.subject_id FROM iam_bindings b
      JOIN iam_roles r ON r.id = b.role_id
      WHERE b.subject_type = 'user' AND b.scope_type = 'platform' AND r.code = 'platform_admin'
    ) AND id <> 'demo-user';

    -- Collect dropped resource-scope and application-scope bindings for audit summary (not migrated).
    SELECT COALESCE(jsonb_agg(jsonb_build_object(
      'type', 'resource_binding',
      'id', b.id,
      'envId', b.scope_env_id,
      'subjectType', b.subject_type,
      'subjectId', b.subject_id,
      'roleCode', COALESCE(r.code, b.role_id),
      'resourceId', b.scope_id
    ) ORDER BY b.scope_env_id, b.id), '[]'::jsonb), COUNT(*)
    INTO dropped_res, dropped_res_cnt
    FROM iam_bindings b
    LEFT JOIN iam_roles r ON r.id = b.role_id
    WHERE b.scope_type = 'resource';

    SELECT COALESCE(jsonb_agg(jsonb_build_object(
      'type', 'application_binding',
      'id', b.id,
      'envId', b.scope_env_id,
      'subjectType', b.subject_type,
      'subjectId', b.subject_id,
      'roleCode', COALESCE(r.code, b.role_id),
      'appId', b.scope_id
    ) ORDER BY b.scope_env_id, b.id), '[]'::jsonb), COUNT(*)
    INTO dropped_app, dropped_app_cnt
    FROM iam_bindings b
    LEFT JOIN iam_roles r ON r.id = b.role_id
    WHERE b.scope_type = 'application';
  END IF;

  -- Collect dropped deny/narrowing policies for audit summary (not migrated).
  IF to_regclass('iam_policies') IS NOT NULL THEN
    SELECT COALESCE(jsonb_agg(jsonb_build_object(
      'type', 'deny_policy',
      'id', p.id,
      'envId', p.scope_env_id,
      'name', p.name,
      'subjectType', p.subject_type,
      'subjectId', p.subject_id,
      'denyPermissions', p.deny_permissions
    ) ORDER BY p.scope_env_id, p.id), '[]'::jsonb), COUNT(*)
    INTO dropped_deny, dropped_deny_cnt
    FROM iam_policies p;
  END IF;

  dropped_items := dropped_deny || dropped_res || dropped_app;

  -- Aggregate highest level per valid (project_id, user_id)
  CREATE TEMP TABLE _v156_final ON COMMIT DROP AS
  SELECT
    c.project_id,
    c.user_id,
    CASE MAX(c.lv_rank)
      WHEN 3 THEN 'manage'
      WHEN 2 THEN 'operate'
      ELSE 'read'
    END AS level,
    CASE MAX(c.lv_rank)
      WHEN 3 THEN 'admin'
      WHEN 2 THEN 'operator'
      ELSE 'viewer'
    END AS role,
    array_agg(DISTINCT c.source ORDER BY c.source) AS sources
  FROM _v156_candidates c
  JOIN env_environments e ON e.id = c.project_id
  JOIN iam_users u ON u.id = c.user_id
  WHERE c.lv_rank > 0 AND c.user_id <> 'demo-user'
  GROUP BY c.project_id, c.user_id;

  SELECT COALESCE(jsonb_agg(jsonb_build_object(
    'envId', f.project_id,
    'userId', f.user_id,
    'sources', to_jsonb(f.sources),
    'level', f.level
  ) ORDER BY f.project_id, f.user_id), '[]'::jsonb), COUNT(*)
  INTO conversions_json, migrated_cnt
  FROM _v156_final f;

  -- Replace iam_memberships with the 3-level base table
  IF mem_kind = 'v' THEN
    DROP VIEW iam_memberships CASCADE;
  ELSIF mem_kind = 'r' THEN
    DROP TABLE iam_memberships CASCADE;
  END IF;

  CREATE TABLE iam_memberships (
    project_id text NOT NULL REFERENCES env_environments(id) ON DELETE CASCADE,
    user_id text NOT NULL REFERENCES iam_users(id) ON DELETE CASCADE,
    role text NOT NULL CHECK (role IN ('admin','operator','viewer')),
    level text NOT NULL CHECK (level IN ('manage','operate','read')),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, user_id)
  );
  CREATE INDEX iam_memberships_by_user ON iam_memberships(user_id, project_id);

  INSERT INTO iam_memberships(project_id, user_id, role, level)
  SELECT project_id, user_id, role, level FROM _v156_final
  ON CONFLICT (project_id, user_id) DO UPDATE SET
    role = EXCLUDED.role,
    level = EXCLUDED.level,
    updated_at = now();

  -- Record platform audit entry iam.simplify.migrate once when real memberships or dropped items existed
  IF to_regclass('audit_platform_logs') IS NOT NULL AND NOT already_audited
     AND (migrated_cnt > 0 OR dropped_deny_cnt + dropped_res_cnt + dropped_app_cnt > 0) THEN
    IF to_regprocedure('hiops_ensure_audit_month_partition(text,timestamp with time zone)') IS NOT NULL THEN
      PERFORM hiops_ensure_audit_month_partition('audit_platform_logs', now());
    END IF;
    INSERT INTO audit_platform_logs(
      actor_type, actor_id, actor_name, action, resource_type, resource_id, outcome, detail, legacy_ref
    ) VALUES (
      'system',
      'system',
      '系统迁移',
      'iam.simplify.migrate',
      'iam_memberships',
      'v156',
      'success',
      jsonb_build_object(
        'migratedCount', migrated_cnt,
        'conversions', conversions_json,
        'droppedCount', dropped_deny_cnt + dropped_res_cnt + dropped_app_cnt,
        'droppedDenyPolicyCount', dropped_deny_cnt,
        'droppedResourceBindingCount', dropped_res_cnt,
        'droppedApplicationBindingCount', dropped_app_cnt,
        'droppedItems', dropped_items
      ),
      'migration:v156:iam.simplify.migrate'
    );
  END IF;
END $$;
`

// SetUserEnvLevelTx gives a user one level in an environment. LevelNone ends the membership.
func SetUserEnvLevelTx(ctx context.Context, tx *sql.Tx, envID, userID string, lv iamperm.Level) error {
	if lv == iamperm.LevelNone || lv == iamperm.LevelPlatform {
		return RemoveUserEnvLevelTx(ctx, tx, envID, userID)
	}
	_, err := tx.ExecContext(ctx, `
INSERT INTO iam_memberships(project_id, user_id, role, level, updated_at)
VALUES($1, $2, $3, $4, now())
ON CONFLICT(project_id, user_id) DO UPDATE SET
  role = EXCLUDED.role,
  level = EXCLUDED.level,
  updated_at = now()`, envID, userID, iamperm.LevelToLegacyRole(lv), lv.String())
	return err
}

// RemoveUserEnvLevelTx ends a membership. Sessions of that user leave the environment.
func RemoveUserEnvLevelTx(ctx context.Context, tx *sql.Tx, envID, userID string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM iam_memberships WHERE project_id=$1 AND user_id=$2`, envID, userID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE iam_sessions SET environment_id=NULL WHERE environment_id=$1 AND user_id=$2`, envID, userID)
	return err
}
