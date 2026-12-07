package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"liveops/internal/legacydelivery"
)

const environmentParameterPrefix = "environment:"

func isEnvironmentParameterBinding(binding string) bool {
	return strings.HasPrefix(binding, environmentParameterPrefix)
}

func runtimeConfigPlugin(binding string) string {
	if isEnvironmentParameterBinding(binding) {
		return "local-environment"
	}
	return "local-runtime"
}

// Both names come from the server's environment scope. Persist the identity
// in the private job, so later setting changes only affect new admissions.
func (s service) localParameterBinding(app string) string {
	if s.parameterEnvironment == "" || app == "" || app != s.parameterApp {
		return ""
	}
	return environmentParameterPrefix + s.parameterEnvironment + "/" + app
}

func (s service) environmentParameters(ctx context.Context, tx *sql.Tx, app string) (string, error) {
	binding := s.localParameterBinding(app)
	if binding == "" {
		return "", nil
	}
	var enabled bool
	err := tx.QueryRowContext(ctx, "SELECT local_deployment_parameters FROM projects WHERE id=$1", s.parameterEnvironment).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return "", modelError("找不到部署参数所属的环境")
	}
	if err != nil || !enabled {
		return "", err
	}
	return binding, nil
}

func (s service) selectedParameterBinding(ctx context.Context, tx *sql.Tx, app string) (string, error) {
	local, err := s.environmentParameters(ctx, tx, app)
	if err != nil || local != "" {
		return local, err
	}
	return s.provider.RuntimeGlobalParameterBinding(app), nil
}

func (s service) parameterBindingAvailable(app, binding string) bool {
	if binding == "" {
		return false
	}
	if isEnvironmentParameterBinding(binding) {
		return binding == s.localParameterBinding(app)
	}
	return binding == s.provider.RuntimeGlobalParameterBinding(app)
}

func (s service) parameterTargetAllowed(app, binding, requested string) bool {
	if isEnvironmentParameterBinding(binding) {
		return binding == s.localParameterBinding(app) && (requested == "" || requested == app)
	}
	return s.provider.RuntimeGlobalParameterTargetAllowed(app, requested)
}

func (s service) environmentParameterDefaults(ctx context.Context, tx *sql.Tx, app string, names []string, authorizeSensitive func() error) (map[string]document, error) {
	if s.localParameterBinding(app) == "" {
		return nil, modelError("部署参数不属于当前环境")
	}
	values, err := legacydelivery.ReadDeploymentGlobalDefaults(ctx, tx, app, names, s.credentialKey, authorizeSensitive)
	if err != nil {
		return nil, err
	}
	defaults := make(map[string]document, len(values))
	for key, value := range values {
		defaults[key] = document{"key": key, "type": "string", "value": value.Value, "protected": value.Sensitive}
	}
	return defaults, nil
}

func (s service) storeEnvironmentParameter(ctx context.Context, tx *sql.Tx, app, actor string, in RuntimeGlobalParameter) (string, error) {
	if s.localParameterBinding(app) == "" || actor == "" {
		return "部署参数的环境或操作账号无效", nil
	}
	result, err := legacydelivery.StoreDeploymentGlobalParameter(ctx, tx, s.parameterEnvironment, actor, legacydelivery.DeploymentGlobalParameter{
		App: app, Key: in.Key, Value: in.Value, Description: in.Description, Encrypt: in.Encrypt,
	}, s.credentialKey)
	if err != nil {
		return "", err
	}
	if result.Code != "200" {
		return result.Message, nil
	}
	return "", nil
}
