package app

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/group"
	"hiops/internal/store"
)

// ReconcileLegacyAppDeploy advances the durable application deployment work
// for this server's legacy environment.
func (s *Server) ReconcileLegacyAppDeploy(ctx context.Context) error {
	target, err := s.installedServer(ctx)
	if err != nil {
		return err
	}
	if target != s {
		return target.ReconcileLegacyAppDeploy(ctx)
	}
	app, project := s.LegacyAppID(), s.LegacyProject()
	return group.ReconcileEnvironment(ctx, s.DB, project, app, s.options.AppDeploy, contract.StorageSources{
		Objects: s.options.Delivery.Storage, KittingKitRoot: s.options.Delivery.VersionSourceDir, KittingBucket: s.options.Delivery.VersionSourceBucket,
		IACAgent: s.IACAgentBackend(), IACInstallMinion: s.IACInstallMinionBackend(),
		StackCommandExec: s.StackOpsService().StackCommandBackend(), StackCheckRunner: s.runStackOpsChecks,
		ConfigWorkKey: s.options.ConfigCenter.WorkKey,
		CredentialKey: s.options.Delivery.CredentialKey, CheckManagedTargets: s.checkLegacyAppDeployTargets, AuthorizeRuntimeWrite: s.authorizeRuntimeGlobalWrite, ParameterEnvironment: project, ParameterApp: app, AuthorizeParameterDefaults: s.authorizeParameterDefaults,
		AuthorizeDeploymentDictionary:       s.authorizeDeploymentDictionary,
		AuthorizeProtectedParameterDefaults: s.authorizeProtectedParameterDefaults, AuthorizeStackDeploy: s.authorizeDeploymentAction,
	}, s.legacyAppDeployActorAllowed, func(r *http.Request, operation, target string) {
		s.recordLegacyAudit(r, "legacy.appmodel."+operation, target)
	})
}

func (s *Server) legacyAppDeployActorAllowed(ctx context.Context, actor string) (bool, error) {
	root := s.platformServer()
	var matched bool
	err := root.DB.QueryRowContext(ctx, `
SELECT EXISTS(
 SELECT 1 FROM iam_users u
 LEFT JOIN iam_memberships m ON m.project_id=$1 AND m.user_id=u.id
 WHERE u.id=$2 AND u.account_status='active'
   AND (u.is_admin OR m.level IN ('operate','manage'))
)`, s.LegacyProject(), actor).Scan(&matched)
	return matched, err
}

func (s *Server) parameterDeploymentRole(ctx context.Context, tx *sql.Tx, actor string, stable bool) (string, error) {
	env := s.LegacyProject()
	query := `SELECT CASE WHEN u.is_admin THEN 'admin' ELSE m.role END
 FROM iam_users u
 LEFT JOIN iam_memberships m ON m.project_id=$1 AND m.user_id=u.id
 WHERE u.id=$2 AND u.account_status='active'
   AND (u.is_admin OR m.level IN ('operate','manage'))`
	if stable {
		if err := store.LockReleaseProject(ctx, tx, env); err != nil {
			return "", err
		}
		query += " FOR SHARE OF u"
	}
	var role string
	err := tx.QueryRowContext(ctx, query, env, actor).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return role, nil
}

func (s *Server) authorizeDeploymentAction(ctx context.Context, tx *sql.Tx, actor, _ string, stable bool) (bool, error) {
	role, err := s.parameterDeploymentRole(ctx, tx, actor, stable)
	return err == nil && role != "", err
}

func (s *Server) authorizeRuntimeGlobalWrite(ctx context.Context, tx *sql.Tx, actor, _ string) (bool, error) {
	role, err := s.parameterDeploymentRole(ctx, tx, actor, false)
	return err == nil && role != "", err
}

func (s *Server) authorizeDeploymentDictionary(ctx context.Context, tx *sql.Tx, actor string) (bool, error) {
	role, err := s.parameterDeploymentRole(ctx, tx, actor, false)
	return err == nil && role != "", err
}

func (s *Server) authorizeParameterDefaults(ctx context.Context, tx *sql.Tx, actor string) (bool, error) {
	role, err := s.parameterDeploymentRole(ctx, tx, actor, false)
	return err == nil && role != "", err
}

func (s *Server) authorizeProtectedParameterDefaults(ctx context.Context, tx *sql.Tx, actor string) (bool, error) {
	role, err := s.parameterDeploymentRole(ctx, tx, actor, false)
	return err == nil && role == "admin", err
}
