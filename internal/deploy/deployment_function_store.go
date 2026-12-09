package deploy

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/httpx"
	"strings"
)

// Deployment steps run in an environment-selected database. The worker supplies
// the actor from its sealed work record, independently of the template fields.
func (s service) deploymentFunctionReadAllowed(ctx context.Context, tx *sql.Tx, scope DeploymentFunctionScope, global bool) (bool, error) {
	if tx == nil || scope.Actor == "" || scope.Environment == "" || scope.Environment != s.parameterEnvironment ||
		scope.App == "" || scope.App != s.parameterApp {
		return false, nil
	}
	read := s.authorizeDeploymentDictionary
	if global {
		read = s.authorizeParameterDefaults
	}
	if read == nil {
		return false, nil
	}
	allowed, err := read(ctx, tx, scope.Actor)
	if !allowed || err != nil || !global {
		return allowed, err
	}
	binding, err := s.environmentParameters(ctx, tx, scope.App)
	return binding != "", err
}

func (s service) deploymentFunctionResolver(tx *sql.Tx) DeploymentFunctionResolver {
	authorize := func(ctx context.Context, scope DeploymentFunctionScope, global bool) error {
		ok, err := s.deploymentFunctionReadAllowed(ctx, tx, scope, global)
		if err != nil {
			return err
		}
		if !ok {
			return errDeploymentFunctionCapability
		}
		return nil
	}
	return DeploymentFunctionResolver{
		Dictionary: func(ctx context.Context, scope DeploymentFunctionScope, code string) (*string, error) {
			if err := authorize(ctx, scope, false); err != nil {
				return nil, err
			}
			// The original dictionary endpoint omitted its code filter for an
			// empty code. Use the same ordering as the system dictionary page.
			const query = `SELECT coalesce(ext_value1,value) FROM config_dictionaries
WHERE namespace='platform' AND ($1='' OR code=$1) ORDER BY created_at DESC,dic_id LIMIT 1`
			var value sql.NullString
			err := tx.QueryRowContext(ctx, query, code).Scan(&value)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, nil
			}
			return deploymentFunctionStoredText(value, "", err)
		},
		GlobalParameter: func(ctx context.Context, scope DeploymentFunctionScope, key string) (*string, error) {
			if err := authorize(ctx, scope, true); err != nil {
				return nil, err
			}
			// IacParamService requested the explicit ALL application. Every
			// lookup stays in the environment of this connection and transaction.
			const query = `SELECT key_value,coalesce(encrypt_tag,'') FROM legacy_deploy_parameter_version
WHERE parameter_type='global' AND version_tag='last' AND appid='ALL' AND key_name=$1
ORDER BY last_updated_time DESC NULLS LAST,id LIMIT 1`
			var value sql.NullString
			var tag string
			err := tx.QueryRowContext(ctx, query, key).Scan(&value, &tag)
			if errors.Is(err, sql.ErrNoRows) {
				empty := ""
				return &empty, nil
			}
			return deploymentFunctionStoredText(value, tag, err)
		},
	}
}

// Registered resource fields and ordinary templates can be visible at their
// destination. Only plain deployment configuration may flow into these fields.
func deploymentFunctionStoredText(value sql.NullString, tag string, err error) (*string, error) {
	if err != nil || !value.Valid {
		return nil, err
	}
	if tag == "1" || tag == "true" || strings.HasPrefix(value.String, httpx.LegacySecretPrefix) ||
		strings.HasPrefix(value.String, "SM4GCM:") || strings.HasPrefix(value.String, "AESGCM:") {
		return nil, errDeploymentFunctionCapability
	}
	return &value.String, nil
}
