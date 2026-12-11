package app

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"hiops/internal/configcenter"

	"hiops/internal/delivery/parameter"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/group"
	"hiops/internal/node/salt"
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
	app, project := s.legacyAppID(), s.legacyProject()
	return group.ReconcileEnvironment(ctx, s.DB, project, app, s.options.AppDeploy, contract.StorageSources{
		Objects: s.options.Delivery.Storage, KittingKitRoot: s.options.Delivery.VersionSourceDir, KittingBucket: s.options.Delivery.VersionSourceBucket,
		IACAgent: s.iacAgentBackend(), IACInstallMinion: s.iacInstallMinionBackend(),
		StackCommandExec: s.stackCommandBackend(), StackCheckRunner: s.runStackOpsChecks,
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
	err := root.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM iam_memberships m JOIN iam_users u ON u.id=m.user_id
WHERE m.project_id=$1 AND m.user_id=$2 AND m.role IN ('operator','admin') AND u.account_status='active')`, s.legacyProject(), actor).Scan(&matched)
	return matched, err
}

// Both reading defaults and writing the result use the local account and the
// application's deployment grant. Specific route permissions follow this check.
func (s *Server) parameterDeploymentRole(ctx context.Context, tx *sql.Tx, actor string) (string, error) {
	var role string
	env := s.legacyProject()
	err := tx.QueryRowContext(ctx, `SELECT m.role FROM iam_memberships m JOIN iam_users u ON u.id=m.user_id
 WHERE m.project_id=$1 AND m.user_id=$2 AND m.role IN ('admin','operator') AND u.account_status='active'`, env, actor).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if err := allowDeploy(ctx, tx, env, s.legacyAppID(), actor); err != nil {
		var denied *releaseError
		if errors.As(err, &denied) && denied.Status == http.StatusForbidden {
			return "", nil
		}
		return "", err
	}
	return role, nil
}

func (s *Server) authorizeRuntimeGlobalWrite(ctx context.Context, tx *sql.Tx, actor, action string) (bool, error) {
	role, err := s.parameterDeploymentRole(ctx, tx, actor)
	if err != nil || role == "" {
		return false, err
	}
	return evaluateBusinessPolicy(ctx, tx, s.legacyProject(), role, actor, []businessRoute{{Method: http.MethodPost, Path: action}, {Method: http.MethodPut, Path: parameter.GlobalParameterPath}}, true)
}

func (s *Server) authorizeDeploymentDictionary(ctx context.Context, tx *sql.Tx, actor string) (bool, error) {
	return s.authorizeDeploymentRead(ctx, tx, actor, configcenter.DictionaryPath)
}

func (s *Server) authorizeParameterDefaults(ctx context.Context, tx *sql.Tx, actor string) (bool, error) {
	return s.authorizeDeploymentRead(ctx, tx, actor, parameter.GlobalParameterPath)
}

func (s *Server) authorizeDeploymentRead(ctx context.Context, tx *sql.Tx, actor, path string) (bool, error) {
	role, err := s.parameterDeploymentRole(ctx, tx, actor)
	if err != nil || role == "" {
		return false, err
	}
	return evaluateBusinessPolicy(ctx, tx, s.legacyProject(), role, actor, []businessRoute{{Method: http.MethodGet, Path: path}}, true)
}

func (s *Server) authorizeProtectedParameterDefaults(ctx context.Context, tx *sql.Tx, actor string) (bool, error) {
	role, err := s.parameterDeploymentRole(ctx, tx, actor)
	if err != nil || role != "admin" {
		return false, err
	}
	return evaluateBusinessPolicy(ctx, tx, s.legacyProject(), role, actor, []businessRoute{{Method: http.MethodGet, Path: parameter.GlobalParameterPath}}, true)
}

// Saving and consulting the system Master directory both require the
// environment administrator, including when invoked by a deployment worker.
func (s *Server) authorizeDeploymentMasterReport(ctx context.Context, tx *sql.Tx, actor, action string) (bool, error) {
	role, err := s.parameterDeploymentRole(ctx, tx, actor)
	if err != nil || role != "admin" {
		return false, err
	}
	return evaluateBusinessPolicy(ctx, tx, s.legacyProject(), role, actor, []businessRoute{
		{Method: http.MethodPost, Path: action}, {Method: http.MethodPost, Path: salt.MasterConfigPath + "/saveSaltMaster"}, {Method: http.MethodPost, Path: salt.MasterConfigPath + "/search"},
	}, true)
}
