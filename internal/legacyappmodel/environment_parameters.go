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

func (s service) parameterBindingAvailable(app, binding string) bool {
	if binding == "" {
		return false
	}
	return isEnvironmentParameterBinding(binding) && binding == s.localParameterBinding(app)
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
