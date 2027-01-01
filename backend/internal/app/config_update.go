package app

import (
	"context"
	"database/sql"
	"errors"

	"hiops/internal/deploy/configupdate"
	"hiops/internal/execution"
	"hiops/internal/keyring"
)

// configUpdateAdapter changes configuration items inside the transaction of the
// kernel, which holds its execution lock: never open a second pool here.
func (s *Server) configUpdateAdapter() execution.ConfigUpdateTx {
	key := s.options.Delivery.CredentialKey
	if keyring.ValidateRequiredCredentialKey(key) != nil {
		return nil
	}
	return func(ctx context.Context, tx *sql.Tx, req execution.DispatchRequest) (execution.ConfigChanges, error) {
		binding := configupdate.Binding{Env: req.EnvID, Actor: req.Actor, Step: req.StepKey}
		changes, err := configupdate.Apply(ctx, tx, key, binding, req.StepInput, req.RunID, req.StepID, req.TargetID)
		if err != nil {
			return execution.ConfigChanges{}, errors.New(configupdate.FailureMessage(err))
		}
		return changes, nil
	}
}
