package platform

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"liveops/internal/legacyappmodel"
	"liveops/internal/legacydelivery"
	"liveops/internal/legacysystem"
)

// ReconcileLegacyAppDeploy advances the durable application deployment work
// for this server's legacy environment.
func (s *Server) ReconcileLegacyAppDeploy(ctx context.Context) error {
	app, project := s.legacyAppID(), s.legacyProject()
	return legacyappmodel.ReconcileEnvironment(ctx, s.DB, project, app, s.options.AppDeploy, legacyappmodel.StorageSources{
		Objects: s.options.Delivery.Storage, KittingSFSRoot: s.options.Delivery.VersionSourceDir, KittingBucket: s.options.Delivery.VersionSourceBucket,
		BindIACScriptNodes: s.bindIACScriptNodes, IACAgent: s.iacAgentBackend(), IACInstallMinion: s.iacInstallMinionBackend(),
		ConfigWorkKey: s.options.ConfigCenter.WorkKey, BindPackageNodes: s.bindIACPackageNodes,
		CredentialKey: s.options.Delivery.CredentialKey, CheckManagedTargets: s.checkLegacyAppDeployTargets, ResourceAgent: s.resourceAgentOperation(), AuthorizeRuntimeWrite: s.authorizeRuntimeGlobalWrite, ParameterEnvironment: project, ParameterApp: app, AuthorizeParameterDefaults: s.authorizeParameterDefaults,
		AuthorizeDeploymentDictionary:       s.authorizeDeploymentDictionary,
		AuthorizeProtectedParameterDefaults: s.authorizeProtectedParameterDefaults, AuthorizeMasterReport: s.authorizeDeploymentMasterReport, AuthorizeCSBStack: s.authorizeDeploymentAction,
	}, s.legacyAppDeployActorAllowed, func(r *http.Request, operation, target string) {
		s.recordLegacyAudit(r, "legacy.appmodel."+operation, target)
	})
}

func (s *Server) legacyAppDeployActorAllowed(ctx context.Context, actor string) (bool, error) {
	root := s.platformServer()
	var matched bool
	err := root.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM memberships m JOIN users u ON u.id=m.user_id
WHERE m.project_id=$1 AND m.user_id=$2 AND m.role IN ('operator','admin') AND u.account_status='active')`, s.legacyProject(), actor).Scan(&matched)
	return matched, err
}

// Both reading defaults and writing the result use the local account and the
// application's deployment grant. Specific route permissions follow this check.
func (s *Server) parameterDeploymentRole(ctx context.Context, tx *sql.Tx, actor string) (string, error) {
	var role string
	env := s.legacyProject()
	err := tx.QueryRowContext(ctx, `SELECT m.role FROM memberships m JOIN users u ON u.id=m.user_id
 WHERE m.project_id=$1 AND m.user_id=$2 AND m.role IN ('admin','operator') AND u.account_status='active'`, env, actor).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if err := allowDeploy(ctx, tx, env, s.legacyAppID(), actor); err != nil {
		var denied *releaseError
		if errors.As(err, &denied) && denied.status == http.StatusForbidden {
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
	return evaluateBusinessPolicy(ctx, tx, s.legacyProject(), role, actor, []businessRoute{{http.MethodPost, action}, {http.MethodPut, legacydelivery.GlobalParameterPath}}, true)
}

func (s *Server) authorizeDeploymentDictionary(ctx context.Context, tx *sql.Tx, actor string) (bool, error) {
	return s.authorizeDeploymentRead(ctx, tx, actor, legacysystem.DictionaryPath)
}

func (s *Server) authorizeParameterDefaults(ctx context.Context, tx *sql.Tx, actor string) (bool, error) {
	return s.authorizeDeploymentRead(ctx, tx, actor, legacydelivery.GlobalParameterPath)
}

func (s *Server) authorizeDeploymentRead(ctx context.Context, tx *sql.Tx, actor, path string) (bool, error) {
	role, err := s.parameterDeploymentRole(ctx, tx, actor)
	if err != nil || role == "" {
		return false, err
	}
	return evaluateBusinessPolicy(ctx, tx, s.legacyProject(), role, actor, []businessRoute{{http.MethodGet, path}}, true)
}

func (s *Server) authorizeProtectedParameterDefaults(ctx context.Context, tx *sql.Tx, actor string) (bool, error) {
	role, err := s.parameterDeploymentRole(ctx, tx, actor)
	if err != nil || role != "admin" {
		return false, err
	}
	return evaluateBusinessPolicy(ctx, tx, s.legacyProject(), role, actor, []businessRoute{{http.MethodGet, legacydelivery.GlobalParameterPath}}, true)
}

// Saving and consulting the system Master directory both require the
// environment administrator, including when invoked by a deployment worker.
func (s *Server) authorizeDeploymentMasterReport(ctx context.Context, tx *sql.Tx, actor, action string) (bool, error) {
	role, err := s.parameterDeploymentRole(ctx, tx, actor)
	if err != nil || role != "admin" {
		return false, err
	}
	return evaluateBusinessPolicy(ctx, tx, s.legacyProject(), role, actor, []businessRoute{
		{http.MethodPost, action}, {http.MethodPost, legacysystem.MasterConfigPath + "/saveSaltMaster"}, {http.MethodPost, legacysystem.MasterConfigPath + "/search"},
	}, true)
}
