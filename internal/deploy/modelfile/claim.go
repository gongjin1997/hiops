package modelfile

import (
	"context"
	"database/sql"
	"reflect"
	"slices"
	"strings"
	"time"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
)

func ModelFileBinding(environment, app string) string {
	return contract.ModelFilePrefix + contract.ResourceNetworkID(environment, app)
}

// ModelFileClaimAllowed binds the node's target to the immutable private step
// and to its live parent graph in the environment selected by the transport.
func ModelFileClaimAllowed(ctx context.Context, tx *sql.Tx, order contract.ModelFileOrder, host, target string, provider *contract.Provider, credentialKey string, observation bool) (bool, bool, error) {
	if host == "" || target == "" || order.Actor == "" || order.App == "" || order.ModelJob == "" || order.ModelTask == "" || !strings.HasPrefix(order.ID, contract.ModelFileTransportPrefix) || !time.Now().Before(order.Deadline) {
		return false, false, nil
	}
	var locked bool
	if err := tx.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock(hashtextextended(current_schema() || ':hiops-appmodel',0))").Scan(&locked); err != nil {
		return false, false, err
	}
	if !locked {
		return false, true, nil
	}
	base := contract.Service{CredentialKey: credentialKey, Provider: provider}
	work, found, err := runconfig.New(base).ReadRuntimeWork(ctx, tx, order.ModelJob, order.App)
	if err != nil || !found {
		return false, false, err
	}
	step, ok := work.FileSteps[order.ModelTask]
	if !ok || step.Disabled || step.Result != "" || step.Order == nil || work.Actor != order.Actor || work.Action != order.Action ||
		work.FileBinding != ModelFileBinding(order.Environment, order.App) || work.FileRules[order.Registration] != order.Binding || work.FileApproval != order.RiskApproval ||
		step.Leases[host] != target || !slices.Contains(order.Hosts, host) {
		return false, false, nil
	}
	expected := *step.Order
	if !expected.Deadline.Equal(order.Deadline) {
		return false, false, nil
	}
	expected.Deadline = order.Deadline
	if !reflect.DeepEqual(expected, order) {
		return false, false, nil
	}
	allowed, paused, err := New(base).ModelFileGraphAllowed(ctx, tx, work, order)
	if err == nil && paused && observation {
		return true, false, nil
	}
	return allowed, paused, err
}
