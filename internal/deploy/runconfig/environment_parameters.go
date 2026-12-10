package runconfig

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"hiops/internal/delivery/parameter"
	"hiops/internal/deploy/contract"
)

const EnvironmentParameterPrefix = "environment:"

func IsEnvironmentParameterBinding(binding string) bool {
	return strings.HasPrefix(binding, EnvironmentParameterPrefix)
}

func (s Service) LocalParameterBinding(app string) string {
	if s.ParameterEnvironment == "" || app == "" || app != s.ParameterApp {
		return ""
	}
	return EnvironmentParameterPrefix + s.ParameterEnvironment + "/" + app
}

func (s Service) EnvironmentParameters(ctx context.Context, tx *sql.Tx, app string) (string, error) {
	binding := s.LocalParameterBinding(app)
	if binding == "" {
		return "", nil
	}
	var enabled bool
	err := tx.QueryRowContext(ctx, "SELECT local_deployment_parameters FROM env_environments WHERE id=$1", s.ParameterEnvironment).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return "", contract.ModelError("找不到部署参数所属的环境")
	}
	if err != nil || !enabled {
		return "", err
	}
	return binding, nil
}

func (s Service) ParameterBindingAvailable(app, binding string) bool {
	if binding == "" {
		return false
	}
	return IsEnvironmentParameterBinding(binding) && binding == s.LocalParameterBinding(app)
}

func (s Service) EnvironmentParameterDefaults(ctx context.Context, tx *sql.Tx, app string, names []string, authorizeSensitive func() error) (map[string]contract.Document, error) {
	if s.LocalParameterBinding(app) == "" {
		return nil, contract.ModelError("部署参数不属于当前环境")
	}
	values, err := parameter.ReadDeploymentGlobalDefaults(ctx, tx, app, names, s.CredentialKey, authorizeSensitive)
	if err != nil {
		return nil, err
	}
	defaults := make(map[string]contract.Document, len(values))
	for key, value := range values {
		defaults[key] = contract.Document{"key": key, "type": "string", "value": value.Value, "protected": value.Sensitive}
	}
	return defaults, nil
}
