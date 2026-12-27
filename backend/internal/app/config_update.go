package app

import (
	"context"
	"database/sql"
	"errors"

	"hiops/internal/deploy/configupdate"
	"hiops/internal/execution"
	"hiops/internal/keyring"
	"hiops/internal/store"
)

// The kernel holds its execution lock. Never open a second pool or provision a
// namespace here. A stale registration must not fall back to platform tables.
func (s *Server) configUpdateAdapter() execution.ConfigUpdateTx {
	key := s.options.Delivery.CredentialKey
	if keyring.ValidateRequiredCredentialKey(key) != nil {
		return nil
	}
	return func(ctx context.Context, tx *sql.Tx, req execution.DispatchRequest) (int, error) {
		var base, namespace string
		if err := tx.QueryRowContext(ctx, `SELECT current_schema(),namespace FROM env_storages WHERE environment_id=$1 FOR SHARE NOWAIT`, req.EnvID).Scan(&base, &namespace); err != nil || namespace != store.EnvironmentNamespace(base, req.EnvID) {
			return 0, configupdate.ErrUnavailable
		}
		app := req.EnvID
		if req.EnvID == s.LegacyProject() {
			app = s.LegacyAppID()
		}
		binding := configupdate.Binding{Env: req.EnvID, App: app, Actor: req.Actor, Step: req.StepKey}
		n, err := configupdate.Apply(ctx, tx, key, namespace, binding, req.StepInput, req.RunID, req.StepID, req.TargetID)
		if err != nil {
			return 0, errors.New(configupdate.FailureMessage(err))
		}
		return n, nil
	}
}
